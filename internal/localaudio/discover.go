// Package localaudio discovers local Linux ALSA / USB audio output devices and
// drives low-latency, lossless PCM playback with pure-Go DSP, software volume,
// real-time visualization, and multi-room delay alignment.
package localaudio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Device describes a discoverable local ALSA playback endpoint.
type Device struct {
	DID         string `json:"did"`
	CardIndex   int    `json:"card_index"`
	CardID      string `json:"card_id"`
	DeviceIndex int    `json:"device_index"`
	ALSAName    string `json:"alsa_name"`
	Name        string `json:"name"`
	CardName    string `json:"card_name"`
	PCMName     string `json:"pcm_name"`
	Bus         string `json:"bus"` // "usb" | "hdmi" | "pci" | "other"
	IsUSB       bool   `json:"is_usb"`
	USBVendor   string `json:"usb_vendor,omitempty"`
	USBProduct  string `json:"usb_product,omitempty"`
	Hardware    string `json:"hardware"` // "LOCAL_USB" | "LOCAL_AUDIO"
}

// Diagnostics summarizes host audio device visibility, permissions, and backend status.
type Diagnostics struct {
	Platform         string   `json:"platform"`
	Supported        bool     `json:"supported"`
	DevSndExists     bool     `json:"dev_snd_exists"`
	DevSndAccessible bool     `json:"dev_snd_accessible"`
	ALSAConfigPath   string   `json:"alsa_config_path,omitempty"`
	Backend          string   `json:"backend"` // "ffmpeg-alsa" | "aplay" | "none"
	BackendReady     bool     `json:"backend_ready"`
	Devices          []Device `json:"devices"`
	Status           string   `json:"status"` // "ready" | "no_devices" | "no_permission" | "no_dev_snd" | "no_backend" | "unsupported_os"
	Hint             string   `json:"hint"`
}

// DiscoverOptions allows injecting paths and probes for deterministic testing.
type DiscoverOptions struct {
	GOOS       string
	ProcRoot   string
	SysRoot    string
	DevRoot    string
	FFmpegPath string
	RuntimeDir string
	AplayPath  string
	ProbeOpen  func(path string) error
}

type cardInfo struct {
	index       int
	id          string
	driver      string
	shortName   string
	description string
}

var (
	cardHeaderRe = regexp.MustCompile(`^\s*(\d+)\s+\[([^\]]+)\]:\s*(.+?)\s+-\s+(.+)$`)
	pcmLineRe    = regexp.MustCompile(`^\s*(\d+)-(\d+):\s*(.*)$`)

	backendCacheMu sync.Mutex
	backendCache   = map[string]bool{}
)

// ResolveALSAConfig locates an ALSA configuration file, preferring the bundled
// runtime configuration when available so fnOS requires no manual apt packages.
func ResolveALSAConfig(runtimeDir string) string {
	if env := strings.TrimSpace(os.Getenv("ALSA_CONFIG_PATH")); env != "" {
		if st, err := os.Stat(env); err == nil && !st.IsDir() {
			return env
		}
	}
	candidates := []string{}
	if runtimeDir != "" {
		candidates = append(candidates, filepath.Join(runtimeDir, "share", "alsa", "alsa.conf"))
	}
	candidates = append(candidates, "/usr/share/alsa/alsa.conf", "/etc/alsa/alsa.conf")
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// FFmpegSupportsALSA checks whether the given FFmpeg executable includes the alsa outdev.
func FFmpegSupportsALSA(ffmpegPath string) bool {
	if ffmpegPath == "" {
		return false
	}
	backendCacheMu.Lock()
	if cached, ok := backendCache[ffmpegPath]; ok {
		backendCacheMu.Unlock()
		return cached
	}
	backendCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-devices").Output()
	supported := false
	if err == nil {
		scanner := bufio.NewScanner(strings.NewReader(string(out)))
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 2 && strings.Contains(fields[0], "E") && fields[1] == "alsa" {
				supported = true
				break
			}
		}
	}
	backendCacheMu.Lock()
	backendCache[ffmpegPath] = supported
	backendCacheMu.Unlock()
	return supported
}

// DetectBackend determines the preferred ALSA playback backend.
func DetectBackend(ffmpegPath, aplayPath, runtimeDir string) (backend string, exe string) {
	if ffmpegPath != "" && FFmpegSupportsALSA(ffmpegPath) {
		return "ffmpeg-alsa", ffmpegPath
	}
	if runtime.GOOS == "linux" {
		for _, sysFFmpeg := range []string{"/usr/trim/bin/ffmpeg", "/usr/bin/ffmpeg", "/var/apps/ffmpeg/target/bin/ffmpeg"} {
			if sysFFmpeg != ffmpegPath {
				if p, err := exec.LookPath(sysFFmpeg); err == nil && FFmpegSupportsALSA(p) {
					return "ffmpeg-alsa", p
				}
			}
		}
	}
	if aplayPath != "" {
		if p, err := exec.LookPath(aplayPath); err == nil {
			return "aplay", p
		}
	}
	candidates := []string{"aplay", "/usr/bin/aplay", "/bin/aplay"}
	if runtimeDir != "" {
		candidates = append([]string{filepath.Join(runtimeDir, "bin", "aplay")}, candidates...)
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return "aplay", p
		}
	}
	return "none", ""
}

// Discover enumerates local ALSA playback endpoints and reports device/permission health.
func Discover(opts DiscoverOptions) Diagnostics {
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	procRoot := opts.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	sysRoot := opts.SysRoot
	if sysRoot == "" {
		sysRoot = "/sys"
	}
	devRoot := opts.DevRoot
	if devRoot == "" {
		devRoot = "/dev"
	}

	diag := Diagnostics{
		Platform: goos,
		Devices:  []Device{},
	}
	if goos != "linux" {
		diag.Status = "unsupported_os"
		diag.Hint = "USB / 本机 ALSA 声卡直通仅在 Linux / 飞牛 fnOS 环境下可用"
		return diag
	}
	diag.Supported = true
	diag.ALSAConfigPath = ResolveALSAConfig(opts.RuntimeDir)

	backend, _ := DetectBackend(opts.FFmpegPath, opts.AplayPath, opts.RuntimeDir)
	diag.Backend = backend
	diag.BackendReady = backend != "none"

	sndDir := filepath.Join(devRoot, "snd")
	if st, err := os.Stat(sndDir); err == nil && st.IsDir() {
		diag.DevSndExists = true
	}

	cards := parseProcCards(filepath.Join(procRoot, "asound", "cards"))
	devices := parseProcPCM(filepath.Join(procRoot, "asound", "pcm"), cards, sysRoot)
	diag.Devices = devices

	if diag.DevSndExists {
		diag.DevSndAccessible = checkDevSndAccess(sndDir, devices, opts.ProbeOpen)
	}

	switch {
	case !diag.DevSndExists:
		diag.Status = "no_dev_snd"
		diag.Hint = "未检测到 /dev/snd 音频设备目录；若使用 Docker，请在 compose 中映射 /dev/snd:/dev/snd 并重建容器"
	case len(diag.Devices) == 0:
		diag.Status = "no_devices"
		diag.Hint = "未检测到可用的播放声卡，请确认 USB 声卡或解码器已插紧并被系统识别"
	case !diag.DevSndAccessible:
		diag.Status = "no_permission"
		diag.Hint = "已发现声卡，但当前进程缺少 /dev/snd 读写权限，请将运行账号加入 audio 组或升级最新 FPK 安装包"
	case !diag.BackendReady:
		diag.Status = "no_backend"
		diag.Hint = "已发现声卡，但缺少 ALSA 播放组件（内置 FFmpeg 需启用 ALSA 输出，或系统安装 alsa-utils）"
	default:
		diag.Status = "ready"
		diag.Hint = fmt.Sprintf("已检测到 %d 个可用音频输出设备", len(diag.Devices))
	}
	return diag
}

func checkDevSndAccess(sndDir string, devices []Device, probe func(string) error) bool {
	if probe == nil {
		probe = func(path string) error {
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				return err
			}
			_ = f.Close()
			return nil
		}
	}
	candidates := make([]string, 0, len(devices)*2)
	for _, d := range devices {
		candidates = append(candidates,
			filepath.Join(sndDir, fmt.Sprintf("pcmC%dD%dp", d.CardIndex, d.DeviceIndex)),
			filepath.Join(sndDir, fmt.Sprintf("controlC%d", d.CardIndex)),
		)
	}
	if len(candidates) == 0 {
		if entries, err := os.ReadDir(sndDir); err == nil {
			for _, e := range entries {
				name := e.Name()
				if strings.HasPrefix(name, "pcmC") && strings.HasSuffix(name, "p") || strings.HasPrefix(name, "controlC") {
					candidates = append(candidates, filepath.Join(sndDir, name))
				}
			}
		}
	}
	if len(candidates) == 0 {
		return false
	}
	checked := 0
	for _, path := range candidates {
		err := probe(path)
		if err == nil || errors.Is(err, syscall.EBUSY) {
			return true
		}
		if os.IsNotExist(err) {
			continue
		}
		checked++
	}
	// If none of the device nodes existed yet (e.g. partial sysfs), treat as inaccessible.
	return checked == 0 && len(devices) > 0
}

func parseProcCards(path string) map[int]cardInfo {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	cards := map[int]cardInfo{}
	var current *cardInfo
	scanner := bufio.NewScanner(strings.NewReader(string(b)))
	for scanner.Scan() {
		line := scanner.Text()
		if m := cardHeaderRe.FindStringSubmatch(line); m != nil {
			idx, err := strconv.Atoi(m[1])
			if err != nil {
				continue
			}
			info := cardInfo{
				index:     idx,
				id:        strings.TrimSpace(m[2]),
				driver:    strings.TrimSpace(m[3]),
				shortName: strings.TrimSpace(m[4]),
			}
			cards[idx] = info
			c := cards[idx]
			current = &c
			continue
		}
		if current != nil && strings.TrimSpace(line) != "" {
			current.description = strings.TrimSpace(line)
			cards[current.index] = *current
			current = nil
		}
	}
	return cards
}

func parseProcPCM(path string, cards map[int]cardInfo, sysRoot string) []Device {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	// Count duplicate ALSA card IDs so DID & plughw remain unambiguous.
	idCounts := map[string]int{}
	for _, c := range cards {
		if id := sanitizeToken(c.id); id != "" {
			idCounts[id]++
		}
	}

	var out []Device
	scanner := bufio.NewScanner(strings.NewReader(string(b)))
	for scanner.Scan() {
		line := scanner.Text()
		m := pcmLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		cardIdx, err1 := strconv.Atoi(m[1])
		devIdx, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil {
			continue
		}
		rest := m[3]
		if !strings.Contains(strings.ToLower(rest), "playback") {
			continue
		}
		parts := strings.Split(rest, ":")
		pcmName := strings.TrimSpace(parts[0])
		if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
			pcmName = strings.TrimSpace(parts[1])
		}

		card, hasCard := cards[cardIdx]
		if strings.EqualFold(card.id, "pcsp") || strings.EqualFold(card.driver, "PC-Speaker") || strings.Contains(strings.ToLower(pcmName), "pcspeaker") {
			continue
		}
		cardID := sanitizeToken(card.id)
		alsaName := fmt.Sprintf("plughw:%d,%d", cardIdx, devIdx)
		didKey := fmt.Sprintf("card%d", cardIdx)
		if cardID != "" && idCounts[cardID] == 1 {
			alsaName = fmt.Sprintf("plughw:CARD=%s,DEV=%d", cardID, devIdx)
			didKey = cardID
		}

		bus, vendor, product := inspectSysfsSoundCard(sysRoot, cardIdx, card, pcmName)
		isUSB := bus == "usb"
		cardDisplay := card.shortName
		if product != "" {
			cardDisplay = product
		}
		if cardDisplay == "" && hasCard {
			cardDisplay = card.id
		}
		if cardDisplay == "" {
			cardDisplay = fmt.Sprintf("声卡 %d", cardIdx)
		}
		friendly := cardDisplay
		if pcmName != "" && !strings.EqualFold(pcmName, cardDisplay) && !strings.EqualFold(pcmName, "USB Audio") {
			friendly = fmt.Sprintf("%s · %s", cardDisplay, pcmName)
		} else if devIdx > 0 {
			friendly = fmt.Sprintf("%s #%d", cardDisplay, devIdx)
		}
		hardware := "LOCAL_AUDIO"
		if isUSB {
			hardware = "LOCAL_USB"
		}
		out = append(out, Device{
			DID:         fmt.Sprintf("local:alsa:%s:%d", didKey, devIdx),
			CardIndex:   cardIdx,
			CardID:      card.id,
			DeviceIndex: devIdx,
			ALSAName:    alsaName,
			Name:        friendly,
			CardName:    cardDisplay,
			PCMName:     pcmName,
			Bus:         bus,
			IsUSB:       isUSB,
			USBVendor:   vendor,
			USBProduct:  product,
			Hardware:    hardware,
		})
	}

	// Present USB audio devices first, then analog/other, and HDMI last.
	busRank := func(bus string) int {
		switch bus {
		case "usb":
			return 0
		case "pci", "other":
			return 1
		case "hdmi":
			return 2
		default:
			return 1
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := busRank(out[i].Bus), busRank(out[j].Bus)
		if ri != rj {
			return ri < rj
		}
		if out[i].CardIndex != out[j].CardIndex {
			return out[i].CardIndex < out[j].CardIndex
		}
		return out[i].DeviceIndex < out[j].DeviceIndex
	})
	return out
}

func inspectSysfsSoundCard(sysRoot string, cardIdx int, card cardInfo, pcmName string) (bus, vendor, product string) {
	lowerDriver := strings.ToLower(card.driver)
	lowerDesc := strings.ToLower(card.description + " " + card.shortName + " " + pcmName)

	cardDir := filepath.Join(sysRoot, "class", "sound", fmt.Sprintf("card%d", cardIdx))
	devLink := filepath.Join(cardDir, "device")
	isUSB := strings.Contains(lowerDriver, "usb") || strings.Contains(lowerDesc, "usb-audio")

	if resolved, err := filepath.EvalSymlinks(devLink); err == nil {
		if strings.Contains(strings.ToLower(resolved), "/usb") {
			isUSB = true
		}
		// Walk up a couple levels to read USB manufacturer / product strings.
		cur := resolved
		for depth := 0; depth < 3; depth++ {
			if vendor == "" {
				vendor = readTrimmedFile(filepath.Join(cur, "manufacturer"))
			}
			if product == "" {
				product = readTrimmedFile(filepath.Join(cur, "product"))
			}
			if vendor != "" && product != "" {
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	} else {
		// Also support direct directories in mock/test sysfs trees.
		if vendor == "" {
			vendor = readTrimmedFile(filepath.Join(devLink, "manufacturer"))
		}
		if product == "" {
			product = readTrimmedFile(filepath.Join(devLink, "product"))
		}
		if readTrimmedFile(filepath.Join(devLink, "bus")) == "usb" {
			isUSB = true
		}
	}
	if uevent := readTrimmedFile(filepath.Join(devLink, "uevent")); uevent != "" {
		if strings.Contains(strings.ToLower(uevent), "usb") {
			isUSB = true
		}
	}

	if isUSB {
		return "usb", vendor, product
	}
	if strings.Contains(lowerDesc, "hdmi") || strings.Contains(lowerDesc, "displayport") {
		return "hdmi", vendor, product
	}
	if strings.Contains(lowerDriver, "hda") || strings.Contains(lowerDriver, "pci") {
		return "pci", vendor, product
	}
	return "other", vendor, product
}

func readTrimmedFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func sanitizeToken(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ValidateALSADevice checks that an ALSA device specifier only uses safe characters
// before passing it to an external player command.
func ValidateALSADevice(dev string) error {
	dev = strings.TrimSpace(dev)
	if dev == "" || len(dev) > 96 {
		return errors.New("无效的声卡设备标识")
	}
	if strings.HasPrefix(dev, "-") {
		return errors.New("无效的声卡设备标识")
	}
	for _, r := range dev {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == ':' || r == ',' || r == '=' || r == '_' || r == '-' || r == '.'
		if !ok {
			return fmt.Errorf("声卡设备标识包含非法字符: %q", r)
		}
	}
	return nil
}
