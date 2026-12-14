package main

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	resticPath       = "/usr/local/bin/restic"
	resticLatestAPI  = "https://api.github.com/repos/restic/restic/releases/latest"
	resticLatestPage = "https://github.com/restic/restic/releases/latest"
	resticReleaseURL = "https://github.com/restic/restic/releases/download"
	minResticMinor   = 17
	maxDownloadBytes = 100 << 20 // 100 MiB
	maxMetadataBytes = 1 << 20   // 1 MiB
)

var (
	resticTagRe = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	httpClient  = &http.Client{
		Timeout:       5 * time.Minute,
		CheckRedirect: checkHTTPSRedirect,
	}
)

func checkHTTPSRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing non-HTTPS redirect to %s", req.URL)
	}
	if req.URL.Host != "api.github.com" {
		req.Header.Del("Authorization")
	}
	return nil
}

// installRestic downloads the latest restic release from GitHub, checks it
// against SHA256SUMS and installs it. It does nothing if restic >= 0.17 is
// already in PATH.
func installRestic(ctx context.Context) error {
	if path, err := exec.LookPath("restic"); err == nil {
		out, err := exec.CommandContext(ctx, path, "version").Output()
		if err == nil {
			verStr := strings.TrimSpace(string(out))
			if major, minor, ok := parseResticVersion(verStr); ok && (major > 0 || minor >= minResticMinor) {
				fmt.Printf("==> restic already installed: %s\n", verStr)
				return nil
			}
			fmt.Printf("==> Found older restic at %s (%s); installing latest to %s\n", path, verStr, resticPath)
		}
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("automatic restic install only supports linux, not %s", runtime.GOOS)
	}

	pinnedVer := strings.TrimSpace(os.Getenv("RESTIC_VERSION"))
	pinnedSHA := strings.TrimSpace(os.Getenv("RESTIC_SHA256"))
	gpgKeyring := strings.TrimSpace(os.Getenv("RESTIC_GPG_KEYRING"))
	if pinnedSHA != "" && pinnedVer == "" {
		return errors.New("RESTIC_SHA256 requires RESTIC_VERSION to be set")
	}

	var tag string
	var err error
	if pinnedVer != "" {
		if !strings.HasPrefix(pinnedVer, "v") {
			pinnedVer = "v" + pinnedVer
		}
		tag, err = validateResticTag(pinnedVer)
		if err != nil {
			return fmt.Errorf("invalid RESTIC_VERSION: %w", err)
		}
		fmt.Printf("==> Using pinned restic release %s\n", tag)
	} else {
		fmt.Println("==> Looking up latest restic release on GitHub")
		tag, err = latestResticTag(ctx)
		if err != nil {
			return err
		}
	}
	version := strings.TrimPrefix(tag, "v")
	asset := fmt.Sprintf("restic_%s_linux_%s.bz2", version, runtime.GOARCH)
	base := resticReleaseURL + "/" + tag

	fmt.Printf("==> Downloading %s\n", asset)
	compressed, err := download(ctx, base+"/"+asset)
	if err != nil {
		return err
	}

	if pinnedSHA != "" {
		fmt.Println("==> Verifying pinned SHA256 checksum")
		if err := verifySHA256Hex(compressed, pinnedSHA, asset); err != nil {
			return err
		}
	} else {
		sums, err := downloadWithClientLimit(ctx, httpClient, base+"/SHA256SUMS", maxMetadataBytes)
		if err != nil {
			return err
		}
		if gpgKeyring != "" {
			fmt.Println("==> Verifying SHA256SUMS GPG signature")
			sig, err := downloadWithClientLimit(ctx, httpClient, base+"/SHA256SUMS.asc", maxMetadataBytes)
			if err != nil {
				return err
			}
			if err := verifyGPGSignature(ctx, gpgKeyring, sums, sig); err != nil {
				return err
			}
		} else {
			fmt.Fprintln(os.Stderr, "WARNING: SHA256SUMS is not cryptographically authenticated; set RESTIC_SHA256 or RESTIC_GPG_KEYRING to pin or verify the release")
		}
		fmt.Println("==> Verifying SHA256 checksum")
		if err := verifySHA256(compressed, sums, asset); err != nil {
			return err
		}
	}

	bin, err := io.ReadAll(io.LimitReader(bzip2.NewReader(bytes.NewReader(compressed)), maxDownloadBytes+1))
	if err != nil {
		return fmt.Errorf("decompressing %s: %w", asset, err)
	}
	if len(bin) > maxDownloadBytes {
		return fmt.Errorf("decompressed %s exceeds %d bytes", asset, maxDownloadBytes)
	}
	if _, err := installFile(resticPath, bin, 0o755); err != nil {
		return err
	}

	out, err := exec.CommandContext(ctx, resticPath, "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("installed %s failed verification: %w (%s)", resticPath, err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("==> Installed: %s\n", strings.TrimSpace(string(out)))
	return nil
}

// parseResticVersion extracts the major and minor version from `restic version` output.
func parseResticVersion(out string) (major, minor int, ok bool) {
	idx := strings.Index(out, "restic ")
	if idx < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(out[idx+len("restic "):])
	if len(fields) == 0 {
		return 0, 0, false
	}
	ver := strings.TrimPrefix(fields[0], "v")
	parts := strings.SplitN(ver, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	minorStr := parts[1]
	end := 0
	for end < len(minorStr) && minorStr[end] >= '0' && minorStr[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, 0, false
	}
	min, err := strconv.Atoi(minorStr[:end])
	if err != nil {
		return 0, 0, false
	}
	return maj, min, true
}

func validateResticTag(tag string) (string, error) {
	if !resticTagRe.MatchString(tag) {
		return "", fmt.Errorf("unexpected restic release tag %q", tag)
	}
	major, minor, ok := parseResticVersion("restic " + tag)
	if !ok || (major == 0 && minor < minResticMinor) {
		return "", fmt.Errorf("restic release %q is below minimum supported version 0.%d", tag, minResticMinor)
	}
	return tag, nil
}

func latestResticTag(ctx context.Context) (string, error) {
	if tag, err := latestResticTagFromRedirect(ctx, httpClient, resticLatestPage); err == nil {
		return tag, nil
	}
	return latestResticTagFromAPI(ctx, httpClient, resticLatestAPI)
}

func latestResticTagFromRedirect(ctx context.Context, client *http.Client, pageURL string) (string, error) {
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, pageURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "restic-backup")

	resp, err := noRedirect.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return "", fmt.Errorf("HEAD %s: expected redirect, got %s", pageURL, resp.Status)
	}
	loc := resp.Header.Get("Location")
	u, err := req.URL.Parse(loc)
	if err != nil {
		return "", fmt.Errorf("HEAD %s: invalid redirect location %q: %w", pageURL, loc, err)
	}
	const prefix = "/restic/restic/releases/tag/"
	if u.Scheme != "https" || u.Host != "github.com" || !strings.HasPrefix(u.Path, prefix) {
		return "", fmt.Errorf("HEAD %s: unexpected redirect location %q", pageURL, loc)
	}
	tag := strings.TrimPrefix(u.Path, prefix)
	return validateResticTag(tag)
}

func latestResticTagFromAPI(ctx context.Context, client *http.Client, apiURL string) (string, error) {
	body, err := downloadWithClientLimit(ctx, client, apiURL, maxMetadataBytes)
	if err != nil {
		return "", fmt.Errorf("%w (GitHub API rate limit?)", err)
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(body, &release); err != nil {
		return "", err
	}
	if release.TagName == "" {
		return "", errors.New("could not determine latest restic version")
	}
	return validateResticTag(release.TagName)
}

func download(ctx context.Context, rawURL string) ([]byte, error) {
	return downloadWithClient(ctx, httpClient, rawURL)
}

func downloadWithClient(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	return downloadWithClientLimit(ctx, client, rawURL, maxDownloadBytes)
}

func downloadWithClientLimit(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("refusing non-HTTPS URL %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "restic-backup")
	if u.Host == "api.github.com" {
		req.Header.Set("Accept", "application/vnd.github+json")
		if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("GET %s: response exceeds %d bytes", rawURL, maxBytes)
	}
	return data, nil
}

func verifySHA256Hex(data []byte, expectedHex, name string) error {
	want, err := hex.DecodeString(strings.TrimSpace(expectedHex))
	if err != nil || len(want) != sha256.Size {
		return fmt.Errorf("invalid SHA256 checksum for %s", name)
	}
	sum := sha256.Sum256(data)
	if subtle.ConstantTimeCompare(sum[:], want) != 1 {
		return fmt.Errorf("checksum mismatch for %s", name)
	}
	return nil
}

func verifyGPGSignature(ctx context.Context, keyringPath string, sums, sig []byte) error {
	gpgvPath, err := exec.LookPath("gpgv")
	if err != nil {
		return fmt.Errorf("RESTIC_GPG_KEYRING requires gpgv in PATH: %w", err)
	}
	tmpDir, err := os.MkdirTemp("", "restic-gpg-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	sumsPath := filepath.Join(tmpDir, "SHA256SUMS")
	sigPath := filepath.Join(tmpDir, "SHA256SUMS.asc")
	if err := os.WriteFile(sumsPath, sums, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(sigPath, sig, 0o600); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, gpgvPath, "--keyring", keyringPath, "--", sigPath, sumsPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("GPG signature verification failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// verifySHA256 checks data against the line for name in a SHA256SUMS file.
func verifySHA256(data, sums []byte, name string) error {
	scanner := bufio.NewScanner(bytes.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return verifySHA256Hex(data, fields[0], name)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%s not found in SHA256SUMS", name)
}
