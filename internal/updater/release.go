package updater

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/vulnesis/belai/internal/version"
	"github.com/vulnesis/belai/internal/vulnetixcli"
)

// ReleaseKey is the raw Ed25519 public key, in base64, that signs every
// Vulnesis release's checksums.txt into checksums.txt.sig. It is the same key
// Keleustes pins. No setting or environment variable replaces it; it is a
// variable only so an end-to-end test can build a Belai (-ldflags -X) that
// trusts its own releases.
var ReleaseKey = "Xo9QjUnzvYeW1ifTmxORoEjP+koOJc3NSd0gXGGk0W4="

const (
	maxSums  = 256 << 10
	maxAsset = 4 << 30
)

// url is one asset of one tag; never latest/download, which could mix two
// releases.
func (u *Updater) url(c Component, v vulnetixcli.Version, asset string) string {
	return strings.TrimRight(u.Releases[c], "/") + "/" + v.String() + "/" + asset
}

// get opens a URL; found is false for a 404.
func (u *Updater) get(ctx context.Context, url string) (body io.ReadCloser, found bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, errors.New("bad URL")
	}
	req.Header.Set("User-Agent", version.UserAgent())
	// The context bounds each request: a client timeout that suits a checksum
	// file would cut off a large download.
	client := &http.Client{}
	if u.HTTP != nil {
		*client = *u.HTTP
		client.Timeout = 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, errors.New("the release server is unreachable")
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp.Body, true, nil
	case http.StatusNotFound:
		_ = resp.Body.Close()
		return nil, false, nil
	}
	_ = resp.Body.Close()
	return nil, false, fmt.Errorf("the release server answered HTTP %d", resp.StatusCode)
}

func (u *Updater) small(ctx context.Context, url string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, lookup)
	defer cancel()
	body, found, err := u.get(ctx, url)
	if err != nil || !found {
		return nil, false, err
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, maxSums+1))
	if err != nil {
		return nil, false, errors.New("the download broke off")
	}
	if len(b) > maxSums {
		return nil, false, errors.New("the file is too large")
	}
	return b, true, nil
}

var shaRE = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// parseSums maps each asset of a checksums.txt to its sha256.
func parseSums(b []byte) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && shaRE.MatchString(f[0]) {
			out[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return out
}

// checksums are v's as published, signed or not: only to recognise an
// installed binary.
func (u *Updater) checksums(ctx context.Context, c Component, v vulnetixcli.Version) (map[string]string, bool, error) {
	b, found, err := u.small(ctx, u.url(c, v, "checksums.txt"))
	return parseSums(b), found, err
}

// signedChecksums are v's, refused unless the release key signed them.
func (u *Updater) signedChecksums(ctx context.Context, c Component, v vulnetixcli.Version) (map[string]string, error) {
	b, found, err := u.small(ctx, u.url(c, v, "checksums.txt"))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%s %s has no checksums.txt", c.Label(), Plain(v))
	}
	sig, found, err := u.small(ctx, u.url(c, v, "checksums.txt.sig"))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%s %s is not signed, so it is not installed automatically", c.Label(), Plain(v))
	}
	if err := verify(b, string(sig), u.Key); err != nil {
		return nil, err
	}
	return parseSums(b), nil
}

func verify(sums []byte, sig64, key64 string) error {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key64))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("the release key is not an Ed25519 key")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("checksums.txt.sig is not a signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(key), sums, sig) {
		return errors.New("checksums.txt does not match its signature")
	}
	return nil
}

// fromRelease downloads, checks and swaps in the asset i is, at version to. It
// returns the asset's sha256.
func (u *Updater) fromRelease(ctx context.Context, i Installed, to vulnetixcli.Version) (string, error) {
	sums, err := u.signedChecksums(ctx, i.Component, to)
	if err != nil {
		return "", err
	}
	want := sums[i.asset]
	if want == "" {
		return "", fmt.Errorf("%s %s has no %s", i.Component.Label(), Plain(to), i.asset)
	}
	dctx, cancel := context.WithTimeout(ctx, install)
	defer cancel()
	staged, got, err := u.stage(dctx, u.url(i.Component, to, i.asset), i.Path)
	if staged != "" {
		defer os.Remove(staged) // gone already once it became the binary
	}
	if err != nil {
		return "", err
	}
	if got != want {
		return "", errors.New("checksum mismatch: " + i.asset + " was not installed")
	}
	// The signature covers names and hashes, not the version: the binary
	// itself says which release it is.
	is, err := u.VersionOf(ctx, staged)
	if err != nil {
		return "", fmt.Errorf("the downloaded release failed its check: %w", err)
	}
	if is.Compare(to) != 0 {
		return "", fmt.Errorf("the release published as %s is really %s", Plain(to), Plain(is))
	}
	return got, replace(staged, i.Path)
}

// stage downloads url beside dest (same file system, so the rename is atomic;
// same extension, so Windows runs it) and returns the file and its sha256.
func (u *Updater) stage(ctx context.Context, url, dest string) (string, string, error) {
	body, found, err := u.get(ctx, url)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", errors.New("the release asset is missing")
	}
	defer body.Close()
	stem, ext := splitExe(dest)
	tmp, err := os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(stem)+".new-*"+ext)
	if err != nil {
		return "", "", errors.New("the download could not be written")
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(body, maxAsset+1))
	if err == nil && n > maxAsset {
		err = errors.New("too large")
	}
	if err == nil && runtime.GOOS != "windows" {
		err = tmp.Chmod(0o755)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return tmp.Name(), "", errors.New("the download did not finish")
	}
	return tmp.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

func splitExe(p string) (stem, ext string) {
	if s, ok := strings.CutSuffix(p, ".exe"); ok {
		return s, ".exe"
	}
	return p, ""
}

// PrevPath is where the replaced binary is kept (belai.prev).
func PrevPath(dest string) string {
	stem, ext := splitExe(dest)
	return stem + ".prev" + ext
}

// replace puts staged in dest's place and keeps the old file at PrevPath. On
// failure dest is as it was.
func replace(staged, dest string) error {
	prev := PrevPath(dest)
	keep := errors.New("the current binary could not be kept as " + filepath.Base(prev))
	swap := errors.New("the new binary could not be moved into place")
	if runtime.GOOS == "windows" {
		// A running exe cannot be overwritten or deleted, only renamed. An old
		// backup that still runs is moved aside as well.
		if os.Remove(prev) != nil {
			if _, err := os.Lstat(prev); err == nil && os.Rename(prev, staged+".old") != nil {
				return keep
			}
		}
		if os.Rename(dest, prev) != nil {
			return keep
		}
		if os.Rename(staged, dest) != nil {
			_ = os.Rename(prev, dest)
			return swap
		}
		return nil
	}
	// dest never goes missing: the backup is a second link, or a copy where
	// links are refused, then one rename replaces it.
	tmp := staged + ".keep"
	defer os.Remove(tmp)
	if os.Link(dest, tmp) != nil && copyFile(dest, tmp) != nil {
		return keep
	}
	if os.Rename(tmp, prev) != nil {
		return keep
	}
	if os.Rename(staged, dest) != nil {
		return swap
	}
	return nil
}

func copyFile(from, to string) error {
	src, err := os.Open(from) // nosec GOSEC-G304 -- the downloaded release in belai's own temp dir
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755) // nosec GOSEC-G304 -- the updater's own lock and staged binary paths
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	return err
}

// writable reports whether this user can add files to dir.
func writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".belai-write-*")
	if err != nil {
		return false
	}
	_ = f.Close()
	return os.Remove(f.Name()) == nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p) // nosec GOSEC-G304 -- the downloaded release in belai's own temp dir
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
