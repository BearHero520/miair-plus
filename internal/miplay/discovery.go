package miplay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

const (
	mdnsPort                 = 5353
	miConnectDiscoveryPort   = 56666
	lyraTTLSeconds           = 120
	onDemandTTLSeconds       = 10
	onDemandIdleTimeout      = 12 * time.Second
	lyraServiceName          = "_lyra-mdns._udp.local"
	miConnectServiceName     = "_mi-connect._udp.local"
)

var (
	mdnsGroupIPv4       = net.IPv4(224, 0, 0, 251)
	lyraServiceQName    = []byte("\x0a_lyra-mdns\x04_udp\x05local\x00")
	miConnectQName      = []byte("\x0b_mi-connect\x04_udp\x05local\x00")
)

// DiscoveryResponder answers HyperOS mDNS browse queries for both _lyra-mdns._udp
// and _mi-connect._udp and emits RFC 6762 goodbye packets on shutdown.
type DiscoveryResponder struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type discoveryConfig struct {
	ReceiverName string
	Identity     Identity
	DeviceType   DeviceType
	LocalIP      net.IP
	Iface        *net.Interface
	LinkLocalV6  net.IP
	GlobalV6     net.IP
	HardwareAddr [6]byte
	HasMAC       bool
}

func startDiscovery(parent context.Context, cfg discoveryConfig) (*DiscoveryResponder, error) {
	ip4 := cfg.LocalIP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("MiPlay 发现服务需要 IPv4 地址")
	}
	lc := net.ListenConfig{Control: setMDNSSocketOptions}
	pc, err := lc.ListenPacket(parent, "udp4", fmt.Sprintf("0.0.0.0:%d", mdnsPort))
	if err != nil {
		return nil, fmt.Errorf("无法监听 mDNS UDP 5353: %w", err)
	}
	pconn := ipv4.NewPacketConn(pc)
	_ = pconn.SetTTL(255)
	_ = pconn.SetMulticastTTL(255)
	_ = pconn.SetMulticastLoopback(false)
	if cfg.Iface != nil {
		_ = pconn.SetMulticastInterface(cfg.Iface)
		if err := pconn.JoinGroup(cfg.Iface, &net.UDPAddr{IP: mdnsGroupIPv4}); err != nil {
			_ = pc.Close()
			return nil, fmt.Errorf("加入 mDNS 组播组失败: %w", err)
		}
	} else {
		_ = pconn.JoinGroup(nil, &net.UDPAddr{IP: mdnsGroupIPv4})
	}

	ifaceName := "eth0"
	if cfg.Iface != nil && cfg.Iface.Name != "" {
		ifaceName = cfg.Iface.Name
	}
	lyraInst := lyraInstanceName(cfg.Identity.LyraInstanceID, ip4)
	miConnectInst := miConnectInstanceName(cfg.ReceiverName, cfg.Identity.IDMInstanceID)
	miConnectV6 := cfg.GlobalV6
	if miConnectV6 == nil {
		miConnectV6 = cfg.LinkLocalV6
	}
	var macPtr *[6]byte
	if cfg.HasMAC {
		mac := cfg.HardwareAddr
		macPtr = &mac
	}

	lyraResp := buildLyraResponse(cfg.ReceiverName, lyraInst, cfg.DeviceType, ip4, cfg.LinkLocalV6, ifaceName, onDemandTTLSeconds)
	miConnectResp := buildMiConnectResponse(cfg.ReceiverName, miConnectInst, cfg.Identity.IDMInstanceID, macPtr, cfg.DeviceType, ip4, miConnectV6, onDemandTTLSeconds)
	lyraGoodbye := rewriteDNSTTLs(lyraResp, 0)
	miConnectGoodbye := rewriteDNSTTLs(miConnectResp, 0)

	ctx, cancel := context.WithCancel(parent)
	d := &DiscoveryResponder{cancel: cancel}
	mcastAddr := &net.UDPAddr{IP: mdnsGroupIPv4, Port: mdnsPort}

	// Main mDNS responder loop.
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			if cfg.Iface != nil {
				_ = pconn.LeaveGroup(cfg.Iface, &net.UDPAddr{IP: mdnsGroupIPv4})
			}
			_ = pc.Close()
		}()
		// Send initial announcement burst and clear stale cache on shutdown.
		_, _ = pc.WriteTo(lyraResp, mcastAddr)
		_, _ = pc.WriteTo(miConnectResp, mcastAddr)

		buf := make([]byte, 4096)
		var lastQuery time.Time
		for {
			if ctx.Err() != nil {
				break
			}
			_ = pc.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				if !lastQuery.IsZero() && time.Since(lastQuery) >= onDemandIdleTimeout {
					_, _ = pc.WriteTo(lyraGoodbye, mcastAddr)
					_, _ = pc.WriteTo(miConnectGoodbye, mcastAddr)
					lastQuery = time.Time{}
				}
				continue
			}
			udpAddr, ok := addr.(*net.UDPAddr)
			if !ok || n < 12 {
				continue
			}
			// Ignore DNS responses (QR bit set).
			if buf[2]&0x80 != 0 {
				continue
			}
			questions := parseDNSQuestions(buf[:n])
			if len(questions) == 0 {
				continue
			}
			wantsUnicast := udpAddr.Port != mdnsPort
			replyLyra := false
			replyMiConnect := false
			for _, q := range questions {
				if q.qclass&0x8000 != 0 {
					wantsUnicast = true
				}
				if questionMatches(q.name, q.qtype, lyraServiceName, lyraInst) {
					replyLyra = true
				}
				if questionMatches(q.name, q.qtype, miConnectServiceName, miConnectInst) {
					replyMiConnect = true
				}
			}
			if !replyLyra && !replyMiConnect {
				continue
			}
			dest := mcastAddr
			if wantsUnicast {
				dest = udpAddr
			}
			txID := buf[:2]
			lastQuery = time.Now()
			if replyLyra {
				// Refresh timestamp in Lyra TXT for each active browse response.
				fresh := buildLyraResponse(cfg.ReceiverName, lyraInst, cfg.DeviceType, ip4, cfg.LinkLocalV6, ifaceName, onDemandTTLSeconds)
				if wantsUnicast && (txID[0] != 0 || txID[1] != 0) {
					fresh[0], fresh[1] = txID[0], txID[1]
				}
				_, _ = pc.WriteTo(fresh, dest)
			}
			if replyMiConnect {
				pkt := append([]byte(nil), miConnectResp...)
				if wantsUnicast && (txID[0] != 0 || txID[1] != 0) {
					pkt[0], pkt[1] = txID[0], txID[1]
				}
				_, _ = pc.WriteTo(pkt, dest)
			}
		}
		_, _ = pc.WriteTo(lyraGoodbye, mcastAddr)
		_, _ = pc.WriteTo(miConnectGoodbye, mcastAddr)
	}()

	// Reciprocal Lyra peer browser (mirrors Xiaomi phone/PC active discovery).
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		browser, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip4, Port: 0})
		if err != nil {
			return
		}
		defer browser.Close()
		bp := ipv4.NewPacketConn(browser)
		_ = bp.SetTTL(255)
		_ = bp.SetMulticastTTL(255)
		_ = bp.SetMulticastLoopback(false)
		if cfg.Iface != nil {
			_ = bp.SetMulticastInterface(cfg.Iface)
		}
		query := buildLyraBrowseQuery()
		for round := 0; round < 3; round++ {
			_, _ = browser.WriteToUDP(query, mcastAddr)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = browser.WriteToUDP(query, mcastAddr)
			}
		}
	}()

	return d, nil
}

// Close stops discovery and waits for shutdown goodbyes to flush.
func (d *DiscoveryResponder) Close() {
	if d == nil {
		return
	}
	d.cancel()
	d.wg.Wait()
}

type dnsQuestion struct {
	name   string
	qtype  uint16
	qclass uint16
}

func parseDNSQuestions(pkt []byte) []dnsQuestion {
	if len(pkt) < 12 {
		return nil
	}
	qcount := int(binary.BigEndian.Uint16(pkt[4:6]))
	off := 12
	out := make([]dnsQuestion, 0, qcount)
	for i := 0; i < qcount && off < len(pkt); i++ {
		name, next, ok := readDNSName(pkt, off)
		if !ok || next+4 > len(pkt) {
			break
		}
		qtype := binary.BigEndian.Uint16(pkt[next : next+2])
		qclass := binary.BigEndian.Uint16(pkt[next+2 : next+4])
		off = next + 4
		out = append(out, dnsQuestion{name: name, qtype: qtype, qclass: qclass})
	}
	return out
}

func readDNSName(pkt []byte, offset int) (string, int, bool) {
	var labels []string
	cur := offset
	nextOff := offset
	jumped := false
	for steps := 0; steps < 64 && cur < len(pkt); steps++ {
		l := pkt[cur]
		if l == 0 {
			if !jumped {
				nextOff = cur + 1
			}
			return strings.Join(labels, "."), nextOff, true
		}
		if l&0xc0 == 0xc0 {
			if cur+1 >= len(pkt) {
				return "", 0, false
			}
			ptr := int(binary.BigEndian.Uint16(pkt[cur:cur+2]) & 0x3fff)
			if !jumped {
				nextOff = cur + 2
				jumped = true
			}
			cur = ptr
			continue
		}
		start := cur + 1
		end := start + int(l)
		if end > len(pkt) {
			return "", 0, false
		}
		labels = append(labels, string(pkt[start:end]))
		cur = end
		if !jumped {
			nextOff = cur
		}
	}
	return "", 0, false
}

func questionMatches(qname string, qtype uint16, service, instance string) bool {
	qn := strings.ToLower(strings.TrimSuffix(qname, "."))
	svc := strings.ToLower(service)
	fullInst := strings.ToLower(instance + "." + service)
	host := strings.ToLower(instance + ".local")
	if qn == svc && (qtype == 12 || qtype == 255) {
		return true
	}
	if qn == fullInst && (qtype == 16 || qtype == 33 || qtype == 255) {
		return true
	}
	if qn == host && (qtype == 1 || qtype == 28 || qtype == 255) {
		return true
	}
	return false
}

func buildLyraBrowseQuery() []byte {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	b.Write(lyraServiceQName)
	_ = binary.Write(&b, binary.BigEndian, uint16(12))     // PTR
	_ = binary.Write(&b, binary.BigEndian, uint16(0x8001)) // IN + QU
	return b.Bytes()
}

func lyraInstanceName(id string, ip4 net.IP) string {
	var hexDigits strings.Builder
	for _, r := range id {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			hexDigits.WriteRune(r)
		}
	}
	s := strings.ToUpper(hexDigits.String())
	if len(s) >= 8 {
		return s[len(s)-8:]
	}
	return fmt.Sprintf("%02X%02X%02X%02X", ip4[0], ip4[1], ip4[2], ip4[3])
}

func miConnectInstanceName(receiverName, idmSeed string) string {
	suffix := DeriveIDM(idmSeed).InstanceSuffix
	name := sanitizeDNSInstancePrefix(receiverName)
	maxBytes := 63 - (len(suffix) + 2)
	for len(name) > maxBytes {
		runes := []rune(name)
		name = string(runes[:len(runes)-1])
	}
	if name == "" {
		name = "MiAirPlus"
	}
	return fmt.Sprintf("%s(%s)", name, suffix)
}

func sanitizeDNSInstancePrefix(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "MiAirPlus"
	}
	s := b.String()
	if len(s) > 45 {
		s = s[:45]
	}
	return s
}

func encodeXiaomiDebugIP(addr string, sep string) string {
	parts := strings.Split(addr, sep)
	last := len(parts) - 1
	for i, part := range parts {
		if i == 0 || i == last || part == "" {
			continue
		}
		var mapped strings.Builder
		for _, r := range part {
			switch {
			case r >= '0' && r <= '9':
				mapped.WriteRune('#' + (r - '0'))
			case r >= 'a' && r <= 'f':
				mapped.WriteRune('1' + 10 + (r - 'a'))
			case r >= 'A' && r <= 'F':
				mapped.WriteRune('1' + 10 + (r - 'A'))
			default:
				mapped.WriteRune(r)
			}
		}
		parts[i] = mapped.String()
	}
	return strings.Join(parts, sep)
}

func buildLyraAppData(receiverName, instance string, devType DeviceType) []byte {
	instBytes, err := hex.DecodeString(instance)
	if err != nil || len(instBytes) == 0 {
		instBytes = []byte{0, 0, 0, 1}
	}
	if len(instBytes) > 4 {
		instBytes = instBytes[len(instBytes)-4:]
	}
	for len(instBytes) < 4 {
		instBytes = append([]byte{0}, instBytes...)
	}
	nameBytes := []byte(receiverName)
	for len(nameBytes) > 63 {
		runes := []rune(string(nameBytes))
		nameBytes = []byte(string(runes[:len(runes)-1]))
	}
	var p bytes.Buffer
	p.Write([]byte{0x00, 0x40, devType.LyraDiscoveryType()})
	p.Write(instBytes)
	p.Write([]byte{0x00, 0x05, 0x19, 0x24})
	p.Write([]byte{0x10, 0x01, 0x03, 0x0a, 0x03, 0x01, 0xda, 0xae, 0x01, 0x01, 0x80, 0x02})
	p.WriteByte(byte(len(nameBytes)))
	p.Write(nameBytes)
	p.Write([]byte{0x25, 0x01, 0x03})
	return p.Bytes()
}

func encodeTXTRecord(entries []string) []byte {
	var b bytes.Buffer
	for _, entry := range entries {
		raw := []byte(entry)
		if len(raw) > 255 {
			raw = raw[:255]
		}
		b.WriteByte(byte(len(raw)))
		b.Write(raw)
	}
	return b.Bytes()
}

func buildLyraTXT(receiverName, instance string, devType DeviceType, ip4 net.IP, linkLocalV6 net.IP, ifaceName string) []byte {
	appData := base64.StdEncoding.EncodeToString(buildLyraAppData(receiverName, instance, devType))
	debugV4 := encodeXiaomiDebugIP(ip4.String(), ".")
	debugInfo := fmt.Sprintf("{msg:reply, ifname:%s, v4:%s}", ifaceName, debugV4)
	if linkLocalV6 != nil {
		debugV6 := encodeXiaomiDebugIP(linkLocalV6.String(), ":")
		debugInfo = fmt.Sprintf("{msg:reply, ifname:%s, v4:%s, v6:%s}", ifaceName, debugV4, debugV6)
	}
	ts := fmt.Sprintf("%d", time.Now().UnixMilli())
	return encodeTXTRecord([]string{
		"AppData=" + appData,
		"MediumType=8192",
		"CH=0",
		"DebugInfo=" + debugInfo,
		"TS=" + ts,
	})
}

func buildMiConnectTXT(receiverName, idmSeed string, hwAddr *[6]byte, devType DeviceType) []byte {
	derived := DeriveIDM(idmSeed)
	entries := []string{
		"version=196608",
		"apps=[5]",
		"flags=CgE=",
		"name=" + receiverName,
		"idHash=" + derived.IDHashB64,
		fmt.Sprintf("dev=%d", devType),
		"sec=2",
		"appsData=gQAEBIMiww==",
	}
	if hwAddr != nil {
		entries = append(entries, "mac="+base64.StdEncoding.EncodeToString(hwAddr[:]))
	}
	return encodeTXTRecord(entries)
}

func buildServiceMDNSResponse(serviceQName []byte, localOffsetDelta uint16, instance string, srvPort uint16, txt []byte, ip4 net.IP, ip6 net.IP, ttl uint32) []byte {
	additional := uint16(3)
	if ip6 != nil && len(ip6.To16()) == 16 {
		additional = 4
	}
	var pkt bytes.Buffer
	writeU16 := func(v uint16) { _ = binary.Write(&pkt, binary.BigEndian, v) }
	writeU32 := func(v uint32) { _ = binary.Write(&pkt, binary.BigEndian, v) }
	writePtr := func(off uint16) { writeU16(0xc000 | off) }
	writeLabel := func(s string) {
		raw := []byte(s)
		if len(raw) > 63 {
			raw = raw[:63]
		}
		pkt.WriteByte(byte(len(raw)))
		pkt.Write(raw)
	}

	// DNS header: authoritative response, 1 answer (PTR), 3 or 4 additional (SRV, TXT, A, [AAAA]).
	writeU16(0)
	writeU16(0x8400)
	writeU16(0)
	writeU16(1)
	writeU16(0)
	writeU16(additional)

	serviceOff := uint16(pkt.Len())
	pkt.Write(serviceQName)
	localOff := serviceOff + localOffsetDelta

	// PTR answer
	writeU16(12)
	writeU16(1)
	writeU32(ttl)
	instRaw := []byte(instance)
	if len(instRaw) > 63 {
		instRaw = instRaw[:63]
	}
	writeU16(uint16(1 + len(instRaw) + 2))
	instOff := uint16(pkt.Len())
	writeLabel(string(instRaw))
	writePtr(serviceOff)

	// SRV record
	writePtr(instOff)
	writeU16(33)
	writeU16(0x8001)
	writeU32(ttl)
	writeU16(uint16(6 + 1 + len(instRaw) + 2))
	writeU16(0)
	writeU16(0)
	writeU16(srvPort)
	targetOff := uint16(pkt.Len())
	writeLabel(string(instRaw))
	writePtr(localOff)

	// TXT record
	writePtr(instOff)
	writeU16(16)
	writeU16(0x8001)
	writeU32(ttl)
	writeU16(uint16(len(txt)))
	pkt.Write(txt)

	// A record
	writePtr(targetOff)
	writeU16(1)
	writeU16(0x8001)
	writeU32(ttl)
	writeU16(4)
	pkt.Write(ip4.To4())

	// Optional AAAA record
	if ip6 != nil && len(ip6.To16()) == 16 {
		writePtr(targetOff)
		writeU16(28)
		writeU16(0x8001)
		writeU32(ttl)
		writeU16(16)
		pkt.Write(ip6.To16())
	}

	return pkt.Bytes()
}

func buildLyraResponse(receiverName, instance string, devType DeviceType, ip4, linkLocalV6 net.IP, ifaceName string, ttl uint32) []byte {
	txt := buildLyraTXT(receiverName, instance, devType, ip4, linkLocalV6, ifaceName)
	// "\x0a_lyra-mdns\x04_udp" is 16 bytes, so "local" starts at serviceOff + 16.
	return buildServiceMDNSResponse(lyraServiceQName, 16, instance, mdnsPort, txt, ip4, linkLocalV6, ttl)
}

func buildMiConnectResponse(receiverName, instance, idmSeed string, hwAddr *[6]byte, devType DeviceType, ip4, ip6 net.IP, ttl uint32) []byte {
	txt := buildMiConnectTXT(receiverName, idmSeed, hwAddr, devType)
	// "\x0b_mi-connect\x04_udp" is 17 bytes, so "local" starts at serviceOff + 17.
	return buildServiceMDNSResponse(miConnectQName, 17, instance, miConnectDiscoveryPort, txt, ip4, ip6, ttl)
}

func rewriteDNSTTLs(pkt []byte, ttl uint32) []byte {
	if len(pkt) < 12 {
		return append([]byte(nil), pkt...)
	}
	out := append([]byte(nil), pkt...)
	qcount := int(binary.BigEndian.Uint16(pkt[4:6]))
	rcount := int(binary.BigEndian.Uint16(pkt[6:8])) +
		int(binary.BigEndian.Uint16(pkt[8:10])) +
		int(binary.BigEndian.Uint16(pkt[10:12]))
	off := 12
	for i := 0; i < qcount; i++ {
		_, next, ok := readDNSName(pkt, off)
		if !ok || next+4 > len(pkt) {
			return out
		}
		off = next + 4
	}
	for i := 0; i < rcount; i++ {
		_, next, ok := readDNSName(pkt, off)
		if !ok || next+10 > len(pkt) {
			return out
		}
		binary.BigEndian.PutUint32(out[next+4:next+8], ttl)
		rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
		off = next + 10 + rdlen
		if off > len(pkt) {
			return out
		}
	}
	return out
}
