package airplay

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/BearHero520/miair-plus/internal/media"
)

// SDP describes the classic RAOP audio stream. FairPlay and AirPlay 2 are
// deliberately not advertised: they require a different authenticated protocol.
type SDP struct {
	Codec          string
	Rate, Channels int
	ALAC           []uint32
	Key, IV        []byte
}

func ParseSDP(body string) (SDP, error) {
	s := SDP{Rate: 44100, Channels: 2}
	var encrypted, iv string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r", ""), "\n") {
		if strings.HasPrefix(line, "a=rtpmap:") {
			p := strings.Fields(line)
			if len(p) == 2 {
				v := strings.Split(p[1], "/")
				s.Codec = v[0]
				if len(v) > 1 {
					s.Rate, _ = strconv.Atoi(v[1])
				}
				if len(v) > 2 {
					s.Channels, _ = strconv.Atoi(v[2])
				}
			}
		}
		if strings.HasPrefix(line, "a=fmtp:") {
			p := strings.Fields(line)
			for _, v := range p[1:] {
				n, err := strconv.ParseUint(v, 10, 32)
				if err != nil {
					return s, errors.New("invalid ALAC configuration")
				}
				s.ALAC = append(s.ALAC, uint32(n))
			}
		}
		if strings.HasPrefix(line, "a=rsaaeskey:") {
			encrypted = strings.TrimPrefix(line, "a=rsaaeskey:")
		}
		if strings.HasPrefix(line, "a=aesiv:") {
			iv = strings.TrimPrefix(line, "a=aesiv:")
		}
		if strings.HasPrefix(line, "a=fpaeskey:") {
			return s, errors.New("FairPlay encrypted streams are not supported")
		}
	}
	if s.Codec == "AppleLossless" {
		if len(s.ALAC) != 11 {
			return s, errors.New("ALAC requires eleven format parameters")
		}
		s.Rate = int(s.ALAC[10])
		s.Channels = int(s.ALAC[6])
		if s.ALAC[0] == 0 || s.ALAC[0] > 4096 || s.ALAC[2] != 16 && s.ALAC[2] != 24 {
			return s, errors.New("unsupported ALAC frame format")
		}
	} else if s.Codec != "L16" {
		return s, errors.New("supported RAOP codecs: ALAC and L16")
	}
	if s.Rate < 8000 || s.Rate > 96000 || s.Channels < 1 || s.Channels > 2 {
		return s, errors.New("unsupported sample format")
	}
	if encrypted != "" {
		var err error
		s.Key, err = decryptKey(encrypted)
		if err != nil {
			return s, err
		}
		s.IV, err = decode64(iv)
		if err != nil || len(s.IV) != 16 || len(s.Key) != 16 {
			return s, errors.New("invalid AES parameters")
		}
	}
	return s, nil
}
func be(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func box(name string, parts ...[]byte) []byte {
	var b bytes.Buffer
	b.Write(make([]byte, 4))
	b.WriteString(name)
	for _, p := range parts {
		b.Write(p)
	}
	out := b.Bytes()
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	return out
}
func full(name string, flags uint32, parts ...[]byte) []byte {
	return box(name, append([][]byte{be(flags)}, parts...)...)
}
func zeros(n int) []byte { return make([]byte, n) }

var matrix = []byte{0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x40, 0, 0, 0}

// Fragmented MP4 gives FFmpeg a streaming ALAC container without a seekable file.
func (s SDP) initMP4() []byte {
	a := s.ALAC
	cookie := append(be(a[0]), byte(a[1]), byte(a[2]), byte(a[3]), byte(a[4]), byte(a[5]), byte(a[6]), byte(a[7]>>8), byte(a[7]))
	cookie = append(cookie, be(a[8])...)
	cookie = append(cookie, be(a[9])...)
	cookie = append(cookie, be(a[10])...)
	sample := append(zeros(6), 0, 1)
	sample = append(sample, zeros(8)...)
	sample = append(sample, 0, byte(s.Channels), 0, byte(a[2]), 0, 0, 0, 0)
	sample = append(sample, be(uint32(s.Rate)<<16)...)
	stbl := box("stbl", full("stsd", 0, be(1), box("alac", sample, full("alac", 0, cookie))), full("stts", 0, be(0)), full("stsc", 0, be(0)), full("stsz", 0, be(0), be(0)), full("stco", 0, be(0)))
	minf := box("minf", full("smhd", 0, zeros(4)), box("dinf", full("dref", 0, be(1), full("url ", 1))), stbl)
	mdia := box("mdia", full("mdhd", 0, zeros(8), be(uint32(s.Rate)), be(0), []byte{0x55, 0xc4, 0, 0}), full("hdlr", 0, be(0), []byte("soun"), zeros(12), []byte("MiAir audio\x00")), minf)
	tkhd := full("tkhd", 7, zeros(8), be(1), zeros(16), []byte{0, 0, 0, 0, 1, 0, 0, 0}, matrix, zeros(8))
	mvhd := full("mvhd", 0, zeros(8), be(uint32(s.Rate)), be(0), be(0x10000), []byte{1, 0}, zeros(10), matrix, zeros(24), be(2))
	moov := box("moov", mvhd, box("trak", tkhd, mdia), box("mvex", full("trex", 0, be(1), be(1), be(a[0]), be(0), be(0))))
	return append(box("ftyp", []byte("isom"), be(0x200), []byte("isomiso6mp41")), moov...)
}
func fragment(seq uint32, timestamp uint64, duration uint32, payload []byte) []byte {
	tfdt := make([]byte, 8)
	binary.BigEndian.PutUint64(tfdt, timestamp)
	makeMoof := func(offset uint32) []byte {
		return box("moof", full("mfhd", 0, be(seq)), box("traf", full("tfhd", 0x20000, be(1)), full("tfdt", 0x1000000, tfdt), full("trun", 0x301, be(1), be(offset), be(duration), be(uint32(len(payload))))))
	}
	moof := makeMoof(0)
	moof = makeMoof(uint32(len(moof) + 8))
	return append(moof, box("mdat", payload)...)
}

type DecoderOptions struct {
	Process      media.AudioProcess
	ProcessFunc  func() media.AudioProcess
	Analyzer     *media.Analyzer
	SpeakerDID   string
	Source       string
	RawPCMWriter func([]byte) error
	ExtraOutputs []media.BitrateTier
}

type extraEncoder struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	dead  bool
}

func startExtraEncoders(ctx context.Context, ffmpeg, pcmFmt string, rate, channels int, tiers []media.BitrateTier) []*extraEncoder {
	if len(tiers) == 0 || ffmpeg == "" {
		return nil
	}
	var out []*extraEncoder
	for _, t := range tiers {
		if t.Live == nil || !media.ValidBitrate(t.Bitrate) || t.Bitrate <= 0 {
			continue
		}
		args := []string{
			"-hide_banner", "-loglevel", "error", "-nostdin",
			"-f", pcmFmt, "-ar", strconv.Itoa(rate), "-ac", strconv.Itoa(channels),
			"-i", "pipe:0", "-vn", "-c:a", "libmp3lame",
			"-b:a", strconv.Itoa(t.Bitrate) + "k",
			"-write_xing", "0", "-flush_packets", "1", "-f", "mp3", "pipe:1",
		}
		cmd := exec.CommandContext(ctx, ffmpeg, args...)
		cmd.Stdout = t.Live
		cmd.Stderr = decoderLog{}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			log.Printf("AirPlay 附加码率(%dk)管道创建失败: %v", t.Bitrate, err)
			continue
		}
		if err := cmd.Start(); err != nil {
			_ = stdin.Close()
			log.Printf("AirPlay 附加码率(%dk)启动失败: %v", t.Bitrate, err)
			continue
		}
		out = append(out, &extraEncoder{cmd: cmd, stdin: stdin})
	}
	return out
}

func writeExtraEncoders(encoders []*extraEncoder, pcm []byte) {
	for _, enc := range encoders {
		if enc.dead || enc.stdin == nil {
			continue
		}
		if _, err := enc.stdin.Write(pcm); err != nil {
			enc.dead = true
			_ = enc.stdin.Close()
		}
	}
}

func closeExtraEncoders(encoders []*extraEncoder) {
	for _, enc := range encoders {
		if enc.stdin != nil {
			_ = enc.stdin.Close()
		}
	}
}

func waitExtraEncoders(encoders []*extraEncoder) {
	for _, enc := range encoders {
		if enc.cmd != nil {
			_ = enc.cmd.Wait()
		}
	}
}

type Decoder struct {
	input         io.WriteCloser
	extraEncoders []*extraEncoder
	cancel        context.CancelFunc
	done          chan struct{}
	mu            sync.Mutex
	seq           uint32
	timestamp     uint64
	sdp           SDP
	analyzer      *media.Analyzer
	dsp           *media.DSPProcessor
	procFn        func() media.AudioProcess
	speakerDID    string
	source        string
	rawPCMWriter  func([]byte) error
	directOnly    bool
	err           error
}

func NewDecoder(ctx context.Context, ffmpeg string, s SDP, output io.Writer) (*Decoder, error) {
	return NewDecoderWithOptions(ctx, ffmpeg, s, output, DecoderOptions{})
}

func NewDecoderWithOptions(ctx context.Context, ffmpeg string, s SDP, output io.Writer, opt DecoderOptions) (*Decoder, error) {
	directOnly := opt.RawPCMWriter != nil && output == nil
	if ffmpeg == "" && !(directOnly && s.Codec == "L16") {
		return nil, errors.New("AirPlay requires FFmpeg")
	}
	proc := opt.Process
	if opt.ProcessFunc != nil {
		proc = opt.ProcessFunc()
	}
	proc = media.NormalizeAudioProcess(proc)
	rate := s.Rate
	if rate <= 0 {
		rate = 44100
	}
	channels := s.Channels
	if channels < 1 || channels > 2 {
		channels = 2
	}
	source := opt.Source
	if source == "" {
		source = "airplay"
	}
	dsp := media.NewDSPProcessor(rate, channels, proc)
	ctx, cancel := context.WithCancel(ctx)

	// Pure-Go direct L16 PCM path (solo local USB soundcard: zero FFmpeg overhead).
	if directOnly && s.Codec == "L16" {
		done := make(chan struct{})
		close(done)
		return &Decoder{
			cancel:       cancel,
			done:         done,
			sdp:          s,
			rawPCMWriter: opt.RawPCMWriter,
			directOnly:   true,
			speakerDID:   opt.SpeakerDID,
			source:       source,
		}, nil
	}

	// Direct ALAC decode to raw S16LE PCM without MP3 encoding (solo local USB soundcard).
	if directOnly && s.Codec == "AppleLossless" {
		decArgs := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-probesize", "32768", "-analyzeduration", "0", "-f", "mp4", "-i", "pipe:0", "-vn", "-c:a", "pcm_s16le", "-f", "s16le", "pipe:1"}
		decCmd := exec.CommandContext(ctx, ffmpeg, decArgs...)
		decCmd.Stderr = decoderLog{}
		decIn, err := decCmd.StdinPipe()
		if err != nil {
			cancel()
			return nil, err
		}
		decOut, err := decCmd.StdoutPipe()
		if err != nil {
			decIn.Close()
			cancel()
			return nil, err
		}
		if err = decCmd.Start(); err != nil {
			decIn.Close()
			decOut.Close()
			cancel()
			return nil, err
		}
		d := &Decoder{
			input:        decIn,
			cancel:       cancel,
			done:         make(chan struct{}),
			sdp:          s,
			rawPCMWriter: opt.RawPCMWriter,
			directOnly:   true,
			speakerDID:   opt.SpeakerDID,
			source:       source,
		}
		go func() {
			defer close(d.done)
			frameBytes := channels * 2
			buf := make([]byte, 4096)
			var carry []byte
			var bridgeErr error
			for {
				n, rerr := decOut.Read(buf)
				if n > 0 {
					chunk := buf[:n]
					if len(carry) > 0 {
						chunk = append(carry, chunk...)
						carry = nil
					}
					rem := len(chunk) % frameBytes
					if rem > 0 {
						carry = append([]byte(nil), chunk[len(chunk)-rem:]...)
						chunk = chunk[:len(chunk)-rem]
					}
					if len(chunk) > 0 {
						if werr := opt.RawPCMWriter(chunk); werr != nil {
							bridgeErr = werr
							break
						}
					}
				}
				if rerr != nil {
					if rerr != io.EOF {
						bridgeErr = rerr
					}
					break
				}
			}
			if bridgeErr != nil {
				cancel()
			}
			decErr := decCmd.Wait()
			d.mu.Lock()
			if decErr != nil {
				d.err = decErr
			} else {
				d.err = bridgeErr
			}
			d.mu.Unlock()
		}()
		if _, err = decIn.Write(s.initMP4()); err != nil {
			d.Close()
			return nil, err
		}
		return d, nil
	}

	// For ALAC streams when live PCM analysis, Go DSP, local direct PCM tee, or
	// multi-bitrate tiering is active, run a clean 2-stage PCM bridge using only
	// codecs/muxers guaranteed in bundled FFmpeg.
	if s.Codec == "AppleLossless" && (opt.Analyzer != nil || opt.ProcessFunc != nil || proc.NeedsDSP() || opt.RawPCMWriter != nil || len(opt.ExtraOutputs) > 0) {
		decArgs := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-probesize", "32768", "-analyzeduration", "0", "-f", "mp4", "-i", "pipe:0", "-vn", "-c:a", "pcm_s16le", "-f", "s16le", "pipe:1"}
		encArgs := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-f", "s16le", "-ar", strconv.Itoa(rate), "-ac", strconv.Itoa(channels), "-i", "pipe:0", "-vn", "-c:a", "libmp3lame", "-b:a", strconv.Itoa(proc.Bitrate) + "k", "-write_xing", "0", "-flush_packets", "1", "-f", "mp3", "pipe:1"}

		decCmd := exec.CommandContext(ctx, ffmpeg, decArgs...)
		decCmd.Stderr = decoderLog{}
		decIn, err := decCmd.StdinPipe()
		if err != nil {
			cancel()
			return nil, err
		}
		decOut, err := decCmd.StdoutPipe()
		if err != nil {
			decIn.Close()
			cancel()
			return nil, err
		}

		encCmd := exec.CommandContext(ctx, ffmpeg, encArgs...)
		encCmd.Stdout = output
		encCmd.Stderr = decoderLog{}
		encIn, err := encCmd.StdinPipe()
		if err != nil {
			decIn.Close()
			decOut.Close()
			cancel()
			return nil, err
		}

		if err = encCmd.Start(); err != nil {
			decIn.Close()
			decOut.Close()
			encIn.Close()
			cancel()
			return nil, err
		}
		if err = decCmd.Start(); err != nil {
			decIn.Close()
			decOut.Close()
			encIn.Close()
			cancel()
			_ = encCmd.Wait()
			return nil, err
		}

		extras := startExtraEncoders(ctx, ffmpeg, "s16le", rate, channels, opt.ExtraOutputs)

		d := &Decoder{
			input:        decIn,
			cancel:       cancel,
			done:         make(chan struct{}),
			sdp:          s,
			analyzer:     opt.Analyzer,
			dsp:          dsp,
			procFn:       opt.ProcessFunc,
			speakerDID:   opt.SpeakerDID,
			source:       source,
			rawPCMWriter: opt.RawPCMWriter,
		}
		go func() {
			defer close(d.done)
			frameBytes := channels * 2
			buf := make([]byte, 4096)
			var carry []byte
			var bridgeErr error
			for {
				n, rerr := decOut.Read(buf)
				if n > 0 {
					chunk := buf[:n]
					if len(carry) > 0 {
						chunk = append(carry, chunk...)
						carry = nil
					}
					rem := len(chunk) % frameBytes
					if rem > 0 {
						carry = append([]byte(nil), chunk[len(chunk)-rem:]...)
						chunk = chunk[:len(chunk)-rem]
					}
					if len(chunk) > 0 {
						if d.rawPCMWriter != nil {
							_ = d.rawPCMWriter(chunk)
						}
						if d.procFn != nil {
							d.dsp.Update(d.procFn())
						}
						processed := d.dsp.ProcessPCM16LE(chunk)
						if d.analyzer != nil && d.rawPCMWriter == nil {
							d.analyzer.FeedPCM16LE(d.speakerDID, d.source, rate, channels, processed)
						}
						if len(extras) > 0 {
							writeExtraEncoders(extras, processed)
						}
						if _, werr := encIn.Write(processed); werr != nil {
							bridgeErr = werr
							break
						}
					}
				}
				if rerr != nil {
					if rerr != io.EOF {
						bridgeErr = rerr
					}
					break
				}
			}
			_ = encIn.Close()
			closeExtraEncoders(extras)
			if bridgeErr != nil {
				cancel()
			}
			decErr := decCmd.Wait()
			encErr := encCmd.Wait()
			waitExtraEncoders(extras)
			d.mu.Lock()
			switch {
			case encErr != nil:
				d.err = encErr
			case decErr != nil:
				d.err = decErr
			default:
				d.err = bridgeErr
			}
			d.mu.Unlock()
		}()

		if _, err = decIn.Write(s.initMP4()); err != nil {
			d.Close()
			return nil, err
		}
		return d, nil
	}

	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-probesize", "32768", "-analyzeduration", "0"}
	if s.Codec == "L16" {
		args = append(args, "-f", "s16be", "-ar", strconv.Itoa(rate), "-ac", strconv.Itoa(channels))
	} else {
		args = append(args, "-f", "mp4")
	}
	args = append(args, "-i", "pipe:0", "-vn", "-c:a", "libmp3lame", "-b:a", strconv.Itoa(proc.Bitrate)+"k", "-write_xing", "0", "-flush_packets", "1", "-f", "mp3", "pipe:1")
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	cmd.Stdout = output
	cmd.Stderr = decoderLog{}
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		cancel()
		return nil, err
	}
	var extras []*extraEncoder
	if s.Codec == "L16" && len(opt.ExtraOutputs) > 0 {
		extras = startExtraEncoders(ctx, ffmpeg, "s16be", rate, channels, opt.ExtraOutputs)
	}
	d := &Decoder{input: input, extraEncoders: extras, cancel: cancel, done: make(chan struct{}), sdp: s, analyzer: opt.Analyzer, dsp: dsp, procFn: opt.ProcessFunc, speakerDID: opt.SpeakerDID, source: source, rawPCMWriter: opt.RawPCMWriter}
	go func() {
		err := cmd.Wait()
		waitExtraEncoders(extras)
		d.mu.Lock()
		d.err = err
		d.mu.Unlock()
		close(d.done)
	}()
	if s.Codec == "AppleLossless" {
		if _, err = input.Write(s.initMP4()); err != nil {
			d.Close()
			return nil, err
		}
	}
	return d, nil
}
func (d *Decoder) WritePacket(payload []byte) error {
	if d.sdp.Codec == "AppleLossless" {
		d.seq++
		p := fragment(d.seq, d.timestamp, d.sdp.ALAC[0], payload)
		d.timestamp += uint64(d.sdp.ALAC[0])
		_, err := d.input.Write(p)
		return err
	}
	if d.rawPCMWriter != nil {
		n := len(payload) &^ 1
		le := make([]byte, n)
		for i := 0; i < n; i += 2 {
			le[i] = payload[i+1]
			le[i+1] = payload[i]
		}
		if err := d.rawPCMWriter(le); err != nil && d.directOnly {
			return err
		}
		if d.directOnly {
			return nil
		}
	}
	if d.procFn != nil {
		d.dsp.Update(d.procFn())
	}
	processed := d.dsp.ProcessPCM16BE(payload)
	if d.analyzer != nil && d.rawPCMWriter == nil {
		d.analyzer.FeedPCM16BE(d.speakerDID, d.source, d.sdp.Rate, d.sdp.Channels, processed)
	}
	if len(d.extraEncoders) > 0 {
		writeExtraEncoders(d.extraEncoders, processed)
	}
	_, err := d.input.Write(processed)
	return err
}
func (d *Decoder) Close() {
	d.cancel()
	if d.input != nil {
		d.input.Close()
	}
	closeExtraEncoders(d.extraEncoders)
	<-d.done
}

type decoderLog struct{}

func (decoderLog) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > 2048 {
		p = p[:2048]
	}
	log.Printf("AirPlay FFmpeg: %s", strings.TrimSpace(string(p)))
	return n, nil
}
