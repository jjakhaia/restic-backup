package main

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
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
)

var httpClient = &http.Client{Timeout: 5 * time.Minute}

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

	fmt.Println("==> Looking up latest restic release on GitHub")
	tag, err := latestResticTag(ctx)
	if err != nil {
		return err
	}
	version := strings.TrimPrefix(tag, "v")
	asset := fmt.Sprintf("restic_%s_linux_%s.bz2", version, runtime.GOARCH)
	base := resticReleaseURL + "/" + tag

	fmt.Printf("==> Downloading %s\n", asset)
	compressed, err := download(ctx, base+"/"+asset)
	if err != nil {
		return err
	}
	sums, err := download(ctx, base+"/SHA256SUMS")
	if err != nil {
		return err
	}

	fmt.Println("==> Verifying SHA256 checksum")
	if err := verifySHA256(compressed, sums, asset); err != nil {
		return err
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
	const marker = "/releases/tag/"
	idx := strings.Index(loc, marker)
	if idx < 0 {
		return "", fmt.Errorf("HEAD %s: unexpected redirect location %q", pageURL, loc)
	}
	tag := loc[idx+len(marker):]
	if q := strings.IndexAny(tag, "?#/"); q >= 0 {
		tag = tag[:q]
	}
	if tag == "" {
		return "", errors.New("could not determine latest restic version from redirect")
	}
	return tag, nil
}

func latestResticTagFromAPI(ctx context.Context, client *http.Client, apiURL string) (string, error) {
	body, err := downloadWithClient(ctx, client, apiURL)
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
	return release.TagName, nil
}

func download(ctx context.Context, url string) ([]byte, error) {
	return downloadWithClient(ctx, httpClient, url)
}

func downloadWithClient(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	return downloadWithClientLimit(ctx, client, url, maxDownloadBytes)
}

func downloadWithClientLimit(ctx context.Context, client *http.Client, url string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "restic-backup")
	if strings.HasPrefix(url, "https://api.github.com/") {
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
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("GET %s: response exceeds %d bytes", url, maxBytes)
	}
	return data, nil
}

// verifySHA256 checks data against the line for name in a SHA256SUMS file.
func verifySHA256(data, sums []byte, name string) error {
	scanner := bufio.NewScanner(bytes.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			sum := sha256.Sum256(data)
			if !strings.EqualFold(hex.EncodeToString(sum[:]), fields[0]) {
				return fmt.Errorf("checksum mismatch for %s", name)
			}
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return fmt.Errorf("%s not found in SHA256SUMS", name)
}
