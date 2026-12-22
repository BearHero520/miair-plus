package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func archive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0666, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		tw.Write(data)
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}
func readArchive(t *testing.T, b []byte) (map[string][]byte, map[string]int64) {
	t.Helper()
	gz, e := gzip.NewReader(bytes.NewReader(b))
	if e != nil {
		t.Fatal(e)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	modes := map[string]int64{}
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		files[h.Name], e = io.ReadAll(tr)
		if e != nil {
			t.Fatal(e)
		}
		modes[h.Name] = h.Mode
	}
	return files, modes
}
func TestUniversalArchivePermissionsAndChecksum(t *testing.T) {
	app := archive(t, map[string][]byte{"bin/amd64/miair-plus": []byte("amd64 fixture"), "bin/arm64/miair-plus": []byte("arm64 fixture"), "runtime/amd64/bin/shairport-sync": []byte("#!/bin/sh\n"), "runtime/arm64/bin/nqptp": []byte("ELF"), "runtime/amd64/lib/libtest.so": []byte("library"), "runtime/amd64/share/alsa/alsa.conf": []byte("alsa config")})
	fpk := archive(t, map[string][]byte{"app.tgz": app, "manifest": []byte("platform=all\r\nchecksum=old\r\n"), "cmd/main": []byte("#!/bin/sh\r\nexit 0\r\n")})
	normalized, e := normalizeTar(fpk, false)
	if e != nil {
		t.Fatal(e)
	}
	files, modes := readArchive(t, normalized)
	if modes["cmd/main"] != 0755 || bytes.Contains(files["cmd/main"], []byte("\r")) {
		t.Fatal("startup script is not executable LF")
	}
	sum := fmt.Sprintf("%x", md5.Sum(files["app.tgz"]))
	if !strings.Contains(string(files["manifest"]), "checksum = "+sum) {
		t.Fatal("checksum not refreshed")
	}
	_, modes = readArchive(t, files["app.tgz"])
	if modes["runtime/amd64/bin/shairport-sync"] != 0755 || modes["runtime/arm64/bin/nqptp"] != 0755 || modes["runtime/amd64/lib/libtest.so"] != 0644 || modes["runtime/amd64/share/alsa/alsa.conf"] != 0644 {
		t.Fatal("invalid native runtime permissions")
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if modes["bin/"+arch+"/miair-plus"] != 0755 {
			t.Fatal("missing executable bit", arch)
		}
	}
}

func TestNormalizeSignedOuterModesPreservesBytes(t *testing.T) {
	origApp := []byte("exact-signed-app-tgz-bytes")
	origMain := []byte("#!/bin/sh\nexit 0\n")
	origSig := []byte(`{"signature":"abc"}`)
	fpk := archive(t, map[string][]byte{
		"app.tgz":                 origApp,
		"cmd/main":                origMain,
		"META-INF/signature.json": origSig,
	})
	fixed, err := normalizeSignedOuterModesBytes(fpk)
	if err != nil {
		t.Fatal(err)
	}
	files, modes := readArchive(t, fixed)
	if modes["cmd/main"] != 0755 || modes["app.tgz"] != 0644 || modes["META-INF/signature.json"] != 0644 {
		t.Fatalf("unexpected outer modes: %v", modes)
	}
	if !bytes.Equal(files["app.tgz"], origApp) || !bytes.Equal(files["cmd/main"], origMain) || !bytes.Equal(files["META-INF/signature.json"], origSig) {
		t.Fatal("signed file bytes were altered")
	}
}

func TestFnpackBuildArgsAndPlatforms(t *testing.T) {
	if got := fnpackBuildArgs("/tmp/stage", "", "", false); !reflect.DeepEqual(got, []string{"build", "--directory", "/tmp/stage"}) {
		t.Fatalf("default args mismatch: %v", got)
	}
	if got := fnpackBuildArgs("/tmp/stage", "dev.key", "dev.crt", false); !reflect.DeepEqual(got, []string{"build", "--directory", "/tmp/stage", "--key", "dev.key", "--cert", "dev.crt"}) {
		t.Fatalf("signed args mismatch: %v", got)
	}
	if got := fnpackBuildArgs("/tmp/stage", "dev.key", "dev.crt", true); !reflect.DeepEqual(got, []string{"build", "--directory", "/tmp/stage", "--nosign"}) {
		t.Fatalf("nosign args mismatch: %v", got)
	}
	platforms, err := parsePlatforms("x86, arm, x86")
	if err != nil || !reflect.DeepEqual(platforms, []string{"x86", "arm"}) {
		t.Fatalf("parsePlatforms failed: %v %v", platforms, err)
	}
	if _, err := parsePlatforms("mips"); err == nil {
		t.Fatal("expected unsupported platform error")
	}
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest")
	if err := os.WriteFile(manifest, []byte("appname=com.bearhero.miair-plus\r\nversion=2.0.9\r\nplatform=all\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	v, err := readManifestVersion(manifest)
	if err != nil || v != "2.0.9" {
		t.Fatalf("unexpected version: %q %v", v, err)
	}
	if err := updateManifestPlatform(manifest, "arm"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(manifest)
	if !strings.Contains(string(raw), "platform=arm") || bytes.Contains(raw, []byte("\r")) {
		t.Fatalf("manifest platform update failed: %q", string(raw))
	}
}

func TestVerifyRuntimeRejectsStaleBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "licenses"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "licenses", "shairport-sync.commit"), []byte("9229697db2fc30587510a428ae095b84da8b73bf\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "licenses", "nqptp.commit"), []byte(expectedNQPTPCommit+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "licenses", "build-airplay2.sh"), []byte("./configure --with-airplay-2 --with-mrp-relay\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntime(dir, "amd64"); err == nil || !strings.Contains(err.Error(), "shairport-sync commit") {
		t.Fatalf("expected stale shairport-sync commit error, got: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "licenses", "shairport-sync.commit"), []byte(expectedShairportSyncCommit+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "licenses", "build-airplay2.sh"), []byte("./configure --with-airplay-2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntime(dir, "amd64"); err == nil || !strings.Contains(err.Error(), "--with-mrp-relay") {
		t.Fatalf("expected missing --with-mrp-relay error, got: %v", err)
	}
}

func TestCopyRuntimeLibsDedup(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	sameBytes := []byte("ELF-shared-ffmpeg-codec-bytes")
	diffBytes := []byte("ELF-different-library-bytes")
	otherSame := []byte("ELF-shared-ffmpeg-codec-bytes")
	files := map[string][]byte{
		"libavcodec.so.62":        sameBytes,
		"libavcodec.so.62.28.100": sameBytes,
		"libavutil.so.60":         diffBytes,
		"libavutil.so.60.26.100":  []byte("ELF-distinct-patch-bytes"),
		"libother.so.1":           otherSame,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(src, name), content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyRuntimeLibsDedup(src, dst); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name()] = true
	}
	// Identical minor-version duplicate must be omitted.
	if got["libavcodec.so.62.28.100"] {
		t.Fatalf("expected identical versioned duplicate to be skipped, got %v", got)
	}
	// SONAME, non-identical versioned file, and unrelated library must all be preserved.
	for _, want := range []string{"libavcodec.so.62", "libavutil.so.60", "libavutil.so.60.26.100", "libother.so.1"} {
		if !got[want] {
			t.Fatalf("expected %s to be preserved, got %v", want, got)
		}
	}
}
