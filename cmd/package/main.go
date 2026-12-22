// Package produces native fnOS packages using the official fnpack tool.
// It includes corresponding source and normalizes Unix permissions and LF bytes.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

type buildOptions struct {
	fnpack    string
	native    string
	platforms []string
	key       string
	cert      string
	nosign    bool
}

func main() {
	fnpack := flag.String("fnpack", "fnpack", "official fnpack executable")
	native := flag.String("runtime-dir", "", "directory containing verified amd64 and arm64 native audio runtimes")
	platformFlag := flag.String("platform", "all", "target fnOS platform(s): all, x86, arm, or comma-separated x86,arm")
	key := flag.String("key", "", "developer private key for fnpack 1.3.3+ signing (defaults to imported fnpack cert)")
	cert := flag.String("cert", "", "developer certificate for fnpack 1.3.3+ signing (defaults to imported fnpack cert)")
	nosign := flag.Bool("nosign", false, "skip fnpack package signing (local debugging only)")
	flag.Parse()
	platforms, err := parsePlatforms(*platformFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	opts := buildOptions{
		fnpack:    *fnpack,
		native:    *native,
		platforms: platforms,
		key:       *key,
		cert:      *cert,
		nosign:    *nosign,
	}
	if err := build(opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parsePlatforms(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	seen := map[string]bool{}
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		switch p {
		case "all", "x86", "arm":
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		default:
			return nil, fmt.Errorf("unsupported platform %q (use all, x86, or arm)", p)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one platform is required")
	}
	return out, nil
}

func archesForPlatform(platform string) []string {
	switch platform {
	case "x86":
		return []string{"amd64"}
	case "arm":
		return []string{"arm64"}
	default:
		return []string{"amd64", "arm64"}
	}
}

func fnpackBuildArgs(stage, key, cert string, nosign bool) []string {
	args := []string{"build", "--directory", stage}
	if nosign {
		return append(args, "--nosign")
	}
	if key != "" {
		args = append(args, "--key", key)
	}
	if cert != "" {
		args = append(args, "--cert", cert)
	}
	return args
}

func readManifestVersion(manifestPath string) (string, error) {
	b, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "version" && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), nil
		}
	}
	return "", fmt.Errorf("manifest missing version")
}

func updateManifestPlatform(manifestPath, platform string) error {
	b, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n")
	updated := false
	for i, line := range lines {
		k, _, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "platform" {
			lines[i] = "platform=" + platform
			updated = true
			break
		}
	}
	if !updated {
		lines = append(lines, "platform="+platform)
	}
	return os.WriteFile(manifestPath, []byte(strings.Join(lines, "\n")), 0644)
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0644)
}

func copyTree(source, target string) error {
	return copyTreeWithExec(source, target, false)
}

func copyTreeWithExec(source, target string, execFiles bool) error {
	return filepath.WalkDir(source, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(source, path)
		dest := filepath.Join(target, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := fs.FileMode(0644)
		if execFiles {
			mode = 0755
		}
		if strings.HasPrefix(filepath.ToSlash(rel), "cmd/") {
			mode = 0755
			b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		} else if filepath.ToSlash(rel) == "manifest" {
			b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		}
		return os.WriteFile(dest, b, mode)
	})
}

// copyRuntimeLibsDedup copies runtime shared libraries while omitting byte-identical
// minor-version duplicates (e.g. libavcodec.so.62.28.100 when identical libavcodec.so.62
// is already present as the ELF DT_NEEDED SONAME).
func copyRuntimeLibsDedup(source, target string) error {
	type libFile struct {
		rel  string
		dir  string
		base string
		sum  [32]byte
		data []byte
	}
	var files []libFile
	if err := filepath.WalkDir(source, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(source, path)
		dest := filepath.Join(target, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files = append(files, libFile{
			rel:  rel,
			dir:  filepath.Dir(rel),
			base: filepath.Base(rel),
			sum:  sha256.Sum256(b),
			data: b,
		})
		return nil
	}); err != nil {
		return err
	}
	// Sort shorter names first within each directory so SONAME (*.so.<major>) precedes
	// longer versioned duplicates (*.so.<major>.<minor>.<patch>).
	sort.Slice(files, func(i, j int) bool {
		if files[i].dir != files[j].dir {
			return files[i].dir < files[j].dir
		}
		if len(files[i].base) != len(files[j].base) {
			return len(files[i].base) < len(files[j].base)
		}
		return files[i].base < files[j].base
	})
	type dedupKey struct {
		dir string
		sum [32]byte
	}
	kept := map[dedupKey][]string{}
	for _, f := range files {
		key := dedupKey{dir: f.dir, sum: f.sum}
		duplicateVersioned := false
		if strings.Contains(f.base, ".so.") {
			for _, existing := range kept[key] {
				if strings.HasPrefix(f.base, existing+".") {
					duplicateVersioned = true
					break
				}
			}
		}
		if duplicateVersioned {
			continue
		}
		kept[key] = append(kept[key], f.base)
		if err := os.WriteFile(filepath.Join(target, f.rel), f.data, 0644); err != nil {
			return err
		}
	}
	return nil
}
func sourceArchive(root, target string) error {
	f, err := os.Create(target)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	skip := map[string]bool{".git": true, "node_modules": true, "dist": true, "build": true, "data": true, ".vite": true}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		top := strings.Split(filepath.ToSlash(rel), "/")[0]
		allowed := map[string]bool{"cmd": true, "internal": true, "frontend": true, "scripts": true, "packaging": true, "docs": true, ".github": true, "go.mod": true, "go.sum": true, "LICENSE": true, "README.md": true, "UPSTREAM.md": true, ".gitignore": true, ".gitattributes": true}
		if !allowed[top] || skip[d.Name()] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if strings.HasSuffix(rel, ".fpk") || strings.HasSuffix(rel, ".exe") || strings.HasSuffix(rel, ".log") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := int64(0644)
		if strings.HasSuffix(rel, ".sh") || strings.HasPrefix(filepath.ToSlash(rel), "packaging/fpk/cmd/") {
			mode = 0755
			b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), Mode: mode, Size: int64(len(b))}
		if err = tw.WriteHeader(h); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	})
	if e := tw.Close(); err == nil {
		err = e
	}
	if e := gz.Close(); err == nil {
		err = e
	}
	return err
}
func repack(input, output string) error {
	b, err := os.ReadFile(input)
	if err != nil {
		return err
	}
	b, err = normalizeTar(b, false)
	if err != nil {
		return err
	}
	return os.WriteFile(output, b, 0644)
}
func normalizeSignedOuterModes(input, output string) error {
	b, err := os.ReadFile(input)
	if err != nil {
		return err
	}
	b, err = normalizeSignedOuterModesBytes(b)
	if err != nil {
		return err
	}
	return os.WriteFile(output, b, 0644)
}
func normalizeSignedOuterModesBytes(input []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		hdr := *h
		if hdr.Typeflag == tar.TypeDir || strings.HasPrefix(name, "cmd/") {
			hdr.Mode = 0755
		} else {
			hdr.Mode = 0644
		}
		hdr.Size = int64(len(b))
		if err = tw.WriteHeader(&hdr); err != nil {
			return nil, err
		}
		if _, err = tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err = tw.Close(); err != nil {
		return nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
func normalizeTar(input []byte, app bool) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	type item struct {
		h tar.Header
		b []byte
	}
	items := []item{}
	checksum := ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if name == "app.tgz" && !app {
			b, err = normalizeTar(b, true)
			if err != nil {
				return nil, err
			}
			sum := md5.Sum(b)
			checksum = hex.EncodeToString(sum[:])
		}
		if h.Typeflag == tar.TypeDir || strings.HasPrefix(name, "cmd/") || app && (strings.HasPrefix(name, "bin/") || strings.HasPrefix(name, "runtime/") && strings.Contains(name, "/bin/")) {
			h.Mode = 0755
		} else {
			h.Mode = 0644
		}
		if strings.HasPrefix(name, "cmd/") {
			b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
		}
		h.Size = int64(len(b))
		items = append(items, item{*h, b})
	}
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for _, entry := range items {
		if strings.TrimPrefix(entry.h.Name, "./") == "manifest" && !app {
			lines := strings.Split(strings.ReplaceAll(string(entry.b), "\r", ""), "\n")
			for i, line := range lines {
				k, _, ok := strings.Cut(line, "=")
				if ok && strings.TrimSpace(k) == "checksum" {
					lines[i] = "checksum = " + checksum
				}
			}
			entry.b = []byte(strings.Join(lines, "\n"))
			entry.h.Size = int64(len(entry.b))
		}
		if err = tw.WriteHeader(&entry.h); err != nil {
			return nil, err
		}
		if _, err = tw.Write(entry.b); err != nil {
			return nil, err
		}
	}
	if err = tw.Close(); err != nil {
		return nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
func build(opts buildOptions) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(root, "internal/web/dist/index.html")); err != nil {
		return fmt.Errorf("build frontend first")
	}
	version, err := readManifestVersion(filepath.Join(root, "packaging/fpk/manifest"))
	if err != nil {
		return err
	}
	fnpackPath, err := exec.LookPath(opts.fnpack)
	if err != nil {
		return err
	}
	fnpackPath, err = filepath.Abs(fnpackPath)
	if err != nil {
		return err
	}
	if !opts.nosign && runtime.GOOS == "windows" {
		fmt.Fprintln(os.Stderr, "warning: signed FPK builds on Windows do not repack after fnpack; prefer Linux/macOS to guarantee Unix execute bits on signed packages")
	}
	out := filepath.Join(root, "dist")
	if err = os.MkdirAll(out, 0755); err != nil {
		return err
	}
	var sums strings.Builder
	for _, platform := range opts.platforms {
		stage, err := os.MkdirTemp(filepath.Join(root, "build"), "fpk-"+platform+"-")
		if os.IsNotExist(err) {
			if err = os.MkdirAll(filepath.Join(root, "build"), 0755); err != nil {
				return err
			}
			stage, err = os.MkdirTemp(filepath.Join(root, "build"), "fpk-"+platform+"-")
		}
		if err != nil {
			return err
		}
		if err = copyTree(filepath.Join(root, "packaging/fpk"), stage); err != nil {
			return err
		}
		// Official fnpack build checks expect wizard/ to exist.
		if err = os.MkdirAll(filepath.Join(stage, "wizard"), 0755); err != nil {
			return err
		}
		if err = updateManifestPlatform(filepath.Join(stage, "manifest"), platform); err != nil {
			return err
		}
		for _, arch := range archesForPlatform(platform) {
			if opts.native == "" {
				return fmt.Errorf("AirPlay 2 package requires --runtime-dir with verified native runtime(s)")
			}
			runtimeSource := filepath.Join(opts.native, arch)
			if err = verifyRuntime(runtimeSource, arch); err != nil {
				return err
			}
			for _, dir := range []string{"bin", "lib", "share", "licenses"} {
				srcDir := filepath.Join(runtimeSource, dir)
				if dir == "share" {
					if _, statErr := os.Stat(srcDir); os.IsNotExist(statErr) {
						continue
					}
				}
				dstDir := filepath.Join(stage, "app/runtime", arch, dir)
				if dir == "lib" {
					err = copyRuntimeLibsDedup(srcDir, dstDir)
				} else {
					err = copyTreeWithExec(srcDir, dstDir, dir == "bin")
				}
				if err != nil {
					return err
				}
			}
			bin := filepath.Join(stage, "app/bin", arch)
			if err = os.MkdirAll(bin, 0755); err != nil {
				return err
			}
			command := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(bin, "miair-plus"), "./cmd/miair-plus")
			command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
			command.Stdout = os.Stdout
			command.Stderr = os.Stderr
			if err = command.Run(); err != nil {
				return err
			}
			_ = os.Chmod(filepath.Join(bin, "miair-plus"), 0755)
		}
		if err = sourceArchive(root, filepath.Join(stage, "app/source.tar.gz")); err != nil {
			return err
		}
		license, _ := os.ReadFile(filepath.Join(root, "LICENSE"))
		_ = os.WriteFile(filepath.Join(stage, "app/LICENSE"), license, 0644)
		command := exec.Command(fnpackPath, fnpackBuildArgs(stage, opts.key, opts.cert, opts.nosign)...)
		command.Dir = stage
		command.Stdout = os.Stdout
		command.Stderr = os.Stderr
		if err = command.Run(); err != nil {
			return err
		}
		matches, _ := filepath.Glob(filepath.Join(stage, "*.fpk"))
		if len(matches) != 1 {
			return fmt.Errorf("fnpack produced %d packages", len(matches))
		}
		name := fmt.Sprintf("miair-plus-%s-%s.fpk", version, platform)
		target := filepath.Join(out, name)
		if opts.nosign {
			if err = repack(matches[0], target); err != nil {
				return err
			}
		} else if runtime.GOOS == "windows" {
			// Fix outer Unix execute bits on cmd/* without altering any signed file bytes.
			if err = normalizeSignedOuterModes(matches[0], target); err != nil {
				return err
			}
		} else {
			// Preserve the exact signed archive produced by fnpack 1.3.3+.
			if err = copyFile(matches[0], target); err != nil {
				return err
			}
		}
		b, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
		fmt.Println(target)
	}
	return os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(sums.String()), 0644)
}
