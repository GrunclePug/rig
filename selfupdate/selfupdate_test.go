package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestVersionParsingAndComparison(t *testing.T) {
	tests := []struct {
		in      string
		want    Version
		wantOK  bool
		wantStr string
	}{
		{"0.1.0", Version{0, 1, 0}, true, "0.1.0"},
		{"v1.2.3", Version{1, 2, 3}, true, "1.2.3"},
		{"  v10.20.30  ", Version{10, 20, 30}, true, "10.20.30"},
		{"dev", Version{}, false, ""},
		{"latest", Version{}, false, ""},
		{"1.2", Version{}, false, ""},
		{"1.2.3.4", Version{}, false, ""},
		{"vv1.2.3", Version{}, false, ""},
		{"1.2.3-rc1", Version{}, false, ""},
		{"+1.2.3", Version{}, false, ""},
		{"-1.2.3", Version{}, false, ""},
		{"1..3", Version{}, false, ""},
	}
	for _, tc := range tests {
		got, ok := ParseVersion(tc.in)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("ParseVersion(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			continue
		}
		if ok && got.String() != tc.wantStr {
			t.Errorf("Version(%v).String() = %q, want %q", got, got.String(), tc.wantStr)
		}
	}

	newerCases := []struct {
		have, want string
		expect     bool
	}{
		{"0.1.0", "0.2.0", true},
		{"0.1.9", "v0.2.0", true},
		{"0.2.0", "0.2.1", true},
		{"0.2.0", "1.0.0", true},
		{"0.2.0", "0.2.0", false},
		{"0.3.0", "0.2.0", false},
		{"dev", "0.2.0", false},
		{"0.1.0", "latest", false},
	}
	for _, tc := range newerCases {
		if got := IsNewer(tc.have, tc.want); got != tc.expect {
			t.Errorf("IsNewer(%q, %q) = %v, want %v", tc.have, tc.want, got, tc.expect)
		}
	}
}

func TestChecksums(t *testing.T) {
	good := shaHex("payload")
	upper := strings.ToUpper(good)

	tests := []struct {
		name    string
		sums    string
		asset   string
		want    string
		wantErr string
	}{
		{
			name:  "standard format",
			sums:  good + "  myapp\n" + strings.Repeat("0", 64) + "  other\n",
			asset: "myapp",
			want:  good,
		},
		{
			name:  "binary star prefix and uppercase hex",
			sums:  upper + " *myapp-linux-amd64\n",
			asset: "myapp-linux-amd64",
			want:  good,
		},
		{
			name:  "identical duplicate entries accepted",
			sums:  good + "  myapp\n" + upper + " *myapp\n",
			asset: "myapp",
			want:  good,
		},
		{
			name:    "conflicting duplicate entries rejected",
			sums:    good + "  myapp\n" + strings.Repeat("a", 64) + "  myapp\n",
			asset:   "myapp",
			wantErr: "conflicting",
		},
		{
			name:    "missing entry",
			sums:    good + "  other\n",
			asset:   "myapp",
			wantErr: "lists no myapp",
		},
		{
			name:    "invalid hex length",
			sums:    "abcd  myapp\n",
			asset:   "myapp",
			wantErr: "invalid sha256",
		},
		{
			name:    "non-hex chars",
			sums:    strings.Repeat("z", 64) + "  myapp\n",
			asset:   "myapp",
			wantErr: "invalid sha256",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseChecksum([]byte(tc.sums), tc.asset)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	if err := VerifySHA256([]byte("payload"), upper); err != nil {
		t.Fatalf("VerifySHA256 valid: %v", err)
	}
	if err := VerifySHA256([]byte("tampered"), good); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("VerifySHA256 tampered = %v, want ErrChecksumMismatch", err)
	}
	if err := VerifySHA256([]byte("payload"), "not-hex"); err == nil {
		t.Fatal("VerifySHA256 bad digest succeeded, want error")
	}
}

func newReleaseServer(t *testing.T, tag, assetName, sumsName, bin, sums string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	if sums == "" {
		sums = shaHex(bin) + "  " + assetName + "\n"
	}
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("GET /latest", func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		fmt.Fprintf(w, `{"tag_name": %q, "assets": [
			{"name": %q, "browser_download_url": "%s/bin"},
			{"name": %q, "browser_download_url": "%s/sums"}]}`, tag, assetName, srv.URL, sumsName, srv.URL)
	})
	mux.HandleFunc("GET /bin", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, bin) })
	mux.HandleFunc("GET /sums", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, sums) })
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestUpdateFlows(t *testing.T) {
	ctx := context.Background()

	t.Run("atomic update through symlink", func(t *testing.T) {
		srv := newReleaseServer(t, "v0.2.0", "demo", "sha256sums.txt", "new-binary", "", nil)
		dir := t.TempDir()
		realBin := filepath.Join(dir, "demo.real")
		linkBin := filepath.Join(dir, "demo")
		if err := os.WriteFile(realBin, []byte("old-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realBin, linkBin); err != nil {
			t.Fatal(err)
		}

		u, err := New(Config{
			ReleaseURL:    srv.URL + "/latest",
			AssetName:     "demo",
			ChecksumsName: "sha256sums.txt",
			AllowHTTP:     true,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := u.Update(ctx, "0.1.0", linkBin)
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if !res.Updated || res.Latest.String() != "0.2.0" || res.TargetPath != realBin || res.SHA256 != shaHex("new-binary") {
			t.Fatalf("unexpected Result: %+v", res)
		}
		got, err := os.ReadFile(realBin)
		if err != nil || string(got) != "new-binary" {
			t.Fatalf("real binary = %q err=%v", got, err)
		}
		// Symlink itself must remain intact.
		if _, err := os.Readlink(linkBin); err != nil {
			t.Fatalf("symlink was overwritten: %v", err)
		}
	})

	t.Run("up to date leaves binary unchanged", func(t *testing.T) {
		srv := newReleaseServer(t, "v0.2.0", "demo", "SHA256SUMS", "new-binary", "", nil)
		binPath := filepath.Join(t.TempDir(), "demo")
		if err := os.WriteFile(binPath, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		u, err := New(Config{ReleaseURL: srv.URL + "/latest", AssetName: "demo", AllowHTTP: true})
		if err != nil {
			t.Fatal(err)
		}
		res, err := u.Update(ctx, "0.2.0", binPath)
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if res.Updated {
			t.Fatalf("expected Updated=false, got %+v", res)
		}
		if got, _ := os.ReadFile(binPath); string(got) != "old" {
			t.Fatalf("binary modified when up to date: %q", got)
		}
	})

	t.Run("dev build fails before network and Check reports CurrentValid false", func(t *testing.T) {
		var hits atomic.Int32
		srv := newReleaseServer(t, "v0.2.0", "demo", "SHA256SUMS", "new", "", &hits)
		binPath := filepath.Join(t.TempDir(), "demo")
		_ = os.WriteFile(binPath, []byte("old"), 0o755)
		u, err := New(Config{ReleaseURL: srv.URL + "/latest", AssetName: "demo", AllowHTTP: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Update(ctx, "dev", binPath); !errors.Is(err, ErrNotRelease) {
			t.Fatalf("Update(dev) = %v, want ErrNotRelease", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("Update(dev) hit network %d times, want 0", hits.Load())
		}
		chk, err := u.Check(ctx, "dev")
		if err != nil {
			t.Fatalf("Check(dev): %v", err)
		}
		if chk.CurrentValid || chk.UpdateAvailable || chk.Latest.String() != "0.2.0" {
			t.Fatalf("unexpected CheckResult for dev: %+v", chk)
		}
	})

	t.Run("ValidateTarget rejects package-managed binary before network", func(t *testing.T) {
		var hits atomic.Int32
		srv := newReleaseServer(t, "v0.2.0", "demo", "SHA256SUMS", "new", "", &hits)
		u, err := New(Config{
			ReleaseURL: srv.URL + "/latest",
			AssetName:  "demo",
			AllowHTTP:  true,
			ValidateTarget: func(path string) (string, error) {
				if path == "/usr/bin/demo" {
					return "", errors.New("package-managed binary")
				}
				return path, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Update(ctx, "0.1.0", "/usr/bin/demo"); err == nil || !strings.Contains(err.Error(), "package-managed") {
			t.Fatalf("err = %v, want package-managed rejection", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("ValidateTarget failure still hit network %d times", hits.Load())
		}
	})

	t.Run("custom Install hook receives verified bytes and hash", func(t *testing.T) {
		srv := newReleaseServer(t, "v0.2.0", "demo", "SHA256SUMS", "verified-bin", "", nil)
		binPath := filepath.Join(t.TempDir(), "demo")
		_ = os.WriteFile(binPath, []byte("old"), 0o755)

		var gotTarget, gotHash string
		var gotBytes []byte
		u, err := New(Config{
			ReleaseURL: srv.URL + "/latest",
			AssetName:  "demo",
			AllowHTTP:  true,
			Install: func(_ context.Context, target string, data []byte, sum string) error {
				gotTarget = target
				gotBytes = append([]byte(nil), data...)
				gotHash = sum
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Update(ctx, "0.1.0", binPath); err != nil {
			t.Fatalf("Update: %v", err)
		}
		if gotTarget != binPath || string(gotBytes) != "verified-bin" || gotHash != shaHex("verified-bin") {
			t.Fatalf("Install received target=%q bytes=%q hash=%q", gotTarget, gotBytes, gotHash)
		}
		// Replace re-verifies sha256Hex before calling Install.
		if err := u.Replace(ctx, binPath, []byte("tampered"), gotHash); !errors.Is(err, ErrChecksumMismatch) {
			t.Fatalf("Replace(tampered) = %v, want ErrChecksumMismatch", err)
		}
	})

	t.Run("bad checksum leaves old binary intact", func(t *testing.T) {
		srv := newReleaseServer(t, "v0.2.0", "demo", "SHA256SUMS", "new", strings.Repeat("a", 64)+"  demo\n", nil)
		binPath := filepath.Join(t.TempDir(), "demo")
		_ = os.WriteFile(binPath, []byte("old"), 0o755)
		u, err := New(Config{ReleaseURL: srv.URL + "/latest", AssetName: "demo", AllowHTTP: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Update(ctx, "0.1.0", binPath); !errors.Is(err, ErrChecksumMismatch) {
			t.Fatalf("Update bad checksum = %v, want ErrChecksumMismatch", err)
		}
		if got, _ := os.ReadFile(binPath); string(got) != "old" {
			t.Fatalf("old binary changed after checksum failure: %q", got)
		}
	})

	t.Run("unexpected release tag fails", func(t *testing.T) {
		srv := newReleaseServer(t, "nightly", "demo", "SHA256SUMS", "new", "", nil)
		u, err := New(Config{ReleaseURL: srv.URL + "/latest", AssetName: "demo", AllowHTTP: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Latest(ctx); err == nil || !strings.Contains(err.Error(), "unexpected tag") {
			t.Fatalf("Latest(nightly) = %v, want unexpected tag error", err)
		}
	})
}

func TestHTTPSHardeningAndLimits(t *testing.T) {
	ctx := context.Background()

	// New refuses http:// when AllowHTTP is false.
	if _, err := New(Config{ReleaseURL: "http://example.com/latest", AssetName: "demo"}); err == nil || !strings.Contains(err.Error(), "non-HTTPS") {
		t.Fatalf("New(http) = %v, want non-HTTPS error", err)
	}
	if _, err := New(Config{ReleaseURL: GitHubLatestURL("owner", "repo")}); err == nil {
		t.Fatal("New without AssetName succeeded, want error")
	}

	t.Run("refuses HTTPS to HTTP redirect", func(t *testing.T) {
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "plain")
		}))
		defer plain.Close()

		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/latest", http.StatusFound)
		}))
		defer tlsSrv.Close()

		u, err := New(Config{
			ReleaseURL: tlsSrv.URL + "/latest",
			AssetName:  "demo",
			HTTPClient: tlsSrv.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Latest(ctx); err == nil || !strings.Contains(err.Error(), "non-HTTPS") {
			t.Fatalf("HTTPS->HTTP redirect = %v, want non-HTTPS refusal", err)
		}
	})

	t.Run("refuses HTTP asset URL from HTTPS release", func(t *testing.T) {
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "bin")
		}))
		defer plain.Close()

		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"tag_name":"v0.2.0","assets":[
				{"name":"SHA256SUMS","browser_download_url":"%s/sums"},
				{"name":"demo","browser_download_url":"%s/bin"}]}`, plain.URL, plain.URL)
		}))
		defer tlsSrv.Close()

		u, err := New(Config{
			ReleaseURL: tlsSrv.URL + "/latest",
			AssetName:  "demo",
			HTTPClient: tlsSrv.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		rel, err := u.Latest(ctx)
		if err != nil {
			t.Fatalf("Latest: %v", err)
		}
		if _, _, err := u.Download(ctx, rel); err == nil || !strings.Contains(err.Error(), "non-HTTPS") {
			t.Fatalf("HTTP asset download = %v, want non-HTTPS refusal", err)
		}
	})

	t.Run("rejects response exceeding MaxBytes", func(t *testing.T) {
		srv := newReleaseServer(t, "v0.2.0", "demo", "SHA256SUMS", "1234567890", "", nil)
		u, err := New(Config{
			ReleaseURL: srv.URL + "/latest",
			AssetName:  "demo",
			AllowHTTP:  true,
			MaxBytes:   4,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.Latest(ctx); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("oversized response = %v, want exceeds error", err)
		}
	})

	t.Run("valid HTTPS end-to-end update", func(t *testing.T) {
		mux := http.NewServeMux()
		var tlsSrv *httptest.Server
		bin := "https-new-binary"
		mux.HandleFunc("GET /latest", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"tag_name":"v0.2.0","assets":[
				{"name":"SHA256SUMS","browser_download_url":"%s/sums"},
				{"name":"demo","browser_download_url":"%s/bin"}]}`, tlsSrv.URL, tlsSrv.URL)
		})
		mux.HandleFunc("GET /sums", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "%s  demo\n", shaHex(bin))
		})
		mux.HandleFunc("GET /bin", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, bin)
		})
		tlsSrv = httptest.NewTLSServer(mux)
		defer tlsSrv.Close()

		binPath := filepath.Join(t.TempDir(), "demo")
		_ = os.WriteFile(binPath, []byte("old"), 0o755)
		u, err := New(Config{
			ReleaseURL: tlsSrv.URL + "/latest",
			AssetName:  "demo",
			HTTPClient: NewHTTPClient(tlsSrv.Client().Transport, false),
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := u.Update(ctx, "0.1.0", binPath)
		if err != nil || !res.Updated {
			t.Fatalf("HTTPS Update = (%+v, %v)", res, err)
		}
		if got, _ := os.ReadFile(binPath); string(got) != bin {
			t.Fatalf("binary = %q, want %q", got, bin)
		}
	})
}

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// TestRateLimited gets a release past the API's request limit.
func TestRateLimited(t *testing.T) {
	const binary = "new binary"
	for _, tt := range []struct {
		name, api, location string
		apiStatus           int
		wantErr             string
	}{
		{"forbidden", GitHubLatestURL("o", "app"), "https://github.com/o/app/releases/tag/v1.2.3", http.StatusForbidden, ""},
		{"too many", GitHubLatestURL("o", "app"), "https://github.com/o/app/releases/tag/v1.2.3", http.StatusTooManyRequests, ""},
		{"no release", GitHubLatestURL("o", "app"), "https://github.com/o/app/releases", http.StatusForbidden, "403"},
		{"odd tag", GitHubLatestURL("o", "app"), "https://github.com/o/app/releases/tag/nightly", http.StatusForbidden, "403"},
		{"not found", GitHubLatestURL("o", "app"), "https://github.com/o/app/releases/tag/v1.2.3", http.StatusNotFound, "404"},
		{"not GitHub's", "https://example.com/latest", "https://github.com/o/app/releases/tag/v1.2.3", http.StatusForbidden, "403"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			answer := func(r *http.Request) *http.Response {
				status, body, header := http.StatusNotFound, "", http.Header{}
				switch r.URL.String() {
				case tt.api:
					status = tt.apiStatus
				case "https://github.com/o/app/releases/latest":
					status = http.StatusFound
					header.Set("Location", tt.location)
				case "https://github.com/o/app/releases/download/v1.2.3/app":
					status, body = http.StatusOK, binary
				case "https://github.com/o/app/releases/download/v1.2.3/SHA256SUMS":
					status, body = http.StatusOK, shaHex(binary)+"  app\n"
				}
				return &http.Response{StatusCode: status, Status: fmt.Sprint(status, " ", http.StatusText(status)),
					Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}
			}
			u, err := New(Config{ReleaseURL: tt.api, AssetName: "app", HTTPClient: &http.Client{Transport: roundTrip(answer)}})
			if err != nil {
				t.Fatal(err)
			}
			rel, err := u.Latest(t.Context())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got %v, %v", rel, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, _, err := u.Download(t.Context(), rel); err != nil || string(got) != binary {
				t.Errorf("got %q, %v", got, err)
			}
			// A program with several assets asks for the others too.
			if url, err := rel.AssetURL("other"); err != nil || url != "https://github.com/o/app/releases/download/v1.2.3/other" {
				t.Errorf("got %q, %v", url, err)
			}
		})
	}
}
