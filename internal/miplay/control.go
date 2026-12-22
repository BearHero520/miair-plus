package miplay

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/bits"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultControlPort = 8899
	miplayProtoVersion = "2.1.5071614"

	cmdGetVersion         = 0x36
	cmdGetVersionAck      = 0x37
	cmdDeviceID           = 0x28
	cmdAuthAck            = 0x29
	cmdSafetyInfo         = 0x00
	cmdSafetyInfoAck      = 0x01
	cmdSafetyAuth         = 0x02
	cmdSafetyAuthAck      = 0x03
	cmdGetDeviceInfo      = 0x1e
	cmdGetDeviceInfoAck   = 0x1f
	cmdSetDeviceInfo      = 0x58
	cmdSetDeviceInfoAck   = 0x59
	cmdGetMirrorMode      = 0x34
	cmdGetMirrorModeAck   = 0x35
	cmdSetMirrorKey       = 0x6c
	cmdSetMirrorKeyAck    = 0x6d
	cmdOpen               = 0x00
	cmdOpenAck            = 0x01
	cmdPause              = 0x04
	cmdPauseAck           = 0x05
	cmdResume             = 0x06
	cmdResumeAck          = 0x07
	cmdSetVolume          = 0x0c
	cmdSetVolumeAck       = 0x0d
	cmdGetVolume          = 0x0e
	cmdGetVolumeAck       = 0x0f
	cmdSetMediaInfo       = 0x12
	cmdSetMediaInfoAck    = 0x13
	cmdGetMediaInfo       = 0x14
	cmdHeartBeat          = 0x1a
	cmdHeartBeatAck       = 0x1b
	cmdGetState           = 0x1c
	cmdGetStateAck        = 0x1d
	cmdNotify             = 0x22
	cmdSetPlaySource      = 0x40
	cmdSetPlaySourceAck   = 0x41
	cmdSetPosition        = 0x56
	cmdSetPositionAck     = 0x57
	cmdSetMediaState      = 0x5e
	cmdSetMediaStateAck   = 0x5f

	nsAloneMediaPlayer         = 0x04
	cmdAloneSetState           = 0x14
	cmdAloneSetStateAck        = 0x15
	cmdAloneGetState           = 0x16
	cmdAloneGetStateAck        = 0x17
	cmdAloneSetMediaInfo       = 0x18
	cmdAloneSetMediaInfoAck    = 0x19

	firstNotifySeq       = 8
	maxControlBodyLength = 16 * 1024 * 1024
)

var (
	miplaySafetyMagic          = []byte{0x00, 0x07, 0x01, 0xe0}
	mobileAudioStreamingModeAck = []byte{0, 0, 0, 0, 1}
	emptyMediaInfoNotify       = []byte{
		0x0b, 'm', 'e', 'd', 'i', 'a', 'I', 'n', 'f', 'o', 'E', 'x',
		0x16, 0x00, 0x00, 0x00, 0x0c,
		0x06, 'm', 'T', 'i', 't', 'l', 'e',
		0x14, 0x00, 0x00, 0x00, 0x00,
	}
	integrityTable [256]uint32
)

func init() {
	for i := 0; i < 256; i++ {
		v := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if v&0x80000000 != 0 {
				v = (v << 1) ^ 0x04c11db7
			} else {
				v <<= 1
			}
		}
		integrityTable[i] = bits.ReverseBytes32(v)
	}
}

func miplayIntegrityCRC(data []byte) uint32 {
	v := uint32(0xffffffff)
	for _, b := range data {
		v = integrityTable[byte(v)^b] ^ (v >> 8)
	}
	return v
}

// StreamKeys holds the 16-byte RTSP auth key and MPEG-TS AES-128-CBC key/IV.
type StreamKeys struct {
	AuthKey   [16]byte
	StreamKey [16]byte
	StreamIV  [16]byte
}

func parseStreamKeys(authKey, streamKey, streamIV string) (*StreamKeys, error) {
	if len(authKey) != 16 || len(streamKey) != 16 || len(streamIV) != 16 {
		return nil, errors.New("MiPlay 流密钥长度必须为 16 字节")
	}
	k := &StreamKeys{}
	copy(k.AuthKey[:], authKey)
	copy(k.StreamKey[:], streamKey)
	copy(k.StreamIV[:], streamIV)
	return k, nil
}

// controlCipher implements Xiaomi MiPlay's stateful chained AES-128-CBC envelope
// with zero-padding and byte-swapped CRC-32 integrity validation.
type controlCipher struct {
	key [16]byte
	iv  [16]byte
}

func newControlCipher(key [16]byte) *controlCipher {
	return &controlCipher{key: key, iv: key}
}

func (c *controlCipher) encrypt(plain []byte) ([]byte, error) {
	pad := 16 - (len(plain) % 16)
	buf := make([]byte, len(plain)+pad)
	copy(buf, plain)
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return nil, err
	}
	cipher.NewCBCEncrypter(block, c.iv[:]).CryptBlocks(buf, buf)
	copy(c.iv[:], buf[len(buf)-16:])

	out := make([]byte, 9+len(buf))
	copy(out[:4], miplaySafetyMagic)
	out[4] = byte(pad)
	binary.BigEndian.PutUint32(out[5:9], miplayIntegrityCRC(buf))
	copy(out[9:], buf)
	return out, nil
}

func (c *controlCipher) decrypt(body []byte) ([]byte, error) {
	if len(body) < 25 || (len(body)-9)%16 != 0 {
		return nil, fmt.Errorf("invalid encrypted MiPlay body length %d", len(body))
	}
	pad := int(body[4])
	ct := append([]byte(nil), body[9:]...)
	gotCRC := binary.BigEndian.Uint32(body[5:9])
	wantCRC := miplayIntegrityCRC(ct)
	if gotCRC != wantCRC {
		return nil, fmt.Errorf("MiPlay integrity mismatch: got %08x want %08x", gotCRC, wantCRC)
	}
	var nextIV [16]byte
	copy(nextIV[:], ct[len(ct)-16:])
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return nil, err
	}
	cipher.NewCBCDecrypter(block, c.iv[:]).CryptBlocks(ct, ct)
	c.iv = nextIV
	if pad == 0 || pad > 16 || pad > len(ct) {
		return nil, fmt.Errorf("invalid MiPlay padding %d", pad)
	}
	return ct[:len(ct)-pad], nil
}

func generateAuthKey(local, remote *net.TCPAddr) string {
	raw := fmt.Sprintf("%s%d%s%d", local.IP.String(), local.Port, remote.IP.String(), remote.Port)
	var mapped strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			mapped.WriteRune(r + 0x31)
		} else {
			mapped.WriteRune(r)
		}
	}
	sum := md5.Sum([]byte(mapped.String()))
	return hex.EncodeToString(sum[:])
}

func numericDeviceID(deviceID string) string {
	sum := md5.Sum([]byte(deviceID))
	n := binary.BigEndian.Uint64(sum[:8]) % 100000000000000
	return fmt.Sprintf("%014d", n)
}

func hmacSHA256Hex(key, msg []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(msg)
	return hex.EncodeToString(mac.Sum(nil))
}

func wrapPayload(key string, data []byte) ([]byte, error) {
	if len(key) > 255 || len(data) > 255 {
		return nil, errors.New("MiPlay wrapped payload exceeds 255 bytes")
	}
	out := make([]byte, 0, 6+len(key)+len(data))
	out = append(out, byte(len(key)))
	out = append(out, key...)
	var dt [4]byte
	binary.LittleEndian.PutUint32(dt[:], 30)
	out = append(out, dt[:]...)
	out = append(out, byte(len(data)))
	out = append(out, data...)
	return out, nil
}

func unwrapPayload(body []byte) (key string, dataType uint32, data []byte, err error) {
	if len(body) < 6 {
		return "", 0, nil, errors.New("truncated MiPlay wrapper")
	}
	klen := int(body[0])
	if len(body) < 6+klen {
		return "", 0, nil, errors.New("truncated MiPlay wrapper key")
	}
	key = string(body[1 : 1+klen])
	dataType = binary.LittleEndian.Uint32(body[1+klen : 5+klen])
	dlen := int(body[5+klen])
	if len(body) < 6+klen+dlen {
		return "", 0, nil, errors.New("truncated MiPlay wrapper data")
	}
	data = append([]byte(nil), body[6+klen:6+klen+dlen]...)
	return key, dataType, data, nil
}

type incomingFrame struct {
	outerType byte
	command   byte
	sequence  uint16
	encrypted bool
	body      []byte
}

func readControlFrame(r io.Reader, c *controlCipher) (incomingFrame, error) {
	var hdr [9]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return incomingFrame{}, err
	}
	if hdr[0] != '$' {
		return incomingFrame{}, fmt.Errorf("invalid MiPlay control header byte 0x%02x", hdr[0])
	}
	bodyLen := int(binary.BigEndian.Uint32(hdr[5:9]))
	if bodyLen < 0 || bodyLen > maxControlBodyLength {
		return incomingFrame{}, fmt.Errorf("invalid MiPlay control body length %d", bodyLen)
	}
	body := make([]byte, bodyLen)
	if bodyLen > 0 {
		if _, err := io.ReadFull(r, body); err != nil {
			return incomingFrame{}, err
		}
	}
	encrypted := bytes.HasPrefix(body, miplaySafetyMagic)
	var err error
	if encrypted {
		body, err = c.decrypt(body)
		if err != nil {
			return incomingFrame{}, err
		}
	} else if hdr[1] == 0x14 {
		_, _, body, err = unwrapPayload(body)
		if err != nil {
			return incomingFrame{}, err
		}
	}
	return incomingFrame{
		outerType: hdr[1],
		command:   hdr[2],
		sequence:  binary.BigEndian.Uint16(hdr[3:5]),
		encrypted: encrypted,
		body:      body,
	}, nil
}

type wireMode int

const (
	wireRaw wireMode = iota
	wirePlainWrapper
	wireEncryptedRaw
	wireEncryptedWrapper
)

type outgoingFrame struct {
	outerOverride *byte
	command       byte
	sequence      uint16
	body          []byte
	mode          wireMode
	wrapperKey    string
}

func writeControlFrame(w io.Writer, outerType, cmd byte, seq uint16, body []byte) error {
	var hdr [9]byte
	hdr[0] = '$'
	hdr[1] = outerType
	hdr[2] = cmd
	binary.BigEndian.PutUint16(hdr[3:5], seq)
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(body)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(body) > 0 {
		_, err := w.Write(body)
		return err
	}
	return nil
}

func parseJSONPayload(body []byte) map[string]any {
	candidate := body
	if len(body) > 0 && body[0] <= 8 {
		if _, _, inner, err := unwrapPayload(body); err == nil {
			candidate = inner
		}
	}
	var out map[string]any
	if json.Unmarshal(candidate, &out) == nil {
		return out
	}
	return nil
}

func parseWFDURL(raw string) (string, int, error) {
	s := strings.TrimSpace(strings.TrimRight(raw, "\x00"))
	rest, ok := strings.CutPrefix(s, "wfd://")
	if !ok {
		return "", 0, fmt.Errorf("invalid WFD URL: %q", s)
	}
	authority, _, _ := strings.Cut(rest, "?")
	host, portStr, err := net.SplitHostPort(authority)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("invalid WFD port: %q", portStr)
	}
	if net.ParseIP(host) == nil {
		return "", 0, fmt.Errorf("invalid WFD host: %q", host)
	}
	return host, port, nil
}

func buildDeviceInfoPayload(shortID, model string, devType DeviceType) []byte {
	entries := [][2]string{
		{"alonePlayCapacity", "0"},
		{"canAlonePlayCtrl", "0"},
		{"canHeadsetCtrl", "0"},
		{"canRevCtrl", "1"},
		{"channel", ""},
		{"deviceId", shortID},
		{"deviceType", strconv.Itoa(int(devType))},
		{"model", model},
		{"needAblum", "1"},
		{"needLrc", "1"},
		{"needPos", "1"},
		{"romVersion", ""},
		{"support", "audio"},
	}
	var b bytes.Buffer
	b.Write([]byte{0x00, 0x01, 0x55})
	for _, kv := range entries {
		k, v := []byte(kv[0]), []byte(kv[1])
		b.WriteByte(byte(len(k)))
		b.Write(k)
		b.WriteByte(0x0c)
		_ = binary.Write(&b, binary.BigEndian, uint16(len(v)))
		b.Write(v)
	}
	return b.Bytes()
}

func encodeVolumeNotification(percent uint32) []byte {
	if percent > 100 {
		percent = 100
	}
	out := make([]byte, 12)
	out[0] = 6
	copy(out[1:7], "volume")
	out[7] = 7
	binary.BigEndian.PutUint32(out[8:12], percent)
	return out
}

func encodeGetVolumeAck(percent uint32) []byte {
	if percent > 100 {
		percent = 100
	}
	out := make([]byte, 5)
	out[0] = 0
	binary.BigEndian.PutUint32(out[1:5], percent)
	return out
}

func decodeVolumePercent(body []byte) uint32 {
	if len(body) < 4 {
		return 100
	}
	v := int32(binary.BigEndian.Uint32(body[:4]))
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return uint32(v)
}

func decodePlaybackState(body []byte) (playing bool, ok bool) {
	var state uint32
	switch {
	case len(body) == 4:
		state = binary.BigEndian.Uint32(body)
	case len(body) >= 5 && body[0] == 0:
		state = binary.BigEndian.Uint32(body[1:5])
	default:
		obj := parseJSONPayload(body)
		if obj == nil {
			return false, false
		}
		found := false
		for _, k := range []string{"setState", "state", "mediaState", "playState"} {
			if raw, exists := obj[k]; exists {
				switch v := raw.(type) {
				case float64:
					state = uint32(v)
					found = true
				case string:
					if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
						state = uint32(n)
						found = true
					}
				}
			}
			if found {
				break
			}
		}
		if !found {
			return false, false
		}
	}
	switch state {
	case 2:
		return true, true
	case 3:
		return false, true
	default:
		return false, false
	}
}

func extractMediaMetadata(body []byte) (title, artist string, ok bool) {
	obj := parseJSONPayload(body)
	if obj == nil {
		return "", "", false
	}
	for _, nested := range []string{"mediaInfo", "mediaInfoEx", "metadata"} {
		if raw, exists := obj[nested]; exists {
			switch v := raw.(type) {
			case map[string]any:
				obj = v
			case string:
				var m map[string]any
				if json.Unmarshal([]byte(v), &m) == nil {
					obj = m
				}
			}
		}
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	title = getStr("mTitle", "title")
	artist = getStr("mArtist", "artist")
	return title, artist, title != "" || artist != ""
}

func encodeReverseControlBool(key string) []byte {
	out := make([]byte, 0, len(key)+3)
	out = append(out, byte(len(key)))
	out = append(out, key...)
	out = append(out, 0x00, 0x01)
	return out
}

type controlHub struct {
	mu           sync.Mutex
	conns        map[uint64]net.Conn
	routes       map[uint64]*controlRoute
	active       *activeControlSession
	streamKeys   map[string]StreamKeys
	mediaGen     atomic.Uint64
	volume       atomic.Uint32
	sourceName   string
	onMediaOpen  func(ctx context.Context, host string, port int, keys *StreamKeys, paused *atomic.Bool, gen uint64)
	onVolume     func(int)
	onMetadata   func(title, artist string)
	onState      func(playing bool)
	onSource     func(name string)
	nextSession  atomic.Uint64
}

type controlRoute struct {
	remoteIP string
	tx       chan outgoingFrame
	seq      *atomic.Uint32
	revReady bool
	srcReady bool
	updated  time.Time
}

type activeControlSession struct {
	id       uint64
	remoteIP string
	tx       chan outgoingFrame
	seq      *atomic.Uint32
	paused   *atomic.Bool
}

func newControlHub(initialVol int) *controlHub {
	if initialVol < 0 {
		initialVol = 0
	} else if initialVol > 100 {
		initialVol = 100
	}
	h := &controlHub{
		conns:      map[uint64]net.Conn{},
		routes:     map[uint64]*controlRoute{},
		streamKeys: map[string]StreamKeys{},
	}
	h.volume.Store(uint32(initialVol))
	return h
}

func nextNotifySeq(counter *atomic.Uint32) uint16 {
	for {
		cur := counter.Load()
		next := cur + 1
		if next > 0xffff {
			next = 1
		}
		if counter.CompareAndSwap(cur, next) {
			return uint16(cur)
		}
	}
}

func (h *controlHub) registerConn(id uint64, conn net.Conn) {
	h.mu.Lock()
	h.conns[id] = conn
	h.mu.Unlock()
}

func (h *controlHub) registerRoute(id uint64, remoteIP string, tx chan outgoingFrame, seq *atomic.Uint32) {
	h.mu.Lock()
	h.routes[id] = &controlRoute{
		remoteIP: remoteIP,
		tx:       tx,
		seq:      seq,
		updated:  time.Now(),
	}
	h.mu.Unlock()
}

func (h *controlHub) unregister(id uint64) {
	h.mu.Lock()
	delete(h.conns, id)
	delete(h.routes, id)
	if h.active != nil && h.active.id == id {
		h.active = nil
	}
	h.mu.Unlock()
}

func (h *controlHub) closeAll() {
	h.mediaGen.Add(1)
	h.mu.Lock()
	conns := make([]net.Conn, 0, len(h.conns))
	for _, c := range h.conns {
		conns = append(conns, c)
	}
	h.conns = map[uint64]net.Conn{}
	h.routes = map[uint64]*controlRoute{}
	h.active = nil
	h.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (h *controlHub) activate(id uint64, remoteIP string, tx chan outgoingFrame, seq *atomic.Uint32) (uint64, *atomic.Bool) {
	gen := h.mediaGen.Add(1)
	paused := &atomic.Bool{}
	h.mu.Lock()
	h.active = &activeControlSession{
		id:       id,
		remoteIP: remoteIP,
		tx:       tx,
		seq:      seq,
		paused:   paused,
	}
	h.mu.Unlock()
	return gen, paused
}

func (h *controlHub) playbackStateFor(id uint64, remoteIP string) uint32 {
	h.mu.Lock()
	act := h.active
	h.mu.Unlock()
	if act == nil || (act.id != id && act.remoteIP != remoteIP) {
		return 0
	}
	if act.paused.Load() {
		return 3
	}
	return 2
}

func (h *controlHub) setPausedFor(id uint64, remoteIP string, paused bool) bool {
	h.mu.Lock()
	act := h.active
	h.mu.Unlock()
	if act == nil || (act.id != id && act.remoteIP != remoteIP) {
		return false
	}
	act.paused.Store(paused)
	return true
}

func (h *controlHub) preferredRoute(act *activeControlSession) (chan outgoingFrame, *atomic.Uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var best *controlRoute
	for _, r := range h.routes {
		if r.remoteIP != act.remoteIP {
			continue
		}
		if best == nil ||
			(r.revReady && !best.revReady) ||
			(r.revReady == best.revReady && r.srcReady && !best.srcReady) ||
			(r.revReady == best.revReady && r.srcReady == best.srcReady && r.updated.After(best.updated)) {
			best = r
		}
	}
	if best != nil {
		return best.tx, best.seq
	}
	return act.tx, act.seq
}

// SendAction sends a reverse control command ("pause", "play", "prev", "next") to the active Xiaomi phone.
func (h *controlHub) SendAction(action string) error {
	h.mu.Lock()
	act := h.active
	h.mu.Unlock()
	if act == nil {
		return errors.New("当前没有活动的 Xiaomi 妙播会话")
	}
	var body []byte
	switch action {
	case "pause":
		body = encodeReverseControlBool("key-pause")
		act.paused.Store(true)
	case "play", "resume":
		body = encodeReverseControlBool("key-resume")
		act.paused.Store(false)
	case "prev":
		body = encodeReverseControlBool("key-prev")
	case "next":
		body = encodeReverseControlBool("key-next")
	default:
		return fmt.Errorf("不支持的妙播控制动作: %s", action)
	}
	tx, seq := h.preferredRoute(act)
	select {
	case tx <- outgoingFrame{command: cmdNotify, sequence: nextNotifySeq(seq), body: body, mode: wireEncryptedRaw}:
		return nil
	default:
		return errors.New("妙播控制通道繁忙")
	}
}

// SetVolume synchronizes a receiver-side volume change back to the Xiaomi phone slider.
func (h *controlHub) SetVolume(percent int) {
	if percent < 0 {
		percent = 0
	} else if percent > 100 {
		percent = 100
	}
	h.volume.Store(uint32(percent))
	h.mu.Lock()
	act := h.active
	h.mu.Unlock()
	if act == nil {
		return
	}
	tx, seq := h.preferredRoute(act)
	select {
	case tx <- outgoingFrame{
		command:  cmdNotify,
		sequence: nextNotifySeq(seq),
		body:     encodeVolumeNotification(uint32(percent)),
		mode:     wireEncryptedRaw,
	}:
	default:
	}
}

func (h *controlHub) serveSession(ctx context.Context, conn net.Conn, shortID, model string, devType DeviceType) error {
	sessionID := h.nextSession.Add(1)
	h.registerConn(sessionID, conn)
	defer func() {
		h.unregister(sessionID)
		_ = conn.Close()
	}()

	localAddr, _ := conn.LocalAddr().(*net.TCPAddr)
	remoteAddr, _ := conn.RemoteAddr().(*net.TCPAddr)
	if localAddr == nil || remoteAddr == nil {
		return errors.New("MiPlay 控制连接缺少 TCP 地址")
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	authKey := generateAuthKey(localAddr, remoteAddr)
	var keyBytes [16]byte
	copy(keyBytes[:], authKey[:16])

	tx := make(chan outgoingFrame, 32)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		wc := newControlCipher(keyBytes)
		for {
			select {
			case <-ctx.Done():
				return
			case out, ok := <-tx:
				if !ok {
					return
				}
				var outer byte
				var wireBody []byte
				var err error
				switch out.mode {
				case wireRaw:
					outer = 0x00
					wireBody = out.body
				case wirePlainWrapper:
					outer = 0x14
					wireBody, err = wrapPayload(out.wrapperKey, out.body)
				case wireEncryptedRaw:
					outer = 0x00
					wireBody, err = wc.encrypt(out.body)
				case wireEncryptedWrapper:
					outer = 0x14
					var wrapped []byte
					wrapped, err = wrapPayload(out.wrapperKey, out.body)
					if err == nil {
						wireBody, err = wc.encrypt(wrapped)
					}
				}
				if err != nil {
					return
				}
				if out.outerOverride != nil {
					outer = *out.outerOverride
				}
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := writeControlFrame(conn, outer, out.command, out.sequence, wireBody); err != nil {
					return
				}
			}
		}
	}()
	defer func() {
		close(tx)
		<-writerDone
	}()

	send := func(f outgoingFrame) error {
		select {
		case tx <- f:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-writerDone:
			return io.ErrClosedPipe
		}
	}

	notifySeq := &atomic.Uint32{}
	notifySeq.Store(firstNotifySeq)
	h.registerRoute(sessionID, remoteAddr.IP.String(), tx, notifySeq)

	// Publish initial plain numeric device ID as required by Xiaomi CmdSource.
	if err := send(outgoingFrame{command: cmdDeviceID, sequence: 4, body: []byte(numericDeviceID(shortID)), mode: wireRaw}); err != nil {
		return err
	}

	rc := newControlCipher(keyBytes)
	ownAuthMsg := randomHex(16)
	ownAuthPayload := []byte(fmt.Sprintf("{\n\t\"authMsg\": \"%s\" \n} \n", ownAuthMsg))
	authChallengeSent := false
	var pendingPeerAuthSeq uint16
	var pendingPeerAuthResp []byte
	var mirrorKeys *StreamKeys
	initialMediaNotifySent := false

	for {
		frame, err := readControlFrame(conn, rc)
		if err != nil {
			return err
		}

		// Handle 0x04xx standalone-player companion namespace separately.
		if frame.outerType == nsAloneMediaPlayer {
			ns := byte(nsAloneMediaPlayer)
			switch frame.command {
			case cmdAloneSetState:
				if err := send(outgoingFrame{outerOverride: &ns, command: cmdAloneSetStateAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
					return err
				}
				if playing, ok := decodePlaybackState(frame.body); ok && playing {
					if h.setPausedFor(sessionID, remoteAddr.IP.String(), false) && h.onState != nil {
						h.onState(true)
					}
				}
			case cmdAloneGetState:
				b := make([]byte, 5)
				binary.BigEndian.PutUint32(b[1:5], h.playbackStateFor(sessionID, remoteAddr.IP.String()))
				if err := send(outgoingFrame{outerOverride: &ns, command: cmdAloneGetStateAck, sequence: frame.sequence, body: b, mode: wireEncryptedRaw}); err != nil {
					return err
				}
			case cmdAloneSetMediaInfo:
				if err := send(outgoingFrame{outerOverride: &ns, command: cmdAloneSetMediaInfoAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
					return err
				}
				if title, artist, ok := extractMediaMetadata(frame.body); ok && h.onMetadata != nil {
					h.onMetadata(title, artist)
				}
			}
			continue
		}

		switch {
		case frame.command == cmdGetVersion:
			if err := send(outgoingFrame{command: cmdGetVersionAck, sequence: frame.sequence, body: []byte(miplayProtoVersion + "\x00"), mode: wireRaw}); err != nil {
				return err
			}
		case frame.command == cmdAuthAck:
			for _, msg := range []outgoingFrame{
				{command: cmdNotify, sequence: 5, body: []byte{4, 'm', 'o', 'd', 'e', 3, 2}, mode: wireRaw},
				{command: cmdNotify, sequence: 6, body: emptyMediaInfoNotify, mode: wireRaw},
				{command: cmdNotify, sequence: 7, body: []byte{5, 's', 't', 'a', 't', 'e', 3, 0}, mode: wireRaw},
			} {
				if err := send(msg); err != nil {
					return err
				}
			}
		case frame.command == cmdSafetyInfo && !frame.encrypted:
			resp := "{\n\t\"aesIvType\": \"2\",\n\t\"aesKeyType\": \"1\",\n\t\"authAlgorithmType\": \"4\",\n\t\"authKeyType\": \"1\",\n\t\"integrityType\": \"1\",\n\t\"result\": \"0\" \n} \n"
			if err := send(outgoingFrame{command: cmdSafetyInfoAck, sequence: frame.sequence, body: []byte(resp), mode: wirePlainWrapper, wrapperKey: "ack"}); err != nil {
				return err
			}
			if err := send(outgoingFrame{command: cmdSafetyAuth, sequence: 0, body: ownAuthPayload, mode: wireEncryptedWrapper, wrapperKey: "cmd"}); err != nil {
				return err
			}
			authChallengeSent = true
		case frame.command == cmdSafetyAuth:
			obj := parseJSONPayload(frame.body)
			peerAuth, _ := obj["authMsg"].(string)
			if peerAuth == "" {
				return errors.New("SafetyAuth missing authMsg")
			}
			ack := hmacSHA256Hex([]byte(authKey), []byte(peerAuth))
			if !authChallengeSent {
				if err := send(outgoingFrame{command: cmdSafetyAuth, sequence: 0, body: ownAuthPayload, mode: wireEncryptedWrapper, wrapperKey: "cmd"}); err != nil {
					return err
				}
				authChallengeSent = true
			}
			pendingPeerAuthSeq = frame.sequence
			pendingPeerAuthResp = []byte(fmt.Sprintf("{\n\t\"authMsgAck\": \"%s\",\n\t\"result\": \"0\" \n} \n", ack))
		case frame.command == cmdSafetyAuthAck:
			obj := parseJSONPayload(frame.body)
			gotAck, _ := obj["authMsgAck"].(string)
			if gotAck != "" {
				wantAck := hmacSHA256Hex([]byte(authKey), []byte(ownAuthMsg))
				if !hmac.Equal([]byte(gotAck), []byte(wantAck)) {
					return errors.New("SafetyAuth_Ack HMAC mismatch")
				}
				if pendingPeerAuthResp == nil {
					return errors.New("SafetyAuth_Ack arrived before SafetyAuth")
				}
				if err := send(outgoingFrame{command: cmdSafetyAuthAck, sequence: pendingPeerAuthSeq, body: pendingPeerAuthResp, mode: wireEncryptedWrapper, wrapperKey: "ack"}); err != nil {
					return err
				}
				pendingPeerAuthResp = nil
			}
		case frame.command == cmdGetDeviceInfo:
			if err := send(outgoingFrame{command: cmdGetDeviceInfoAck, sequence: frame.sequence, body: buildDeviceInfoPayload(shortID, model, devType), mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdSetDeviceInfo:
			if err := send(outgoingFrame{command: cmdSetDeviceInfoAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if obj := parseJSONPayload(frame.body); obj != nil {
				if name, _ := obj["sourceName"].(string); strings.TrimSpace(name) != "" {
					h.mu.Lock()
					h.sourceName = strings.TrimSpace(name)
					h.mu.Unlock()
					if h.onSource != nil {
						h.onSource(strings.TrimSpace(name))
					}
				}
			}
		case frame.command == cmdGetMirrorMode:
			if err := send(outgoingFrame{command: cmdGetMirrorModeAck, sequence: frame.sequence, body: mobileAudioStreamingModeAck, mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdSetMirrorKey:
			obj := parseJSONPayload(frame.body)
			ak, _ := obj["authKey"].(string)
			sk, _ := obj["streamKey"].(string)
			siv, _ := obj["streamIV"].(string)
			keys, err := parseStreamKeys(ak, sk, siv)
			if err != nil {
				return err
			}
			mirrorKeys = keys
			h.mu.Lock()
			h.streamKeys[remoteAddr.IP.String()] = *keys
			h.mu.Unlock()
			if err := send(outgoingFrame{command: cmdSetMirrorKeyAck, sequence: frame.sequence, body: []byte{0}, mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdGetVolume:
			vol := h.volume.Load()
			if err := send(outgoingFrame{command: cmdGetVolumeAck, sequence: frame.sequence, body: encodeGetVolumeAck(vol), mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdSetVolume:
			vol := decodeVolumePercent(frame.body)
			h.volume.Store(vol)
			if err := send(outgoingFrame{command: cmdSetVolumeAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if err := send(outgoingFrame{command: cmdNotify, sequence: nextNotifySeq(notifySeq), body: encodeVolumeNotification(vol), mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if h.onVolume != nil {
				h.onVolume(int(vol))
			}
		case frame.command == cmdHeartBeat:
			if err := send(outgoingFrame{command: cmdHeartBeatAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdGetState:
			b := make([]byte, 5)
			binary.BigEndian.PutUint32(b[1:5], h.playbackStateFor(sessionID, remoteAddr.IP.String()))
			if err := send(outgoingFrame{command: cmdGetStateAck, sequence: frame.sequence, body: b, mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdSetPlaySource:
			if err := send(outgoingFrame{command: cmdSetPlaySourceAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			h.mu.Lock()
			if r := h.routes[sessionID]; r != nil {
				r.srcReady = true
				r.updated = time.Now()
			}
			h.mu.Unlock()
		case frame.command == cmdGetMediaInfo:
			if err := send(outgoingFrame{command: cmdNotify, sequence: nextNotifySeq(notifySeq), body: emptyMediaInfoNotify, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			h.mu.Lock()
			if r := h.routes[sessionID]; r != nil {
				r.revReady = true
				r.updated = time.Now()
			}
			h.mu.Unlock()
			initialMediaNotifySent = true
		case frame.command == cmdSetMediaInfo:
			if err := send(outgoingFrame{command: cmdSetMediaInfoAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if title, artist, ok := extractMediaMetadata(frame.body); ok && h.onMetadata != nil {
				h.onMetadata(title, artist)
			}
		case frame.command == cmdSetPosition:
			if err := send(outgoingFrame{command: cmdSetPositionAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
		case frame.command == cmdSetMediaState:
			if err := send(outgoingFrame{command: cmdSetMediaStateAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if playing, ok := decodePlaybackState(frame.body); ok && playing {
				if h.setPausedFor(sessionID, remoteAddr.IP.String(), false) && h.onState != nil {
					h.onState(true)
				}
			}
		case frame.command == cmdPause:
			if err := send(outgoingFrame{command: cmdPauseAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if h.setPausedFor(sessionID, remoteAddr.IP.String(), true) && h.onState != nil {
				h.onState(false)
			}
		case frame.command == cmdResume:
			if err := send(outgoingFrame{command: cmdResumeAck, sequence: frame.sequence, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if h.setPausedFor(sessionID, remoteAddr.IP.String(), false) && h.onState != nil {
				h.onState(true)
			}
		case frame.command == cmdOpen && frame.encrypted:
			host, port, err := parseWFDURL(string(frame.body))
			if err != nil {
				log.Printf("MiPlay: 无效 OPEN 地址: %v", err)
				return err
			}
			var keys *StreamKeys
			if mirrorKeys != nil {
				cp := *mirrorKeys
				keys = &cp
			} else {
				h.mu.Lock()
				if shared, ok := h.streamKeys[remoteAddr.IP.String()]; ok {
					cp := shared
					keys = &cp
				}
				h.mu.Unlock()
			}
			if err := send(outgoingFrame{command: cmdOpenAck, sequence: frame.sequence, body: []byte{0, 0, 0, 0, 0}, mode: wireEncryptedRaw}); err != nil {
				return err
			}
			if !initialMediaNotifySent {
				_ = send(outgoingFrame{command: cmdNotify, sequence: nextNotifySeq(notifySeq), body: emptyMediaInfoNotify, mode: wireEncryptedRaw})
				initialMediaNotifySent = true
			}
			gen, paused := h.activate(sessionID, remoteAddr.IP.String(), tx, notifySeq)
			if h.onMediaOpen != nil {
				go h.onMediaOpen(ctx, host, port, keys, paused, gen)
			}
		}
	}
}
