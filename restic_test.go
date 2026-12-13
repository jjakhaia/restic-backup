package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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
}
