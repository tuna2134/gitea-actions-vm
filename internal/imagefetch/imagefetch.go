// Package imagefetch downloads cloud images that are managed by URL.
//
// Files are cached in a controller-local directory and named from a hash of
// the URL, so repeated VM creations do not download the image again.  A
// download is written to a temporary file and renamed only after it is
// complete, which prevents a partial image from being used by QEMU.
package imagefetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// DefaultMaxBytes is a guard against accidentally downloading a huge file.
const DefaultMaxBytes int64 = 20 << 30 // 20 GiB

// Fetcher downloads images into Dir.
type Fetcher struct {
	Dir      string
	MaxBytes int64
	Client   *http.Client
}

// New returns a fetcher with a conservative HTTP client.
func New(dir string) *Fetcher {
	return &Fetcher{
		Dir:      dir,
		MaxBytes: DefaultMaxBytes,
		Client: &http.Client{
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				ResponseHeaderTimeout: 30 * time.Second,
				TLSHandshakeTimeout:   15 * time.Second,
			},
		},
	}
}

// Download fetches rawURL and returns the local cached path.  An existing
// cache file for the same URL is reused.
func (f *Fetcher) Download(ctx context.Context, rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("invalid image URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("image URL must use http or https")
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("image URL has no host")
	}
	if f.Dir == "" {
		return "", fmt.Errorf("image cache directory is not configured")
	}
	if err := os.MkdirAll(f.Dir, 0o755); err != nil {
		return "", fmt.Errorf("creating image cache: %w", err)
	}

	sum := sha256.Sum256([]byte(parsed.String()))
	base := path.Base(parsed.Path)
	if base == "." || base == "/" || base == "" {
		base = "cloud-image.qcow2"
	}
	base = sanitize(base)
	target := filepath.Join(f.Dir, hex.EncodeToString(sum[:8])+"-"+base)
	if info, err := os.Stat(target); err == nil && info.Size() > 0 {
		return target, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "gitea-actions-vm/image-fetch")
	client := f.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("downloading image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading image: HTTP %s", resp.Status)
	}
	maxBytes := f.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if resp.ContentLength > maxBytes {
		return "", fmt.Errorf("image is larger than the %d byte limit", maxBytes)
	}

	tmp, err := os.CreateTemp(f.Dir, ".image-*.part")
	if err != nil {
		return "", fmt.Errorf("creating temporary image: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	written, copyErr := io.Copy(tmp, io.LimitReader(resp.Body, maxBytes+1))
	if copyErr == nil && written > maxBytes {
		copyErr = fmt.Errorf("image is larger than the %d byte limit", maxBytes)
	}
	if copyErr == nil && written == 0 {
		copyErr = fmt.Errorf("downloaded image is empty")
	}
	if copyErr == nil {
		copyErr = tmp.Sync()
	}
	if closeErr := tmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return "", fmt.Errorf("downloading image: %w", copyErr)
	}
	// QEMU (usually libvirt-qemu) must be able to read the base image.
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return "", fmt.Errorf("storing image: %w", err)
	}
	return target, nil
}

func sanitize(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		out = "cloud-image.qcow2"
	}
	return out
}
