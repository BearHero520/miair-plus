package miplay

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"net"
	"strings"
	"testing"
	"time"
)

func TestIdentityDerivationAndPersistence(t *testing.T) {
	d := DeriveIDM("c86c85e8-cd15-4ebd-b898-c15e75deb923")
	if d.ShortID != "sly" || d.InstanceSuffix != "sly3iRBCZ7" || d.IDHashB64 != "c2x5" {
		t.Fatalf("unexpected derived IDM: %+v", d)
	}
	dir := t.TempDir()
	id1, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 || len(id1.LyraInstanceID) != 8 {
		t.Fatalf("identity did not persist cleanly: %+v vs %+v", id1, id2)
	}
}

func TestDiscoveryPacketsAndDebugIP(t *testing.T) {
	if got := encodeXiaomiDebugIP("192.168.31.128", "."); got != "192.$)+.&$.128" {
		t.Fatalf("unexpected debug IPv4: %q", got)
	}
	if got := encodeXiaomiDebugIP("fe80::4c8b:a77c:e55a:46d", ":"); got != "fe80::'=+<:;**=:?((;:46d" {
		t.Fatalf("unexpected debug IPv6: %q", got)
	}

	mac := [6]byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	ip4 := net.IPv4(192, 168, 1, 10)
	lyraPkt := buildLyraResponse("客厅声卡", "2433CD31", DeviceSpeaker, ip4, nil, "eth0", 10)
	miPkt := buildMiConnectResponse("客厅声卡", miConnectInstanceName("客厅声卡", "c86c85e8-cd15-4ebd-b898-c15e75deb923"), "c86c85e8-cd15-4ebd-b898-c15e75deb923", &mac, DeviceSpeaker, ip4, nil, 10)

	if !bytes.Contains(lyraPkt, []byte("MediumType=8192")) {
		t.Fatalf("Lyra packet missing MediumType TXT")
	}
	if !bytes.Contains(miPkt, []byte("dev=4")) || !bytes.Contains(miPkt, []byte("idHash=c2x5")) || !bytes.Contains(miPkt, []byte("mac=")) {
		t.Fatalf("MiConnect packet missing expected TXT fields")
	}

	bye := rewriteDNSTTLs(miPkt, 0)
	if bytes.Equal(bye, miPkt) {
		t.Fatal("goodbye rewrite did not zero TTLs")
	}
	q := buildLyraBrowseQuery()
	qs := parseDNSQuestions(q)
	if len(qs) != 1 || !questionMatches(qs[0].name, qs[0].qtype, lyraServiceName, "2433CD31") {
		t.Fatalf("browse query did not parse/match: %+v", qs)
	}
}

func TestLyraECDHAndPeerPortHandshake(t *testing.T) {
	sess := &lyraPeerSession{}
	curve := ecdh.P256()
	clientPriv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientNonce := make([]byte, 32)
	for i := range clientNonce {
		clientNonce[i] = byte(i + 1)
	}

	// Build client auth logical frame (innerType=6).
	genericKey := pbConcat(pbVarint(1, 1), pbBytes(2, clientPriv.PublicKey().Bytes()))
	supported := pbConcat(pbVarint(1, 1), pbBytes(2, clientNonce), pbBytes(5, genericKey))
	keyAgree := pbBytes(2, pbBytes(1, supported))
	handshake := pbBytes(6, keyAgree)
	auth := pbConcat(pbVarint(1, 7), pbBytes(2, handshake))
	inner := pbConcat(pbVarint(1, 6), pbBytes(2, auth))
	outer := pbConcat(pbVarint(1, 1), pbVarint(2, 1), pbVarint(3, 0x1234), pbVarint(4, 0), pbBytes(5, inner))
	authFrame := wrapLyraTransport(0x11, pbBytes(2, pbBytes(1, outer)))

	resp, err := handleLyraFrame(authFrame, sess, "2433CD31", "NAS DAC", DeviceSpeaker, 8899)
	if err != nil || len(resp) == 0 || len(sess.sessionKey) != 32 {
		t.Fatalf("Lyra ECDH failed: err=%v respLen=%d keyLen=%d", err, len(resp), len(sess.sessionKey))
	}

	// Build encrypted RequestOfPeerPort logical connect (innerType=1, encrypted=true).
	reqPort := pbConcat(pbVarint(1, 42))
	userInfo := pbConcat(pbVarint(1, 1), pbBytes(2, []byte("com.milink.service")), pbBytes(10, reqPort))
	connectReq := pbConcat(pbVarint(1, 1), pbBytes(2, []byte("com.milink.service:smartplay")), pbBytes(3, userInfo))
	encInner, err := lyraEncryptGCM(pbConcat(pbVarint(1, 1), pbBytes(2, connectReq)), sess.sessionKey)
	if err != nil {
		t.Fatal(err)
	}
	connOuter := pbConcat(pbVarint(1, 1), pbVarint(2, 1), pbVarint(3, 0x1234), pbVarint(4, 1), pbBytes(5, encInner))
	connFrame := wrapLyraTransport(0x11, pbBytes(2, pbBytes(1, connOuter)))

	connResp, err := handleLyraFrame(connFrame, sess, "2433CD31", "NAS DAC", DeviceSpeaker, 8899)
	if err != nil {
		t.Fatal(err)
	}
	kind, body, err := unwrapLyraTransport(connResp)
	if err != nil || kind != 0x11 {
		t.Fatalf("unexpected connect response header: kind=%x err=%v", kind, err)
	}
	parsed, err := parseLyraLogicalFrame(body, sess.sessionKey)
	if err != nil || parsed.innerType != 2 {
		t.Fatalf("unexpected decrypted connect response: %+v err=%v", parsed, err)
	}
	respUserInfo, ok, _ := pbBytesField(parsed.message, 2)
	if !ok {
		t.Fatal("missing response userInfo")
	}
	respPeerPort, ok, _ := pbBytesField(respUserInfo, 11)
	if !ok {
		t.Fatal("missing ResponseOfPeerPort (field 11)")
	}
	portVal, _, _ := pbVarintField(respPeerPort, 3)
	if portVal != 8899 {
		t.Fatalf("expected advertised control port 8899, got %d", portVal)
	}
}

func TestControlAuthKeyCipherAndMutualHandshake(t *testing.T) {
	local := &net.TCPAddr{IP: net.IPv4(192, 168, 31, 128), Port: 8899}
	remote := &net.TCPAddr{IP: net.IPv4(192, 168, 31, 207), Port: 49668}
	if got := generateAuthKey(local, remote); got != "b0175093fe7e51f8ac3cdeb42cd9f513" {
		t.Fatalf("auth key mismatch: %s", got)
	}

	// Verify exact AES-CBC + byte-swapped CRC32 wire compatibility.
	var key [16]byte
	copy(key[:], "b0175093fe7e51f8")
	c := newControlCipher(key)
	wrapped, err := wrapPayload("cmd", []byte("{\n\t\"authMsg\": \"a36d6fd57705e13323c23db0e8a5347c\" \n} \n"))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := c.encrypt(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix, _ := hex.DecodeString("000701e00298a7b4d3")
	if !bytes.Equal(enc[:9], wantPrefix) {
		t.Fatalf("envelope prefix mismatch: got %x want %x", enc[:9], wantPrefix)
	}

	// Full mutual TCP SafetyAuth + GetDeviceInfo + SetVolume + GetVolume handshake.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	hub := newControlHub(55)
	gotVol := make(chan int, 1)
	gotMeta := make(chan string, 1)
	hub.onVolume = func(v int) { gotVol <- v }
	hub.onMetadata = func(title, artist string) { gotMeta <- title + "|" + artist }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srvDone := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			srvDone <- err
			return
		}
		srvDone <- hub.serveSession(ctx, conn, "sly", "Smart Speaker", DeviceSpeaker)
	}()

	cli, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	_ = cli.SetDeadline(time.Now().Add(3 * time.Second))

	authKey := generateAuthKey(ln.Addr().(*net.TCPAddr), cli.LocalAddr().(*net.TCPAddr))
	var sessKey [16]byte
	copy(sessKey[:], authKey[:16])
	s2c := newControlCipher(sessKey)
	c2s := newControlCipher(sessKey)

	// 1. Server sends DEVICE_ID first.
	f, err := readControlFrame(cli, s2c)
	if err != nil || f.command != cmdDeviceID {
		t.Fatalf("expected DEVICE_ID, got %+v err=%v", f, err)
	}

	// 2. Client sends SAFETY_INFO.
	si, _ := wrapPayload("cmd", []byte(`{"aesIvTypes":"3","aesKeyTypes":"3","authAlgorithmTypes":"7","authKeyTypes":"1","integrityTypes":"1"}`))
	if err := writeControlFrame(cli, 0x14, cmdSafetyInfo, 1, si); err != nil {
		t.Fatal(err)
	}
	ackFrame, err := readControlFrame(cli, s2c)
	if err != nil || ackFrame.command != cmdSafetyInfoAck {
		t.Fatalf("expected SAFETY_INFO_ACK, got %+v err=%v", ackFrame, err)
	}
	chalFrame, err := readControlFrame(cli, s2c)
	if err != nil || chalFrame.command != cmdSafetyAuth {
		t.Fatalf("expected server SAFETY_AUTH challenge, got %+v err=%v", chalFrame, err)
	}
	srvAuthMsg, _ := parseJSONPayload(chalFrame.body)["authMsg"].(string)
	if srvAuthMsg == "" {
		t.Fatal("missing server authMsg")
	}

	// 3. Client sends its own SAFETY_AUTH + SAFETY_AUTH_ACK for server's challenge.
	cliMsg := "0123456789abcdeffedcba9876543210"
	cliChalWrapped, _ := wrapPayload("cmd", []byte(`{"authMsg":"`+cliMsg+`"}`))
	cliChalEnc, _ := c2s.encrypt(cliChalWrapped)
	_ = writeControlFrame(cli, 0x14, cmdSafetyAuth, 2, cliChalEnc)

	srvAckHex := hmacSHA256Hex([]byte(authKey), []byte(srvAuthMsg))
	cliAckWrapped, _ := wrapPayload("ack", []byte(`{"authMsgAck":"`+srvAckHex+`","result":"0"}`))
	cliAckEnc, _ := c2s.encrypt(cliAckWrapped)
	_ = writeControlFrame(cli, 0x14, cmdSafetyAuthAck, 0, cliAckEnc)

	finalAck, err := readControlFrame(cli, s2c)
	if err != nil || finalAck.command != cmdSafetyAuthAck || finalAck.sequence != 2 {
		t.Fatalf("expected final SAFETY_AUTH_ACK seq 2, got %+v err=%v", finalAck, err)
	}
	if got, _ := parseJSONPayload(finalAck.body)["authMsgAck"].(string); got != hmacSHA256Hex([]byte(authKey), []byte(cliMsg)) {
		t.Fatalf("server authMsgAck mismatch: %q", got)
	}

	// 4. GET_DEVICE_INFO reports deviceType=4 (Speaker) and deviceId=sly.
	encEmpty, _ := c2s.encrypt(nil)
	_ = writeControlFrame(cli, 0x00, cmdGetDeviceInfo, 3, encEmpty)
	devInfo, err := readControlFrame(cli, s2c)
	if err != nil || devInfo.command != cmdGetDeviceInfoAck {
		t.Fatalf("expected GET_DEVICE_INFO_ACK, got %+v err=%v", devInfo, err)
	}
	if !bytes.Contains(devInfo.body, []byte("deviceId\x0c\x00\x03sly")) || !bytes.Contains(devInfo.body, []byte("deviceType\x0c\x00\x014")) {
		t.Fatalf("device info missing expected fields: %x", devInfo.body)
	}

	// 5. SET_VOLUME -> ACK + NOTIFY + callback, followed by SET_MEDIA_INFO.
	var volBytes [4]byte
	binary.BigEndian.PutUint32(volBytes[:], 42)
	encVol, _ := c2s.encrypt(volBytes[:])
	_ = writeControlFrame(cli, 0x00, cmdSetVolume, 4, encVol)
	svAck, _ := readControlFrame(cli, s2c)
	svNotif, _ := readControlFrame(cli, s2c)
	if svAck.command != cmdSetVolumeAck || svNotif.command != cmdNotify || !bytes.Equal(svNotif.body, encodeVolumeNotification(42)) {
		t.Fatalf("unexpected volume ack/notify: %+v / %+v", svAck, svNotif)
	}
	if v := <-gotVol; v != 42 {
		t.Fatalf("expected volume callback 42, got %d", v)
	}

	metaEnc, _ := c2s.encrypt([]byte(`{"mTitle":"晴天","mArtist":"周杰伦"}`))
	_ = writeControlFrame(cli, 0x00, cmdSetMediaInfo, 5, metaEnc)
	_, _ = readControlFrame(cli, s2c)
	if m := <-gotMeta; m != "晴天|周杰伦" {
		t.Fatalf("unexpected metadata: %q", m)
	}

	_ = cli.Close()
	cancel()
	<-srvDone
}

func TestTSDemuxerDecryptsPESPrefixAndADTSFrames(t *testing.T) {
	var key, initIV, privIV [16]byte
	copy(key[:], "0123456789abcdef")
	copy(initIV[:], "fedcba9876543210")
	copy(privIV[:], "private-pes-iv!!")

	// Construct a valid 320-byte ADTS payload (first frame len 320).
	elem := make([]byte, 320)
	// ADTS sync + 48kHz stereo + frame_length=320 (0x140).
	elem[0] = 0xff
	elem[1] = 0xf9
	elem[2] = 0x4c
	elem[3] = 0x80
	elem[4] = 0x28
	elem[5] = 0x00
	elem[6] = 0xfc
	for i := 7; i < len(elem); i++ {
		elem[i] = byte(i)
	}
	clearTail := append([]byte(nil), elem[256:]...)

	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	cipher.NewCBCEncrypter(block, privIV[:]).CryptBlocks(elem[:256], elem[:256])

	declared := 3 + 17 + len(elem)
	pes := []byte{0, 0, 1, 0xc0, byte(declared >> 8), byte(declared), 0x80, 0x01, 17, 0x80}
	pes = append(pes, privIV[:]...)
	pes = append(pes, elem...)

	demux := newTSDemuxer(&StreamKeys{StreamKey: key, StreamIV: initIV})
	demux.pes = pes
	out, err := demux.finishPES()
	if err != nil || !isADTS(out) {
		t.Fatalf("PES decryption failed: err=%v len=%d", err, len(out))
	}
	if !bytes.Equal(out[256:], clearTail) {
		t.Fatal("unencrypted PES tail altered")
	}

	framer := &adtsFramer{}
	frames := framer.push(append([]byte{0x00, 0x11}, out...))
	if len(frames) != 1 || len(frames[0]) != 320 {
		t.Fatalf("expected 1 ADTS frame of 320 bytes, got %d", len(frames))
	}

	// Verify RTSP pipelined parsing & WFD URL parsing.
	raw := []byte("RTSP/1.0 200 OK\r\nCSeq: 1\r\nContent-Length: 2\r\n\r\nokRTSP/1.0 200 OK\r\nCSeq: 2\r\n\r\n")
	m1, err := tryParseRTSPMessage(&raw)
	if err != nil || m1 == nil || string(m1.body) != "ok" {
		t.Fatalf("unexpected first RTSP msg: %+v %v", m1, err)
	}
	m2, err := tryParseRTSPMessage(&raw)
	if err != nil || m2 == nil || m2.header("cseq") != "2" {
		t.Fatalf("unexpected second RTSP msg: %+v %v", m2, err)
	}
	host, port, err := parseWFDURL("wfd://192.168.31.207:39119?mirrorMode=1")
	if err != nil || host != "192.168.31.207" || port != 39119 || !strings.Contains(host, "192.168") {
		t.Fatalf("parseWFDURL failed: %s %d %v", host, port, err)
	}
}
