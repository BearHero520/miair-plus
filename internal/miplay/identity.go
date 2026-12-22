// Package miplay implements a clean-room Go Xiaomi MiPlay (小米妙播) audio
// receiver supporting mDNS Lyra/Mi-Connect discovery, Lyra UDP handshake,
// SafetyAuth TCP control, and WFD/RTSP encrypted MPEG-TS AAC audio reception.
package miplay

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// DeviceType selects how the receiver is categorized in Xiaomi Control Center.
type DeviceType uint8

const (
	DeviceTelevision     DeviceType = 2
	DeviceSpeaker        DeviceType = 4
	DeviceVehicle        DeviceType = 5
	DeviceDisplaySpeaker DeviceType = 16
	DeviceTablet         DeviceType = 18
)

// ParseDeviceType converts a persisted config value to a MiPlay protocol DeviceType.
func ParseDeviceType(raw string) DeviceType {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "television":
		return DeviceTelevision
	case "display_speaker", "screen_speaker":
		return DeviceDisplaySpeaker
	case "tablet":
		return DeviceTablet
	case "vehicle":
		return DeviceVehicle
	default:
		return DeviceSpeaker
	}
}

func (d DeviceType) String() string {
	switch d {
	case DeviceTelevision:
		return "tv"
	case DeviceDisplaySpeaker:
		return "display_speaker"
	case DeviceTablet:
		return "tablet"
	case DeviceVehicle:
		return "vehicle"
	default:
		return "speaker"
	}
}

func (d DeviceType) ModelName() string {
	switch d {
	case DeviceTelevision:
		return "Android TV"
	case DeviceDisplaySpeaker:
		return "Display Speaker"
	case DeviceTablet:
		return "Android Tablet"
	case DeviceVehicle:
		return "Android Automotive"
	default:
		return "Smart Speaker"
	}
}

// LyraDiscoveryType maps the Mi-Connect category to NetBus/Lyra discovery AppData category.
func (d DeviceType) LyraDiscoveryType() byte {
	switch d {
	case DeviceVehicle:
		return 8
	case DeviceTelevision:
		return 3
	case DeviceTablet:
		return 2
	default:
		return 5
	}
}

// LyraSyncType maps the Mi-Connect category to Lyra physical-sync DeviceInfo category.
func (d DeviceType) LyraSyncType() byte {
	switch d {
	case DeviceVehicle:
		return 8
	case DeviceTelevision:
		return 3
	case DeviceTablet:
		return 2
	case DeviceDisplaySpeaker:
		return 5
	default:
		return 0
	}
}

// Identity holds persistent receiver identifiers stored in the application data directory.
type Identity struct {
	IDMInstanceID  string `json:"idm_instance_id"`
	LyraInstanceID string `json:"lyra_instance_id"`
	MediaDeviceID  string `json:"media_device_id"`
}

// IDMDerived contains the deterministic identifiers derived from IDMInstanceID.
type IDMDerived struct {
	DIDHash        string
	ShortID        string
	InstanceSuffix string
	IDHashB64      string
}

// DeriveIDM computes the anonymous IDM hash, 3-char short ID, 10-char instance suffix,
// and standard Base64 idHash advertised in _mi-connect TXT records.
func DeriveIDM(seed string) IDMDerived {
	sum := sha256.Sum256([]byte(seed))
	didHash := base64.RawURLEncoding.EncodeToString(sum[:])
	shortID := didHash[:3]
	return IDMDerived{
		DIDHash:        didHash,
		ShortID:        shortID,
		InstanceSuffix: didHash[:10],
		IDHashB64:      base64.StdEncoding.EncodeToString([]byte(shortID)),
	}
}

// LoadOrCreateIdentity loads a persistent MiPlay identity from dir or creates one atomically.
func LoadOrCreateIdentity(dir string) (Identity, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Identity{}, err
	}
	path := filepath.Join(dir, "miplay-identity.json")
	if b, err := os.ReadFile(path); err == nil {
		var id Identity
		if json.Unmarshal(b, &id) == nil && id.IDMInstanceID != "" && len(id.LyraInstanceID) == 8 && id.MediaDeviceID != "" {
			return id, nil
		}
	}
	id := Identity{
		IDMInstanceID:  randomUUIDv4(),
		LyraInstanceID: strings.ToUpper(randomHex(4)),
		MediaDeviceID:  strings.ToUpper(randomHex(4)),
	}
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return Identity{}, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return Identity{}, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return Identity{}, err
	}
	return id, nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randomUUIDv4() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func resolveInterfaceForIP(ip net.IP) (iface *net.Interface, linkLocalV6 net.IP, globalV6 net.IP, hwAddr [6]byte, hasMAC bool) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil, nil, hwAddr, false
	}
	for i := range ifaces {
		addrs, _ := ifaces[i].Addrs()
		matched := false
		for _, a := range addrs {
			addrIP, _, err := net.ParseCIDR(a.String())
			if err == nil && addrIP != nil && addrIP.Equal(ip) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		cp := ifaces[i]
		iface = &cp
		if len(cp.HardwareAddr) == 6 {
			copy(hwAddr[:], cp.HardwareAddr)
			hasMAC = true
		}
		for _, a := range addrs {
			addrIP, _, err := net.ParseCIDR(a.String())
			if err != nil || addrIP == nil || addrIP.To4() != nil {
				continue
			}
			v6 := addrIP.To16()
			if v6 == nil {
				continue
			}
			if v6.IsLinkLocalUnicast() && linkLocalV6 == nil {
				linkLocalV6 = append(net.IP(nil), v6...)
			} else if !v6.IsLinkLocalUnicast() && !v6.IsLoopback() && !v6.IsUnspecified() && !v6.IsMulticast() && globalV6 == nil {
				globalV6 = append(net.IP(nil), v6...)
			}
		}
		break
	}
	return
}
