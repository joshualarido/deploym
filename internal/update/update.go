// Package update replaces the running scarlet binary with the newest GitHub
// release, downloaded through `gh` (so it works while the repo is private).
package update

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"scarlet/internal/gh"
)

// Repo is where releases are published.
const Repo = "Artefak-Works/scarlet-cli"

// AssetName is the release file for a platform, as built by scripts/build-release.sh.
func AssetName(goos, goarch string) string {
	name := "scarlet_" + goos + "_" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// Result describes what Run did.
type Result struct {
	From, To string
	Updated  bool
}

// Run updates the binary at os.Executable() to the latest release unless
// current already matches it.
func Run(current string) (Result, error) {
	res := Result{From: current}
	if current == "dev" || current == "" {
		return res, errors.New("this scarlet was built from source; update it with `git pull && go install .` in the scarlet-cli repo")
	}
	tag, err := gh.LatestRelease(Repo)
	if err != nil {
		if strings.Contains(err.Error(), "release not found") {
			return res, errors.New("no releases published yet (tag one with `git tag v0.1.0 && git push origin v0.1.0`)")
		}
		return res, err
	}
	res.To = tag
	if tag == current {
		return res, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return res, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return res, err
	}
	dir := filepath.Dir(exe)
	Cleanup()

	// Download next to the binary so the final rename stays on one filesystem.
	asset := AssetName(runtime.GOOS, runtime.GOARCH)
	tmp := filepath.Join(dir, ".scarlet-update-"+tag)
	sums := tmp + ".sums"
	defer os.Remove(tmp)
	defer os.Remove(sums)
	if err := gh.DownloadAsset(Repo, tag, asset, tmp); err != nil {
		return res, fmt.Errorf("download %s: %w", asset, err)
	}
	if err := gh.DownloadAsset(Repo, tag, "checksums.txt", sums); err != nil {
		return res, fmt.Errorf("download checksums: %w", err)
	}
	if err := verify(tmp, sums, asset); err != nil {
		return res, err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return res, err
	}
	if err := replace(exe, tmp); err != nil {
		return res, fmt.Errorf("replace %s: %w", exe, err)
	}
	res.Updated = true
	return res, nil
}

// replace swaps exe for next. Windows won't overwrite a running .exe but does
// allow renaming it, so the old one is moved aside and removed on a later run.
func replace(exe, next string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(next, exe)
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := os.Rename(next, exe); err != nil {
		_ = os.Rename(old, exe) // put the working binary back
		return err
	}
	return nil
}

// Cleanup removes the binary a previous Windows update left behind.
func Cleanup() {
	if runtime.GOOS != "windows" {
		return
	}
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

func verify(file, sumsFile, asset string) error {
	want, err := lookupSum(sumsFile, asset)
	if err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("checksum mismatch for %s, not installing it", asset)
	}
	return nil
}

func lookupSum(sumsFile, asset string) (string, error) {
	f, err := os.Open(sumsFile)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("no checksum listed for %s", asset)
}
