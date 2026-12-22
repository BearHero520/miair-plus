package miplay

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	miplayAudioPID      = 0x1100
	maxRTSPMessageBytes = 1024 * 1024
	maxADTSBufferBytes  = 64 * 1024
)

type rtspMessage struct {
	startLine string
	headers   map[string]string
	body      []byte
}

func (m rtspMessage) isResponse() bool {
	return strings.HasPrefix(m.startLine, "RTSP/")
}

func (m rtspMessage) header(name string) string {
	return m.headers[strings.ToLower(name)]
}

func tryParseRTSPMessage(buf *[]byte) (*rtspMessage, error) {
	idx := bytes.Index(*buf, []byte("\r\n\r\n"))
	if idx < 0 {
		if len(*buf) > maxRTSPMessageBytes {
			return nil, errors.New("MiPlay RTSP header too large")
		}
		return nil, nil
	}
	bodyStart := idx + 4
	headerText := string((*buf)[:idx])
	lines := strings.Split(headerText, "\r\n")
	startLine := ""
	if len(lines) > 0 {
		startLine = lines[0]
	}
	headers := map[string]string{}
	for _, line := range lines[1:] {
		if k, v, ok := strings.Cut(line, ":"); ok {
			headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	bodyLen := 0
	if cl := headers["content-length"]; cl != "" {
		n, err := strconv.Atoi(cl)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid RTSP Content-Length %q", cl)
		}
		bodyLen = n
	}
	total := bodyStart + bodyLen
	if total > maxRTSPMessageBytes {
		return nil, errors.New("MiPlay RTSP message too large")
	}
	if len(*buf) < total {
		return nil, nil
	}
	body := append([]byte(nil), (*buf)[bodyStart:total]...)
	*buf = append((*buf)[:0], (*buf)[total:]...)
	return &rtspMessage{startLine: startLine, headers: headers, body: body}, nil
}

func sendRTSPResponse(w io.Writer, cseq, body string) error {
	resp := fmt.Sprintf("RTSP/1.0 200 OK\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: %s\r\nContent-Type: text/parameters\r\nContent-Length: %d\r\n\r\n%s",
		cseq, len(body), body)
	_, err := io.WriteString(w, resp)
	return err
}

func parseRTPPayload(pkt []byte) (payload []byte, seq uint16, ok bool) {
	if len(pkt) < 12 || pkt[0]>>6 != 2 {
		return nil, 0, false
	}
	seq = binary.BigEndian.Uint16(pkt[2:4])
	off := 12 + int(pkt[0]&0x0f)*4
	if pkt[0]&0x10 != 0 {
		if len(pkt) < off+4 {
			return nil, 0, false
		}
		words := int(binary.BigEndian.Uint16(pkt[off+2 : off+4]))
		off += 4 + words*4
	}
	end := len(pkt)
	if pkt[0]&0x20 != 0 {
		pad := int(pkt[len(pkt)-1])
		if pad > end-off {
			return nil, 0, false
		}
		end -= pad
	}
	if off > end {
		return nil, 0, false
	}
	return pkt[off:end], seq, true
}

// tsDemuxer extracts elementary ADTS AAC payloads from MPEG-TS PID 0x1100
// and decrypts Xiaomi's AES-128-CBC PES prefix when stream keys are present.
type tsDemuxer struct {
	pes  []byte
	keys *StreamKeys
}

func newTSDemuxer(keys *StreamKeys) *tsDemuxer {
	var cp *StreamKeys
	if keys != nil {
		k := *keys
		cp = &k
	}
	return &tsDemuxer{keys: cp}
}

func (d *tsDemuxer) pushTS(packet []byte) ([][]byte, error) {
	if len(packet) != 188 || packet[0] != 0x47 {
		return nil, nil
	}
	pid := (uint16(packet[1]&0x1f) << 8) | uint16(packet[2])
	if pid != miplayAudioPID {
		return nil, nil
	}
	adaptation := (packet[3] >> 4) & 0x03
	if adaptation == 0 || adaptation == 2 {
		return nil, nil
	}
	off := 4
	if adaptation == 3 {
		off = 5 + int(packet[4])
	}
	if off >= len(packet) {
		return nil, nil
	}
	var out [][]byte
	if packet[1]&0x40 != 0 {
		if len(d.pes) > 0 {
			if elem, err := d.finishPES(); err != nil {
				return nil, err
			} else if len(elem) > 0 {
				out = append(out, elem)
			}
		}
	}
	d.pes = append(d.pes, packet[off:]...)
	if len(d.pes) >= 6 {
		declared := int(binary.BigEndian.Uint16(d.pes[4:6]))
		if declared > 0 && len(d.pes) >= declared+6 {
			if elem, err := d.finishPES(); err != nil {
				return nil, err
			} else if len(elem) > 0 {
				out = append(out, elem)
			}
		}
	}
	return out, nil
}

func (d *tsDemuxer) finishPES() ([]byte, error) {
	pes := d.pes
	d.pes = nil
	if len(pes) < 9 || pes[0] != 0 || pes[1] != 0 || pes[2] != 1 || pes[3] != 0xc0 {
		return nil, nil
	}
	declared := int(binary.BigEndian.Uint16(pes[4:6]))
	if declared > 0 && declared+6 < len(pes) {
		pes = pes[:declared+6]
	}
	payloadOff := 9 + int(pes[8])
	if payloadOff >= len(pes) {
		return nil, nil
	}
	elem := append([]byte(nil), pes[payloadOff:]...)
	if isADTS(elem) || d.keys == nil {
		return elem, nil
	}
	if iv, ok := pesPrivateDataIV(pes, payloadOff); ok {
		d.keys.StreamIV = iv
	}
	encLen := len(elem)
	if encLen > 256 {
		encLen = 256
	}
	encLen = (encLen / 16) * 16
	if encLen > 0 {
		block, err := aes.NewCipher(d.keys.StreamKey[:])
		if err != nil {
			return nil, err
		}
		cipher.NewCBCDecrypter(block, d.keys.StreamIV[:]).CryptBlocks(elem[:encLen], elem[:encLen])
	}
	return elem, nil
}

func pesPrivateDataIV(pes []byte, payloadOff int) ([16]byte, bool) {
	var iv [16]byte
	if len(pes) < 9 || payloadOff > len(pes) || pes[7]&0x01 == 0 {
		return iv, false
	}
	cur := 9
	flags := pes[7]
	if flags&0x80 != 0 {
		cur += 5
		if flags&0xc0 == 0xc0 {
			cur += 5
		}
	}
	if flags&0x20 != 0 {
		cur += 6
	}
	if flags&0x10 != 0 {
		cur += 3
	}
	if cur+17 > payloadOff || pes[cur]&0x80 == 0 {
		return iv, false
	}
	copy(iv[:], pes[cur+1:cur+17])
	return iv, true
}

func isADTS(b []byte) bool {
	return len(b) >= 7 && b[0] == 0xff && b[1]&0xf6 == 0xf0
}

func adtsFrameLen(b []byte) int {
	if len(b) < 7 {
		return 0
	}
	return (int(b[3]&0x03) << 11) | (int(b[4]) << 3) | (int(b[5]) >> 5)
}

func adtsHeaderLen(b []byte) int {
	if len(b) < 2 {
		return 7
	}
	if b[1]&1 == 0 {
		return 9
	}
	return 7
}

type adtsFramer struct {
	buf []byte
}

func (f *adtsFramer) push(data []byte) [][]byte {
	f.buf = append(f.buf, data...)
	var frames [][]byte
	off := 0
	for {
		rem := f.buf[off:]
		if len(rem) < 2 {
			break
		}
		if !(rem[0] == 0xff && rem[1]&0xf6 == 0xf0) {
			found := -1
			for i := 1; i+1 < len(rem); i++ {
				if rem[i] == 0xff && rem[i+1]&0xf6 == 0xf0 {
					found = i
					break
				}
			}
			if found < 0 {
				keepFF := len(f.buf) > 0 && f.buf[len(f.buf)-1] == 0xff
				f.buf = f.buf[:0]
				if keepFF {
					f.buf = append(f.buf, 0xff)
				}
				off = 0
				break
			}
			off += found
			continue
		}
		if len(rem) < 7 {
			break
		}
		flen := adtsFrameLen(rem)
		hlen := adtsHeaderLen(rem)
		if flen <= hlen {
			off++
			continue
		}
		if len(rem) < flen {
			break
		}
		frames = append(frames, append([]byte(nil), rem[:flen]...))
		off += flen
	}
	if off > 0 {
		f.buf = append(f.buf[:0], f.buf[off:]...)
	}
	if len(f.buf) > maxADTSBufferBytes {
		keepFF := f.buf[len(f.buf)-1] == 0xff
		f.buf = f.buf[:0]
		if keepFF {
			f.buf = append(f.buf, 0xff)
		}
	}
	return frames
}

// runRTSPMediaSession connects to the sender's WFD RTSP port, negotiates
// interleaved TCP RTP/MP2T audio sockets, demuxes & decrypts ADTS AAC, and
// decodes to 44.1kHz stereo S16LE PCM piped to pcmSink.
func runRTSPMediaSession(
	ctx context.Context,
	host string,
	port int,
	keys *StreamKeys,
	ffmpegPath string,
	paused *atomic.Bool,
	gen uint64,
	currentGen *atomic.Uint64,
	openPCM func(ctx context.Context) (writePCM func([]byte) error, closePCM func(), err error),
) error {
	remote := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := net.Dialer{Timeout: 5 * time.Second}
	ctrl, err := dialer.DialContext(ctx, "tcp4", remote)
	if err != nil {
		return fmt.Errorf("连接小米妙播 RTSP 源 %s 失败: %w", remote, err)
	}
	defer ctrl.Close()
	if tc, ok := ctrl.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	sessCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	defer wg.Wait()

	var (
		input           []byte
		sentOptions     bool
		dataConnected   bool
		imagePort       int
		multiPort       int
		presentationURL = fmt.Sprintf("rtsp://%s/wfd1.0/streamid=0", host)
		sessionID       string
		localChallenge  = randomHex(16)
		latencyCSeq     = uint32(1000)
		nextLatencyAt   = time.Now().Add(250 * time.Millisecond)
		rtpCount        atomic.Uint64
	)

	buf := make([]byte, 8192)
	for {
		if sessCtx.Err() != nil || currentGen.Load() != gen {
			return nil
		}
		if sessionID != "" && time.Now().After(nextLatencyAt) {
			if pkts := rtpCount.Load(); pkts > 0 {
				req := fmt.Sprintf("VIDEO_LATENCY rtsp://localhost/wfd1.0 RTSP/1.0\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: %d\r\nContent-Type: text/parameters\r\nlatency:120\r\nbitrate:256000\r\nrtpPacketNum:%d\r\nContent-Length:0\r\n\r\n",
					latencyCSeq, pkts)
				latencyCSeq++
				_ = ctrl.SetWriteDeadline(time.Now().Add(3 * time.Second))
				_, _ = io.WriteString(ctrl, req)
			}
			nextLatencyAt = time.Now().Add(250 * time.Millisecond)
		}

		msg, err := tryParseRTSPMessage(&input)
		if err != nil {
			return err
		}
		if msg == nil {
			_ = ctrl.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
			n, rerr := ctrl.Read(buf)
			if n > 0 {
				input = append(input, buf[:n]...)
			}
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					continue
				}
				if errors.Is(rerr, io.EOF) {
					return nil
				}
				return rerr
			}
			continue
		}

		cseq := msg.header("cseq")
		if cseq == "" {
			cseq = "0"
		}
		if msg.isResponse() {
			if cseq == "2" && strings.Contains(msg.startLine, "200") {
				if sess := msg.header("session"); sess != "" {
					sessionID, _, _ = strings.Cut(sess, ";")
					sessionID = strings.TrimSpace(sessionID)
				}
				playReq := fmt.Sprintf("PLAY %s RTSP/1.0\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: 3\r\nSession: %s\r\n\r\n",
					presentationURL, sessionID)
				_ = ctrl.SetWriteDeadline(time.Now().Add(3 * time.Second))
				if _, err := io.WriteString(ctrl, playReq); err != nil {
					return err
				}
			} else if cseq == "3" && strings.Contains(msg.startLine, "200") {
				paused.Store(false)
			}
			continue
		}

		fields := strings.Fields(msg.startLine)
		method := ""
		if len(fields) > 0 {
			method = strings.ToUpper(fields[0])
		}
		_ = ctrl.SetWriteDeadline(time.Now().Add(3 * time.Second))
		switch method {
		case "OPTIONS":
			var resp string
			if keys != nil {
				ack := ""
				if ch := msg.header("authmsg"); ch != "" {
					ack = hmacSHA256Hex(keys.AuthKey[:], []byte(ch))
				}
				resp = fmt.Sprintf("RTSP/1.0 200 OK\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: %s\r\nPublic: org.wfa.wfd1.0, GET_PARAMETER, SET_PARAMETER\r\nauthKeyType:2\r\nauthAlgorithmVal:4\r\nauthMsgAck:%s\r\n\r\n",
					cseq, ack)
			} else {
				resp = fmt.Sprintf("RTSP/1.0 200 OK\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: %s\r\nPublic: org.wfa.wfd1.0, GET_PARAMETER, SET_PARAMETER\r\n\r\n",
					cseq)
			}
			if _, err := io.WriteString(ctrl, resp); err != nil {
				return err
			}
			if !sentOptions {
				sentOptions = true
				authHdr := ""
				if keys != nil {
					authHdr = fmt.Sprintf("authMsg:%s\r\n", localChallenge)
				}
				req := fmt.Sprintf("OPTIONS * RTSP/1.0\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: 1\r\nRequire: org.wfa.wfd1.0\r\nlib_version: audio-display-release2.1 2.1.5071614\r\n%s\r\n",
					authHdr)
				if _, err := io.WriteString(ctrl, req); err != nil {
					return err
				}
			}
		case "GET_PARAMETER":
			bodyText := string(msg.body)
			if strings.Contains(bodyText, "wfd_audio_codecs_v2") {
				if !dataConnected {
					imgConn, err := dialer.DialContext(sessCtx, "tcp4", remote)
					if err != nil {
						return fmt.Errorf("连接妙播图像辅助通道失败: %w", err)
					}
					audioConn, err := dialer.DialContext(sessCtx, "tcp4", remote)
					if err != nil {
						_ = imgConn.Close()
						return fmt.Errorf("连接妙播音频数据通道失败: %w", err)
					}
					imagePort = imgConn.LocalAddr().(*net.TCPAddr).Port
					multiPort = audioConn.LocalAddr().(*net.TCPAddr).Port
					dataConnected = true

					wg.Add(1)
					go func() {
						defer wg.Done()
						defer imgConn.Close()
						drain := make([]byte, 8192)
						for sessCtx.Err() == nil && currentGen.Load() == gen {
							_ = imgConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
							n, err := imgConn.Read(drain)
							if err != nil {
								if ne, ok := err.(net.Error); ok && ne.Timeout() {
									continue
								}
								return
							}
							if n == 0 {
								return
							}
						}
					}()

					wg.Add(1)
					go func() {
						defer wg.Done()
						defer audioConn.Close()
						if err := runAudioDataLoop(sessCtx, audioConn, keys, ffmpegPath, paused, gen, currentGen, &rtpCount, openPCM); err != nil && sessCtx.Err() == nil && currentGen.Load() == gen {
							log.Printf("MiPlay 音频流结束: %v", err)
						}
					}()
				}
				respBody := "wfd_audio_codecs_v2: 15 3 3\r\n" +
					"wfd_video_formats: none\r\n" +
					"wfd_video_enctype: none\r\n" +
					"wfd_video_gamuttype: none\r\n" +
					"wfd_video_bitrate: none\r\n" +
					"wfd_current_video_info: none\r\n" +
					"wfd_client_rtp_ports: RTP/AVP/TCP;interleaved mode=play\r\n" +
					"miplay_support_image: none\r\n" +
					"wfd_standby_resume_capability: supported\r\n" +
					"wfd_content_SP_protection: 4 1 256 3 1 1 0 0\r\n" +
					"wfd_support_secure_win:enable\r\n" +
					"device_info: -1 -1 -1 -1 -1 -1 -1\r\n"
				if err := sendRTSPResponse(ctrl, cseq, respBody); err != nil {
					return err
				}
			} else {
				if err := sendRTSPResponse(ctrl, cseq, ""); err != nil {
					return err
				}
			}
		case "SET_PARAMETER":
			bodyText := string(msg.body)
			for _, line := range strings.Split(bodyText, "\n") {
				if v, ok := strings.CutPrefix(strings.TrimSpace(line), "wfd_presentation_URL:"); ok {
					if f := strings.Fields(v); len(f) > 0 {
						presentationURL = f[0]
					}
				}
			}
			if err := sendRTSPResponse(ctrl, cseq, ""); err != nil {
				return err
			}
			if strings.Contains(bodyText, "wfd_trigger_method: SETUP") {
				if !dataConnected {
					return errors.New("MiPlay SETUP arrived before data sockets connected")
				}
				setupReq := fmt.Sprintf("SETUP %s RTSP/1.0\r\nUser-Agent: stagefright/1.1 (Linux;Android 4.1)\r\nCSeq: 2\r\nTransport: RTP/AVP/TCP;interleaved=0-1\r\nMultiPort: image_port=%d;multi_port=%d\r\n\r\n",
					presentationURL, imagePort, multiPort)
				if _, err := io.WriteString(ctrl, setupReq); err != nil {
					return err
				}
			}
		case "PAUSE":
			paused.Store(true)
			if err := sendRTSPResponse(ctrl, cseq, ""); err != nil {
				return err
			}
		case "PLAY":
			paused.Store(false)
			if err := sendRTSPResponse(ctrl, cseq, ""); err != nil {
				return err
			}
		case "TEARDOWN":
			_ = sendRTSPResponse(ctrl, cseq, "")
			return nil
		default:
			if err := sendRTSPResponse(ctrl, cseq, ""); err != nil {
				return err
			}
		}
	}
}

func runAudioDataLoop(
	ctx context.Context,
	conn net.Conn,
	keys *StreamKeys,
	ffmpegPath string,
	paused *atomic.Bool,
	gen uint64,
	currentGen *atomic.Uint64,
	rtpCount *atomic.Uint64,
	openPCM func(ctx context.Context) (writePCM func([]byte) error, closePCM func(), err error),
) error {
	if ffmpegPath == "" {
		return errors.New("解码小米妙播 AAC 音频需要 FFmpeg")
	}
	decCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	writePCM, closePCM, err := openPCM(decCtx)
	if err != nil {
		return err
	}
	defer closePCM()

	// Decode ADTS AAC stream to 44.1kHz stereo S16LE PCM for universal output
	// (both local USB ALSA soundcards and Xiaomi cloud speaker MP3 streams).
	cmd := exec.CommandContext(decCtx, ffmpegPath,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "aac", "-i", "pipe:0",
		"-vn", "-ar", "44100", "-ac", "2",
		"-c:a", "pcm_s16le", "-f", "s16le", "pipe:1",
	)
	decIn, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	decOut, err := cmd.StdoutPipe()
	if err != nil {
		_ = decIn.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = decIn.Close()
		_ = decOut.Close()
		return fmt.Errorf("启动妙播 AAC 解码失败: %w", err)
	}

	pcmDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		var carry []byte
		for {
			n, rerr := decOut.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if len(carry) > 0 {
					chunk = append(carry, chunk...)
					carry = nil
				}
				rem := len(chunk) % 4
				if rem > 0 {
					carry = append([]byte(nil), chunk[len(chunk)-rem:]...)
					chunk = chunk[:len(chunk)-rem]
				}
				if len(chunk) > 0 && !paused.Load() {
					if werr := writePCM(chunk); werr != nil {
						pcmDone <- werr
						return
					}
				}
			}
			if rerr != nil {
				if rerr == io.EOF {
					pcmDone <- nil
				} else {
					pcmDone <- rerr
				}
				return
			}
		}
	}()

	defer func() {
		_ = decIn.Close()
		cancel()
		_ = cmd.Wait()
		<-pcmDone
	}()

	demux := newTSDemuxer(keys)
	framer := &adtsFramer{}
	var hdr [4]byte
	rtpBuf := make([]byte, 2048)

	readExact := func(dst []byte) error {
		off := 0
		for off < len(dst) {
			if decCtx.Err() != nil || currentGen.Load() != gen {
				return io.EOF
			}
			_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			n, err := conn.Read(dst[off:])
			if n > 0 {
				off += n
			}
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					continue
				}
				return err
			}
		}
		return nil
	}

	for {
		if err := readExact(hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if hdr[0] != '$' {
			return fmt.Errorf("unexpected MiPlay RTP marker 0x%02x", hdr[0])
		}
		pktLen := int(binary.BigEndian.Uint16(hdr[2:4]))
		if pktLen < 12 || pktLen > 65535 {
			return fmt.Errorf("invalid MiPlay RTP length %d", pktLen)
		}
		if cap(rtpBuf) < pktLen {
			rtpBuf = make([]byte, pktLen)
		}
		pkt := rtpBuf[:pktLen]
		if err := readExact(pkt); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		payload, _, ok := parseRTPPayload(pkt)
		if !ok {
			continue
		}
		rtpCount.Add(1)
		for off := 0; off+188 <= len(payload); off += 188 {
			pesChunks, err := demux.pushTS(payload[off : off+188])
			if err != nil {
				return err
			}
			for _, elem := range pesChunks {
				for _, frame := range framer.push(elem) {
					if _, err := decIn.Write(frame); err != nil {
						return err
					}
				}
			}
		}
	}
}
