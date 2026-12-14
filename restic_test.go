package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestClient(h http.HandlerFunc) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h(rec, r)
			resp := rec.Result()
			resp.Request = r
			return resp, nil
		}),
	}
}

func TestParseResticVersion(t *testing.T) {
	for _, tc := range []struct {
		out        string
		major, min int
		ok         bool
	}{
		{"restic 0.17.3 compiled with go1.23.4 on linux/amd64", 0, 17, true},
		{"restic 0.14.0 compiled with go1.19.8 on linux/amd64", 0, 14, true},
		{"restic 1.0.0-dev compiled with go1.24 on linux/amd64", 1, 0, true},
		{"restic 0.18 compiled on linux/amd64", 0, 18, true},
		{"restic 0.17-rc1", 0, 17, true},
		{"something else", 0, 0, false},
		{"restic bad.version", 0, 0, false},
	} {
		maj, min, ok := parseResticVersion(tc.out)
		if ok != tc.ok || maj != tc.major || min != tc.min {
			t.Errorf("parseResticVersion(%q) = (%d, %d, %v), want (%d, %d, %v)",
				tc.out, maj, min, ok, tc.major, tc.min, tc.ok)
		}
	}
}

func TestLatestResticTag(t *testing.T) {
	t.Run("redirect_success", func(t *testing.T) {
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("method = %s, want HEAD", r.Method)
			}
			if got := r.Header.Get("User-Agent"); got != "restic-backup" {
				t.Errorf("User-Agent = %q", got)
			}
			w.Header().Set("Location", "https://github.com/restic/restic/releases/tag/v0.18.0")
			w.WriteHeader(http.StatusFound)
		})

		tag, err := latestResticTagFromRedirect(context.Background(), client, "https://github.com/restic/restic/releases/latest")
		if err != nil {
			t.Fatal(err)
		}
		if tag != "v0.18.0" {
			t.Errorf("tag = %q, want v0.18.0", tag)
		}
	})

	t.Run("redirect_errors", func(t *testing.T) {
		noRedir := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		if _, err := latestResticTagFromRedirect(context.Background(), noRedir, "https://github.com/restic/restic/releases/latest"); err == nil {
			t.Error("expected error when no redirect returned")
		}

		badLoc := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://github.com/restic/restic")
			w.WriteHeader(http.StatusFound)
		})
		if _, err := latestResticTagFromRedirect(context.Background(), badLoc, "https://github.com/restic/restic/releases/latest"); err == nil {
			t.Error("expected error for unexpected redirect location")
		}
	})

	t.Run("api_success_and_errors", func(t *testing.T) {
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/ok":
				_, _ = w.Write([]byte(`{"tag_name":"v0.18.1"}`))
			case "/empty":
				_, _ = w.Write([]byte(`{"tag_name":""}`))
			case "/badjson":
				_, _ = w.Write([]byte(`{not json`))
			default:
				w.WriteHeader(http.StatusForbidden)
			}
		})

		tag, err := latestResticTagFromAPI(context.Background(), client, "https://example.test/ok")
		if err != nil || tag != "v0.18.1" {
			t.Fatalf("ok: tag=%q err=%v", tag, err)
		}
		for _, p := range []string{"/empty", "/badjson", "/forbidden"} {
			if _, err := latestResticTagFromAPI(context.Background(), client, "https://example.test"+p); err == nil {
				t.Errorf("expected error for %s", p)
			}
		}
	})

	t.Run("api_headers_with_github_token", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "test-token")
		var gotUA, gotAccept, gotAuth string
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			gotUA = r.Header.Get("User-Agent")
			gotAccept = r.Header.Get("Accept")
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"tag_name":"v0.18.2"}`))
		})

		tag, err := latestResticTagFromAPI(context.Background(), client, resticLatestAPI)
		if err != nil {
			t.Fatal(err)
		}
		if tag != "v0.18.2" {
			t.Errorf("tag = %q", tag)
		}
		if gotUA != "restic-backup" || gotAccept != "application/vnd.github+json" || gotAuth != "Bearer test-token" {
			t.Errorf("headers ua=%q accept=%q auth=%q", gotUA, gotAccept, gotAuth)
		}
	})
}

func TestDownloadSizeLimit(t *testing.T) {
	client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("0123456789"))
	})

	data, err := downloadWithClientLimit(context.Background(), client, "https://example.test/bin", 10)
	if err != nil || string(data) != "0123456789" {
		t.Fatalf("within limit: data=%q err=%v", data, err)
	}

	if _, err := downloadWithClientLimit(context.Background(), client, "https://example.test/bin", 9); err == nil {
		t.Error("expected error when response exceeds size limit")
	}
	if _, err := downloadWithClientLimit(context.Background(), client, "http://example.test/bin", 10); err == nil {
		t.Error("expected error for non-HTTPS URL")
	}
}

func TestValidateResticTagAndRedirects(t *testing.T) {
	for _, valid := range []string{"v0.17.0", "v0.18.1", "v1.0.0"} {
		if got, err := validateResticTag(valid); err != nil || got != valid {
			t.Errorf("validateResticTag(%q) = (%q, %v)", valid, got, err)
		}
	}
	for _, invalid := range []string{"0.18.0", "v0.16.4", "v0.18.0-rc1", "../v0.18.0", "v0.18.0/extra", ""} {
		if _, err := validateResticTag(invalid); err == nil {
			t.Errorf("expected validateResticTag(%q) to fail", invalid)
		}
	}

	// Redirect to non-GitHub host, http://, wrong repo, or invalid tag must fail.
	for _, loc := range []string{
		"http://github.com/restic/restic/releases/tag/v0.18.0",
		"https://evil.example/restic/restic/releases/tag/v0.18.0",
		"https://github.com/evil/restic/releases/tag/v0.18.0",
		"https://github.com/restic/restic/releases/tag/v0.16.0",
		"https://github.com/restic/restic/releases/tag/v0.18.0/../../bad",
	} {
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusFound)
		})
		if _, err := latestResticTagFromRedirect(context.Background(), client, resticLatestPage); err == nil {
			t.Errorf("expected redirect location %q to be rejected", loc)
		}
	}

	// API returning invalid/traversal/downgrade tag_name must fail.
	for _, payload := range []string{`{"tag_name":"v0.16.4"}`, `{"tag_name":"../v0.18.0"}`, `{"tag_name":"v0.18.0-rc1"}`} {
		client := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(payload))
		})
		if _, err := latestResticTagFromAPI(context.Background(), client, "https://example.test/api"); err == nil {
			t.Errorf("expected API payload %s to be rejected", payload)
		}
	}

	// checkHTTPSRedirect rejects http:// downgrade and strips Authorization off api.github.com.
	httpReq, _ := http.NewRequest(http.MethodGet, "http://objects.githubusercontent.com/file", nil)
	if err := checkHTTPSRedirect(httpReq, []*http.Request{{}}); err == nil {
		t.Error("expected checkHTTPSRedirect to reject http:// redirect")
	}

	httpsReq, _ := http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/file", nil)
	httpsReq.Header.Set("Authorization", "Bearer secret")
	if err := checkHTTPSRedirect(httpsReq, []*http.Request{{}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := httpsReq.Header.Get("Authorization"); got != "" {
		t.Errorf("expected Authorization header stripped on non-API host, got %q", got)
	}

	apiReq := &http.Request{URL: &url.URL{Scheme: "https", Host: "api.github.com"}, Header: http.Header{"Authorization": {"Bearer keep"}}}
	if err := checkHTTPSRedirect(apiReq, []*http.Request{{}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := apiReq.Header.Get("Authorization"); got != "Bearer keep" {
		t.Errorf("expected Authorization kept for api.github.com, got %q", got)
	}
}

func TestVerifySHA256Hex(t *testing.T) {
	data := []byte("restic-binary")
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])

	if err := verifySHA256Hex(data, hexSum, "restic"); err != nil {
		t.Errorf("lowercase hex failed: %v", err)
	}
	if err := verifySHA256Hex(data, strings.ToUpper(hexSum), "restic"); err != nil {
		t.Errorf("uppercase hex failed: %v", err)
	}
	if err := verifySHA256Hex(data, "abcd", "restic"); err == nil {
		t.Error("expected wrong-length hex to fail")
	}
	if err := verifySHA256Hex(data, "zzzz", "restic"); err == nil {
		t.Error("expected invalid hex to fail")
	}
	if err := verifySHA256Hex([]byte("tampered"), hexSum, "restic"); err == nil {
		t.Error("expected mismatch to fail")
	}
}

func exportPublicKeyArmored(t *testing.T, entity *openpgp.Entity) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := entity.Serialize(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func exportPublicKeyBinary(t *testing.T, entity *openpgp.Entity) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := entity.Serialize(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestEmbeddedResticReleaseKey(t *testing.T) {
	keyring, err := parseOpenPGPKeyRing(resticReleasePublicKey)
	if err != nil {
		t.Fatalf("parseOpenPGPKeyRing(resticReleasePublicKey) failed: %v", err)
	}
	if len(keyring) != 1 {
		t.Fatalf("len(keyring) = %d, want 1", len(keyring))
	}
	gotFP := hex.EncodeToString(keyring[0].PrimaryKey.Fingerprint)
	if gotFP != resticReleaseKeyFingerprint {
		t.Errorf("embedded key fingerprint = %s, want %s", gotFP, resticReleaseKeyFingerprint)
	}
}

func TestVerifyPGPSignature(t *testing.T) {
	trusted, err := openpgp.NewEntity("Test Signer", "", "test@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := openpgp.NewEntity("Other Signer", "", "other@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}

	armoredKey := exportPublicKeyArmored(t, trusted)
	binaryKey := exportPublicKeyBinary(t, trusted)
	untrustedKey := exportPublicKeyArmored(t, untrusted)

	armoredRing, err := parseOpenPGPKeyRing(armoredKey)
	if err != nil {
		t.Fatalf("parse armored keyring: %v", err)
	}
	binaryRing, err := parseOpenPGPKeyRing(binaryKey)
	if err != nil {
		t.Fatalf("parse binary keyring: %v", err)
	}
	untrustedRing, err := parseOpenPGPKeyRing(untrustedKey)
	if err != nil {
		t.Fatalf("parse untrusted keyring: %v", err)
	}

	sums := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  restic_0.18.1_linux_amd64.bz2\n")
	var sigBuf bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&sigBuf, trusted, bytes.NewReader(sums), nil); err != nil {
		t.Fatal(err)
	}
	sig := sigBuf.Bytes()

	if err := verifyPGPSignature(armoredRing, sums, sig); err != nil {
		t.Errorf("verifyPGPSignature(armored) failed: %v", err)
	}
	if err := verifyPGPSignature(binaryRing, sums, sig); err != nil {
		t.Errorf("verifyPGPSignature(binary) failed: %v", err)
	}

	tamperedSums := append([]byte(nil), sums...)
	tamperedSums[0] = 'f'
	if err := verifyPGPSignature(armoredRing, tamperedSums, sig); err == nil {
		t.Error("expected tampered SHA256SUMS to fail signature verification")
	}

	tamperedSig := bytes.Replace(sig, []byte("A"), []byte("B"), 1)
	if bytes.Equal(tamperedSig, sig) {
		tamperedSig = bytes.Replace(sig, []byte("B"), []byte("C"), 1)
	}
	if err := verifyPGPSignature(armoredRing, sums, tamperedSig); err == nil {
		t.Error("expected tampered signature to fail verification")
	}

	if err := verifyPGPSignature(untrustedRing, sums, sig); err == nil {
		t.Error("expected untrusted keyring to fail signature verification")
	}
}

func TestLoadKeyringFileSecurity(t *testing.T) {
	entity, err := openpgp.NewEntity("Keyring Owner", "", "owner@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	armoredKey := exportPublicKeyArmored(t, entity)
	binaryKey := exportPublicKeyBinary(t, entity)

	dir := t.TempDir()
	euid := os.Geteuid()

	armoredPath := filepath.Join(dir, "key.asc")
	if err := os.WriteFile(armoredPath, armoredKey, 0o644); err != nil {
		t.Fatal(err)
	}
	if ring, err := loadKeyringFile(armoredPath, euid); err != nil || len(ring) != 1 {
		t.Errorf("loadKeyringFile(armored 0644) = (%d keys, %v), want 1 key", len(ring), err)
	}

	binaryPath := filepath.Join(dir, "key.gpg")
	if err := os.WriteFile(binaryPath, binaryKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if ring, err := loadKeyringFile(binaryPath, euid); err != nil || len(ring) != 1 {
		t.Errorf("loadKeyringFile(binary 0600) = (%d keys, %v), want 1 key", len(ring), err)
	}

	// Symlink keyring rejected.
	symPath := filepath.Join(dir, "key-link.gpg")
	if err := os.Symlink(binaryPath, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKeyringFile(symPath, euid); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("expected symlink error, got %v", err)
	}

	// Group-writable keyring rejected.
	writableKey := filepath.Join(dir, "writable.gpg")
	if err := os.WriteFile(writableKey, binaryKey, 0o664); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(writableKey, 0o664)
	if _, err := loadKeyringFile(writableKey, euid); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable keyring error, got %v", err)
	}

	// Keyring in group/world-writable directory rejected.
	writableDir := filepath.Join(dir, "writabledir")
	if err := os.Mkdir(writableDir, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(writableDir, 0o777)
	inWritable := filepath.Join(writableDir, "key.gpg")
	if err := os.WriteFile(inWritable, binaryKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKeyringFile(inWritable, euid); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("expected writable directory error, got %v", err)
	}

	// Non-root owner rejected when euid == 0.
	if euid != 0 {
		if _, err := loadKeyringFile(binaryPath, 0); err == nil || !strings.Contains(err.Error(), "owned by root") {
			t.Errorf("expected root ownership error for euid 0, got %v", err)
		}
	}

	// Invalid keyring content rejected.
	badKey := filepath.Join(dir, "bad.gpg")
	if err := os.WriteFile(badKey, []byte("not a valid pgp keyring"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKeyringFile(badKey, euid); err == nil {
		t.Error("expected invalid keyring content to fail")
	}
}
