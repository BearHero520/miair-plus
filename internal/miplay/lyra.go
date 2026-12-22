package miplay

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/hkdf"
)

const (
	lyraCommandPort          = 55982
	kcpPushCmd               = 0x51
	kcpAckCmd                = 0x52
	logicalTrustLocalNetwork = 0x40
)

// Protocol wire salt for Lyra HKDF-SHA256 session key derivation.
var lyraSessionKeySalt = []byte{
	0x5e, 0xd5, 0xa3, 0xf8, 0x36, 0xf6, 0xb5, 0x4f,
	0x7b, 0x1e, 0xfa, 0xd0, 0x27, 0x14, 0xd5, 0x17,
	0x7b, 0x8a, 0x1f, 0x0f, 0x19, 0xe3, 0x69, 0xcc,
	0x0b, 0xe8, 0xd9, 0x8b, 0xa6, 0x29, 0x73, 0x17,
}

type lyraServer struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type lyraPeerSession struct {
	serverSN    uint32
	responses   map[uint32][]byte
	pending     map[uint32]*lyraPending
	accountHash []byte
	sessionKey  []byte // 32-byte AES-256-GCM key
	lastSeen    time.Time
}

type lyraPending struct {
	packet []byte
	due    time.Time
	count  int
}

type lyraLogicalFrame struct {
	outerScalars []pbScalar
	logicalID    uint64
	encrypted    bool
	innerType    uint64
	message      []byte
}

type pbScalar struct {
	field uint32
	val   uint64
}

type pbField struct {
	field   uint32
	wire    byte
	varint  uint64
	payload []byte
}

func startLyraServer(parent context.Context, localIP net.IP, lyraDeviceID, receiverName string, devType DeviceType, controlPort uint16) (*lyraServer, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: localIP.To4(), Port: lyraCommandPort})
	if err != nil {
		return nil, fmt.Errorf("无法监听小米妙播 Lyra UDP %d: %w", lyraCommandPort, err)
	}
	ctx, cancel := context.WithCancel(parent)
	s := &lyraServer{cancel: cancel}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer conn.Close()
		sessions := map[string]*lyraPeerSession{}
		buf := make([]byte, 65535)
		for {
			if ctx.Err() != nil {
				return
			}
			retransmitLyraPending(conn, sessions)
			_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, peer, err := conn.ReadFromUDP(buf)
			if err != nil {
				continue
			}
			pkt := buf[:n]
			peerKey := peer.String()
			sess := sessions[peerKey]
			if sess == nil {
				if len(sessions) > 64 {
					pruneOldLyraSessions(sessions)
				}
				sess = &lyraPeerSession{
					responses: map[uint32][]byte{},
					pending:   map[uint32]*lyraPending{},
				}
				sessions[peerKey] = sess
			}
			sess.lastSeen = time.Now()

			for off := 0; off+24 <= len(pkt); {
				conv := binary.LittleEndian.Uint32(pkt[off : off+4])
				cmd := pkt[off+4]
				wnd := binary.LittleEndian.Uint16(pkt[off+6 : off+8])
				ts := binary.LittleEndian.Uint32(pkt[off+8 : off+12])
				sn := binary.LittleEndian.Uint32(pkt[off+12 : off+16])
				una := binary.LittleEndian.Uint32(pkt[off+16 : off+20])
				plen := int(binary.LittleEndian.Uint32(pkt[off+20 : off+24]))
				off += 24
				if plen < 0 || off+plen > len(pkt) {
					break
				}
				payload := pkt[off : off+plen]
				off += plen

				if cmd == kcpAckCmd {
					delete(sess.pending, sn)
					for k := range sess.pending {
						if k < una {
							delete(sess.pending, k)
						}
					}
					continue
				}
				if cmd != kcpPushCmd {
					continue
				}
				if wnd < 128 {
					wnd = 128
				}
				ack := buildKCPHeader(conv, kcpAckCmd, wnd, ts, sn, sn+1, 0)
				_, _ = conn.WriteToUDP(ack, peer)

				if cached, ok := sess.responses[sn]; ok {
					_, _ = conn.WriteToUDP(cached, peer)
					continue
				}

				resp, err := handleLyraFrame(payload, sess, lyraDeviceID, receiverName, devType, controlPort)
				if err != nil || len(resp) == 0 {
					continue
				}
				serverSN := sess.serverSN
				sess.serverSN++
				full := append(buildKCPHeader(conv, kcpPushCmd, wnd, uint32(time.Now().UnixMilli()), serverSN, sn+1, uint32(len(resp))), resp...)
				_, _ = conn.WriteToUDP(full, peer)
				sess.responses[sn] = full
				sess.pending[serverSN] = &lyraPending{
					packet: full,
					due:    time.Now().Add(250 * time.Millisecond),
					count:  1,
				}
			}
		}
	}()
	return s, nil
}

func (s *lyraServer) Close() {
	if s == nil {
		return
	}
	s.cancel()
	s.wg.Wait()
}

func pruneOldLyraSessions(sessions map[string]*lyraPeerSession) {
	cutoff := time.Now().Add(-5 * time.Minute)
	for k, s := range sessions {
		if s.lastSeen.Before(cutoff) {
			delete(sessions, k)
		}
	}
}

func retransmitLyraPending(conn *net.UDPConn, sessions map[string]*lyraPeerSession) {
	now := time.Now()
	for peerKey, sess := range sessions {
		if len(sess.pending) == 0 {
			continue
		}
		peer, err := net.ResolveUDPAddr("udp4", peerKey)
		if err != nil {
			continue
		}
		for sn, p := range sess.pending {
			if now.Before(p.due) {
				continue
			}
			if p.count >= 8 {
				delete(sess.pending, sn)
				continue
			}
			_, _ = conn.WriteToUDP(p.packet, peer)
			p.count++
			p.due = now.Add(250 * time.Millisecond)
		}
	}
}

func handleLyraFrame(frame []byte, sess *lyraPeerSession, deviceID, receiverName string, devType DeviceType, controlPort uint16) ([]byte, error) {
	kind, body, err := unwrapLyraTransport(frame)
	if err != nil {
		return nil, err
	}
	switch kind {
	case 0x09:
		ftype, msg, err := parseLyraPhysicalFrame(body)
		if err != nil {
			return nil, err
		}
		switch ftype {
		case 1:
			if h, err := extractLyraAccountHash(body); err == nil {
				sess.accountHash = h
			}
			return buildLyraDeviceSyncResponse(deviceID, receiverName, "Linux", devType, sess.accountHash), nil
		case 4:
			return buildLyraKeepAliveResponse(msg), nil
		default:
			return nil, nil
		}
	case 0x11:
		lf, err := parseLyraLogicalFrame(body, sess.sessionKey)
		if err != nil {
			return nil, err
		}
		switch {
		case lf.innerType == 5:
			return buildLyraLogicalSyncResponse(lf)
		case lf.innerType == 6:
			return buildLyraAuthServerNotify(lf, sess)
		case lf.innerType == 1 && lf.encrypted:
			return buildLyraConnectResponse(lf, sess, controlPort)
		default:
			return nil, nil
		}
	default:
		return nil, nil
	}
}

func unwrapLyraTransport(frame []byte) (byte, []byte, error) {
	if len(frame) < 4 || frame[1] != 0x04 {
		return 0, nil, errors.New("invalid lyra transport header")
	}
	declared := int(binary.BigEndian.Uint16(frame[2:4]))
	if declared != len(frame) {
		return 0, nil, fmt.Errorf("lyra length mismatch: declared %d, actual %d", declared, len(frame))
	}
	return frame[0], frame[4:], nil
}

func wrapLyraTransport(kind byte, body []byte) []byte {
	out := make([]byte, 4+len(body))
	out[0] = kind
	out[1] = 0x04
	binary.BigEndian.PutUint16(out[2:4], uint16(len(out)))
	copy(out[4:], body)
	return out
}

func buildKCPHeader(conv uint32, cmd byte, wnd uint16, ts, sn, una, plen uint32) []byte {
	h := make([]byte, 24)
	binary.LittleEndian.PutUint32(h[0:4], conv)
	h[4] = cmd
	binary.LittleEndian.PutUint16(h[6:8], wnd)
	binary.LittleEndian.PutUint32(h[8:12], ts)
	binary.LittleEndian.PutUint32(h[12:16], sn)
	binary.LittleEndian.PutUint32(h[16:20], una)
	binary.LittleEndian.PutUint32(h[20:24], plen)
	return h
}

func parseLyraPhysicalFrame(body []byte) (uint64, []byte, error) {
	inner, ok, err := pbNestedBytes(body, 2, 2)
	if err != nil || !ok {
		return 0, nil, errors.New("missing lyra physical frame")
	}
	fields, err := pbParse(inner)
	if err != nil {
		return 0, nil, err
	}
	var ftype uint64
	var msg []byte
	for _, f := range fields {
		if f.field == 2 && f.wire == 0 {
			ftype = f.varint
		} else if f.field >= 3 && f.wire == 2 {
			msg = f.payload
		}
	}
	return ftype, msg, nil
}

func extractLyraAccountHash(body []byte) ([]byte, error) {
	dev, ok, err := pbNestedBytes(body, 2, 2, 3, 2)
	if err != nil || !ok {
		return nil, errors.New("missing account hash")
	}
	h, _, err := pbBytesField(dev, 4)
	return append([]byte(nil), h...), err
}

func buildLyraDeviceSyncResponse(deviceID, name, platform string, devType DeviceType, accountHash []byte) []byte {
	now := uint64(time.Now().UnixMilli())
	detail := pbConcat(pbBytes(1, []byte(platform)), pbBytes(2, []byte("MiAirPlus")))
	device := pbConcat(
		pbVarint(1, now),
		pbBytes(2, []byte(deviceID)),
		pbBytes(4, accountHash),
		pbVarint(5, uint64(devType.LyraSyncType())),
		pbBytes(6, []byte(name)),
		pbBytes(8, []byte(platform)),
		pbVarint(9, 0x40080),
		pbBytes(10, detail),
		pbBytes(11, []byte("5.1.251.10.fullCnRelease.0616209")),
		pbBytes(12, pbVarint(1, 1)),
	)
	resp := pbConcat(
		pbVarint(1, now),
		pbBytes(2, device),
		pbVarint(3, 0x100),
		pbVarint(5, 0),
	)
	physical := pbConcat(pbVarint(1, 1), pbVarint(2, 2), pbBytes(4, resp))
	return wrapLyraTransport(0x09, pbBytes(2, pbBytes(2, physical)))
}

func buildLyraKeepAliveResponse(req []byte) []byte {
	physical := pbConcat(pbVarint(2, 5), pbBytes(7, req))
	return wrapLyraTransport(0x09, pbBytes(2, pbBytes(2, physical)))
}

func parseLyraLogicalFrame(body []byte, key []byte) (*lyraLogicalFrame, error) {
	outer, ok, err := pbNestedBytes(body, 2, 1)
	if err != nil || !ok {
		return nil, errors.New("missing lyra logical frame")
	}
	fields, err := pbParse(outer)
	if err != nil {
		return nil, err
	}
	lf := &lyraLogicalFrame{}
	var wirePayload []byte
	for _, f := range fields {
		if f.wire == 0 && f.field <= 4 {
			if f.field == 3 {
				lf.logicalID = f.varint
			} else if f.field == 4 {
				lf.encrypted = f.varint != 0
			}
			lf.outerScalars = append(lf.outerScalars, pbScalar{field: f.field, val: f.varint})
		} else if f.wire == 2 && f.field == 5 {
			wirePayload = f.payload
		}
	}
	if wirePayload == nil {
		return nil, errors.New("missing logical inner payload")
	}
	inner := wirePayload
	if lf.encrypted {
		if len(key) != 32 {
			return nil, errors.New("encrypted logical frame before ECDH")
		}
		inner, err = lyraDecryptGCM(wirePayload, key)
		if err != nil {
			return nil, err
		}
	}
	innerFields, err := pbParse(inner)
	if err != nil {
		return nil, err
	}
	for _, f := range innerFields {
		if f.field == 1 && f.wire == 0 {
			lf.innerType = f.varint
		} else if f.field >= 2 && f.wire == 2 {
			lf.message = append([]byte(nil), f.payload...)
		}
	}
	return lf, nil
}

func wrapLyraLogical(lf *lyraLogicalFrame, payload []byte) []byte {
	var outer bytes.Buffer
	for _, sc := range lf.outerScalars {
		outer.Write(pbVarint(sc.field, sc.val))
	}
	outer.Write(pbBytes(5, payload))
	return wrapLyraTransport(0x11, pbBytes(2, pbBytes(1, outer.Bytes())))
}

func buildLyraLogicalSyncResponse(lf *lyraLogicalFrame) ([]byte, error) {
	if len(lf.message) == 0 {
		return nil, errors.New("missing logical sync message")
	}
	timeout, ok, err := pbVarintField(lf.message, 1)
	if err != nil {
		return nil, err
	}
	if !ok {
		timeout = 10000
	}
	svc, ok, err := pbBytesField(lf.message, 4)
	if err != nil {
		return nil, err
	}
	if !ok || len(svc) == 0 {
		svc = []byte("com.milink.service:smartplay")
	}
	respSync := pbConcat(
		pbVarint(1, timeout),
		pbVarint(2, logicalTrustLocalNetwork),
		pbBytes(4, svc),
	)
	inner := pbConcat(pbVarint(1, 5), pbBytes(6, respSync))
	return wrapLyraLogical(lf, inner), nil
}

func buildLyraAuthServerNotify(lf *lyraLogicalFrame, sess *lyraPeerSession) ([]byte, error) {
	auth := lf.message
	if len(auth) == 0 {
		return nil, errors.New("missing lyra auth frame")
	}
	keyIndex, _, _ := pbVarintField(auth, 1)
	handshake, ok, err := pbBytesField(auth, 2)
	if err != nil || !ok {
		return nil, errors.New("missing lyra handshake")
	}
	keyAgree, ok, err := pbBytesField(handshake, 8)
	if err != nil {
		return nil, err
	}
	if !ok {
		keyAgree, ok, err = pbBytesField(handshake, 6)
		if err != nil || !ok {
			return nil, errors.New("missing lyra key-agree frame")
		}
	}
	supported, ok, err := pbNestedBytes(keyAgree, 2, 1)
	if err != nil || !ok {
		return nil, errors.New("missing cipher suites")
	}
	clientNonce, ok, err := pbBytesField(supported, 2)
	if err != nil || !ok || len(clientNonce) != 32 {
		return nil, errors.New("invalid client nonce")
	}
	genericKey, ok, err := pbBytesField(supported, 5)
	if err != nil || !ok {
		return nil, errors.New("missing generic key")
	}
	clientPubBytes, ok, err := pbBytesField(genericKey, 2)
	if err != nil || !ok || len(clientPubBytes) != 65 || clientPubBytes[0] != 0x04 {
		return nil, errors.New("invalid client P-256 public key")
	}

	curve := ecdh.P256()
	peerPub, err := curve.NewPublicKey(clientPubBytes)
	if err != nil {
		return nil, err
	}
	priv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := priv.ECDH(peerPub)
	if err != nil {
		return nil, err
	}
	serverNonce := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, serverNonce); err != nil {
		return nil, err
	}
	info := make([]byte, 0, 64)
	info = append(info, clientNonce...)
	info = append(info, serverNonce...)

	kdf := hkdf.New(sha256.New, shared, lyraSessionKeySalt, info)
	sessionKey := make([]byte, 32)
	if _, err := io.ReadFull(kdf, sessionKey); err != nil {
		return nil, err
	}
	sess.sessionKey = sessionKey

	genericPub := pbConcat(pbVarint(1, 1), pbBytes(2, priv.PublicKey().Bytes()))
	selected := pbConcat(
		pbVarint(1, 1),
		pbBytes(2, serverNonce),
		pbVarint(3, 32),
		pbVarint(4, 2),
		pbBytes(5, genericPub),
	)
	serverNotify := pbBytes(1, selected)
	keyAgreeResp := pbConcat(pbVarint(1, 2), pbBytes(3, serverNotify))
	handshakeResp := pbConcat(pbVarint(1, 5), pbVarint(2, 6), pbBytes(8, keyAgreeResp))
	authResp := pbConcat(pbVarint(1, keyIndex), pbBytes(2, handshakeResp))
	inner := pbConcat(pbVarint(1, 6), pbBytes(7, authResp))
	return wrapLyraLogical(lf, inner), nil
}

func buildLyraConnectResponse(lf *lyraLogicalFrame, sess *lyraPeerSession, controlPort uint16) ([]byte, error) {
	if len(sess.sessionKey) != 32 {
		return nil, errors.New("missing lyra session key")
	}
	var connectResp []byte
	if len(lf.message) > 0 {
		userInfo, ok, err := pbBytesField(lf.message, 3)
		if err != nil {
			return nil, err
		}
		if ok {
			reqPeerPort, hasPortReq, err := pbBytesField(userInfo, 10)
			if err != nil {
				return nil, err
			}
			if !hasPortReq {
				connectResp = pbConcat(pbVarint(1, 0), pbBytes(2, userInfo))
			} else {
				clientChID, ok, err := pbVarintField(reqPeerPort, 1)
				if err != nil || !ok {
					return nil, errors.New("missing client channel id")
				}
				respPeerPort := pbConcat(
					pbVarint(1, clientChID),
					pbVarint(2, 1), // stable non-zero server channel id
					pbVarint(3, uint64(controlPort)),
					pbVarint(5, 1),
					pbVarint(6, 0),
				)
				fields, err := pbParse(userInfo)
				if err != nil {
					return nil, err
				}
				var respUserInfo bytes.Buffer
				for _, f := range fields {
					if f.field == 10 || f.field == 11 {
						continue
					}
					switch f.wire {
					case 0:
						respUserInfo.Write(pbVarint(f.field, f.varint))
					case 2:
						respUserInfo.Write(pbBytes(f.field, f.payload))
					}
				}
				respUserInfo.Write(pbBytes(11, respPeerPort))
				connectResp = pbConcat(pbVarint(1, 0), pbBytes(2, respUserInfo.Bytes()))
			}
		}
	}
	plain := pbConcat(pbVarint(1, 2), pbBytes(3, connectResp))
	enc, err := lyraEncryptGCM(plain, sess.sessionKey)
	if err != nil {
		return nil, err
	}
	return wrapLyraLogical(lf, enc), nil
}

func lyraEncryptGCM(plain, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}

func lyraDecryptGCM(ciphertext, key []byte) ([]byte, error) {
	if len(ciphertext) < 28 {
		return nil, errors.New("lyra ciphertext too short")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, ciphertext[:12], ciphertext[12:], nil)
}

// Minimal protobuf wire-format helpers (zero external dependencies).
func pbParse(data []byte) ([]pbField, error) {
	var fields []pbField
	off := 0
	for off < len(data) {
		key, n := binary.Uvarint(data[off:])
		if n <= 0 {
			return nil, errors.New("invalid protobuf varint key")
		}
		off += n
		fieldNum := uint32(key >> 3)
		wire := byte(key & 7)
		switch wire {
		case 0:
			v, m := binary.Uvarint(data[off:])
			if m <= 0 {
				return nil, errors.New("invalid protobuf varint value")
			}
			off += m
			fields = append(fields, pbField{field: fieldNum, wire: 0, varint: v})
		case 1:
			if off+8 > len(data) {
				return nil, errors.New("truncated fixed64")
			}
			off += 8
			fields = append(fields, pbField{field: fieldNum, wire: 1})
		case 2:
			l, m := binary.Uvarint(data[off:])
			if m <= 0 || off+m+int(l) > len(data) {
				return nil, errors.New("truncated protobuf bytes")
			}
			off += m
			fields = append(fields, pbField{field: fieldNum, wire: 2, payload: data[off : off+int(l)]})
			off += int(l)
		case 5:
			if off+4 > len(data) {
				return nil, errors.New("truncated fixed32")
			}
			off += 4
			fields = append(fields, pbField{field: fieldNum, wire: 5})
		default:
			return nil, fmt.Errorf("unsupported protobuf wire type %d", wire)
		}
	}
	return fields, nil
}

func pbVarintField(data []byte, field uint32) (uint64, bool, error) {
	fields, err := pbParse(data)
	if err != nil {
		return 0, false, err
	}
	for _, f := range fields {
		if f.field == field && f.wire == 0 {
			return f.varint, true, nil
		}
	}
	return 0, false, nil
}

func pbBytesField(data []byte, field uint32) ([]byte, bool, error) {
	fields, err := pbParse(data)
	if err != nil {
		return nil, false, err
	}
	for _, f := range fields {
		if f.field == field && f.wire == 2 {
			return f.payload, true, nil
		}
	}
	return nil, false, nil
}

func pbNestedBytes(data []byte, path ...uint32) ([]byte, bool, error) {
	cur := data
	for _, step := range path {
		next, ok, err := pbBytesField(cur, step)
		if err != nil || !ok {
			return nil, false, err
		}
		cur = next
	}
	return cur, true, nil
}

func pbVarint(field uint32, val uint64) []byte {
	var buf [20]byte
	n := binary.PutUvarint(buf[:], uint64(field)<<3)
	n += binary.PutUvarint(buf[n:], val)
	return append([]byte(nil), buf[:n]...)
}

func pbBytes(field uint32, val []byte) []byte {
	var hdr [20]byte
	n := binary.PutUvarint(hdr[:], (uint64(field)<<3)|2)
	n += binary.PutUvarint(hdr[n:], uint64(len(val)))
	out := make([]byte, n+len(val))
	copy(out, hdr[:n])
	copy(out[n:], val)
	return out
}

func pbConcat(parts ...[]byte) []byte {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
