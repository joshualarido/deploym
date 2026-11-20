package update

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestAssetName(t *testing.T) {
	if got := AssetName("windows", "amd64"); got != "scarlet_windows_amd64.exe" {
		t.Fatal(got)
	}
	if got := AssetName("darwin", "arm64"); got != "scarlet_darwin_arm64" {
		t.Fatal(got)
	}
}

func TestVerify(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.WriteFile(bin, []byte("hello"), 0o644)
	sum := sha256.Sum256([]byte("hello"))
	sums := filepath.Join(dir, "sums")
	os.WriteFile(sums, []byte("deadbeef  scarlet_linux_amd64\n"+hex.EncodeToString(sum[:])+"  scarlet_darwin_arm64\n"), 0o644)

	if err := verify(bin, sums, "scarlet_darwin_arm64"); err != nil {
		t.Fatalf("good checksum rejected: %v", err)
	}
	if err := verify(bin, sums, "scarlet_linux_amd64"); err == nil {
		t.Fatal("bad checksum accepted")
	}
	if err := verify(bin, sums, "scarlet_windows_amd64.exe"); err == nil {
		t.Fatal("missing checksum accepted")
	}
}

func TestReplace(t *testing.T) {
	dir := t.TempDir()
	exe, next := filepath.Join(dir, "scarlet"), filepath.Join(dir, "next")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(next, []byte("new"), 0o755)
	if err := replace(exe, next); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("exe = %q", b)
	}
}
