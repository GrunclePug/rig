// Package selfupdate implements GitHub release lookup, strict MAJOR.MINOR.PATCH
// semver comparison, SHA-256 manifest verification, and atomic binary
// replacement for standalone Go CLIs.
package selfupdate

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/grunclepug/rig/atomicfile"
)

// DefaultMaxBytes caps downloaded release metadata, checksum manifests, and
// binary payloads when Config.MaxBytes is unset.
const DefaultMaxBytes int64 = 64 << 20

var (
	// ErrNotRelease is returned when a build's version string (such as "dev")
	// is not a MAJOR.MINOR.PATCH release version.
	ErrNotRelease = errors.New("not a release semver")
	// ErrChecksumMismatch is returned when a downloaded binary's SHA-256 digest
	// does not match the release checksum manifest.
	ErrChecksumMismatch = errors.New("sha256 checksum mismatch")
)

// GitHubLatestURL returns the GitHub API endpoint for the latest release of
// owner/repo.
func GitHubLatestURL(owner, repo string) string {
	return fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", owner, repo)
}

// Version is a parsed MAJOR.MINOR.PATCH release version.
type Version [3]int

// ParseVersion parses a strict MAJOR.MINOR.PATCH string, tolerating optional
// surrounding whitespace and a single leading "v".
func ParseVersion(s string) (Version, bool) {
	var v Version
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		if p == "" {
			return Version{}, false
		}
		for j := range len(p) {
			if p[j] < '0' || p[j] > '9' {
				return Version{}, false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return Version{}, false
		}
		v[i] = n
	}
	return v, true
}

// String formats v as "MAJOR.MINOR.PATCH".
func (v Version) String() string {
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

// Compare returns -1 if v < other, 0 if v == other, and +1 if v > other.
func (v Version) Compare(other Version) int {
	for i := range v {
		if c := cmp.Compare(v[i], other[i]); c != 0 {
			return c
		}
	}
	return 0
}

// IsNewer reports whether candidate is a strictly newer valid semver than
// current. Non-semver versions (such as "dev") return false.
func IsNewer(current, candidate string) bool {
	have, ok1 := ParseVersion(current)
	want, ok2 := ParseVersion(candidate)
	return ok1 && ok2 && want.Compare(have) > 0
}

// IsSHA256Hex reports whether s is a 64-character lowercase hexadecimal SHA-256
// digest.
func IsSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ParseChecksum locates assetName's SHA-256 digest in sha256sum-formatted
// manifest bytes and returns the normalized lowercase hex digest.
func ParseChecksum(sums []byte, assetName string) (string, error) {
	var found string
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		if strings.TrimPrefix(f[1], "*") != assetName {
			continue
		}
		digest := strings.ToLower(f[0])
		if !IsSHA256Hex(digest) {
			return "", fmt.Errorf("selfupdate: invalid sha256 digest for %s", assetName)
		}
		if found != "" && found != digest {
			return "", fmt.Errorf("selfupdate: conflicting checksums for %s", assetName)
		}
		found = digest
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("selfupdate: read checksum manifest: %w", err)
	}
	if found == "" {
		return "", fmt.Errorf("selfupdate: checksum manifest lists no %s", assetName)
	}
	return found, nil
}

// VerifySHA256 checks that data's SHA-256 digest equals wantHex.
func VerifySHA256(data []byte, wantHex string) error {
	want := strings.ToLower(wantHex)
	if !IsSHA256Hex(want) {
		return fmt.Errorf("selfupdate: invalid sha256 digest %q", wantHex)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != want {
		return fmt.Errorf("selfupdate: %w: got %s, want %s", ErrChecksumMismatch, got, want)
	}
	return nil
}

// Release is the subset of a GitHub release JSON payload used for updates.
type Release struct {
	TagName string  `json:"tag_name"`
	Assets  []Asset `json:"assets"`

	// downloads is where the assets of a release that lists none are.
	downloads string
}

// Asset is a single file attached to a GitHub release.
type Asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// Version parses r.TagName as a release semver.
func (r Release) Version() (Version, bool) {
	return ParseVersion(r.TagName)
}

// AssetURL returns the download URL of the named release asset.
func (r Release) AssetURL(name string) (string, error) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a.URL, nil
		}
	}
	if r.downloads != "" {
		return r.downloads + name, nil
	}
	return "", fmt.Errorf("selfupdate: release %s has no asset %s", r.TagName, name)
}

// NewHTTPClient builds an *http.Client that gives up after 30 seconds without
// data (when transport is nil), with a redirect policy capped at 10 redirects that
// refuses non-HTTPS redirect targets unless allowHTTP is true.
func NewHTTPClient(transport http.RoundTripper, allowHTTP bool) *http.Client {
	if transport == nil {
		transport = GiveUpStalled(http.DefaultTransport, 30*time.Second)
	}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: redirectPolicy(allowHTTP),
	}
}

func redirectPolicy(allowHTTP bool) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !allowHTTP && req.URL.Scheme != "https" {
			return fmt.Errorf("refusing redirect to non-HTTPS URL %s", req.URL)
		}
		return nil
	}
}

// Config configures an Updater.
type Config struct {
	// ReleaseURL is the GitHub latest-release API endpoint.
	ReleaseURL string
	// AssetName is the binary asset name to fetch and verify (for example
	// "myapp" or "myapp-linux-amd64").
	AssetName string
	// ChecksumsName is the SHA-256 manifest asset name (for example
	// "SHA256SUMS" or "sha256sums.txt"). Defaults to "SHA256SUMS".
	ChecksumsName string
	// UserAgent is sent as the HTTP User-Agent header. Defaults to "rig-selfupdate".
	UserAgent string
	// MaxBytes caps each HTTP response body. Defaults to DefaultMaxBytes (64 MiB).
	MaxBytes int64
	// HTTPClient overrides the default HTTP client (for tests). If its
	// CheckRedirect is nil, a shallow copy installs the HTTPS redirect policy.
	HTTPClient *http.Client
	// AllowHTTP permits http:// URLs and redirects (intended for local
	// httptest servers). By default, only https:// is allowed.
	AllowHTTP bool
	// ValidateTarget optionally validates and resolves the target binary path
	// before any network download or replacement (for example, refusing
	// package-managed /usr/bin/<app> binaries). Defaults to filepath.EvalSymlinks.
	ValidateTarget func(path string) (string, error)
	// Install optionally replaces the default atomicfile.Write(target, binary, 0755)
	// step (for example, delegating root-owned installs through sudo or exec-system).
	Install func(ctx context.Context, targetPath string, binary []byte, sha256Hex string) error
}

// Updater checks GitHub releases, downloads and verifies binaries, and replaces
// the target executable atomically.
type Updater struct {
	cfg    Config
	client *http.Client
}

// CheckResult describes the outcome of comparing a running version against the
// latest GitHub release.
type CheckResult struct {
	Current         Version
	CurrentValid    bool
	Latest          Version
	Tag             string
	UpdateAvailable bool
	Release         *Release
}

// Result describes the outcome of Updater.Update.
type Result struct {
	Current    Version
	Latest     Version
	Updated    bool
	TargetPath string
	SHA256     string
}

// New validates cfg and returns an Updater.
func New(cfg Config) (*Updater, error) {
	if cfg.ReleaseURL == "" {
		return nil, errors.New("selfupdate: ReleaseURL is required")
	}
	u, err := url.Parse(cfg.ReleaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("selfupdate: invalid ReleaseURL %q", cfg.ReleaseURL)
	}
	if !cfg.AllowHTTP && u.Scheme != "https" {
		return nil, fmt.Errorf("selfupdate: refusing non-HTTPS URL %s", cfg.ReleaseURL)
	}
	if cfg.AssetName == "" {
		return nil, errors.New("selfupdate: AssetName is required")
	}
	if cfg.ChecksumsName == "" {
		cfg.ChecksumsName = "SHA256SUMS"
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "rig-selfupdate"
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxBytes
	}

	var client *http.Client
	if cfg.HTTPClient == nil {
		client = NewHTTPClient(nil, cfg.AllowHTTP)
	} else {
		copied := *cfg.HTTPClient
		if copied.CheckRedirect == nil {
			copied.CheckRedirect = redirectPolicy(cfg.AllowHTTP)
		}
		client = &copied
	}

	return &Updater{cfg: cfg, client: client}, nil
}

// Latest fetches and validates the latest GitHub release metadata. GitHub's API
// takes 60 anonymous requests an hour from an address; past that, the release
// comes from the website instead, and lists no assets: [Release.AssetURL] then
// knows where they would be.
func (u *Updater) Latest(ctx context.Context) (*Release, error) {
	data, err := u.fetch(ctx, u.cfg.ReleaseURL)
	var status *statusError
	if errors.As(err, &status) && (status.code == http.StatusForbidden || status.code == http.StatusTooManyRequests) {
		if rel, webErr := u.latestFromWebsite(ctx); webErr == nil {
			return rel, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("selfupdate: fetch release: %w", err)
	}
	var rel Release
	if err := json.Unmarshal(data, &rel); err != nil {
		return nil, fmt.Errorf("selfupdate: decode release: %w", err)
	}
	if _, ok := rel.Version(); !ok {
		return nil, fmt.Errorf("selfupdate: latest release has unexpected tag %q", rel.TagName)
	}
	return &rel, nil
}

// latestFromWebsite reads the latest release's tag off the website's redirect
// to it.
func (u *Updater) latestFromWebsite(ctx context.Context) (*Release, error) {
	repo, api := strings.CutPrefix(u.cfg.ReleaseURL, "https://api.github.com/repos/")
	repo, latest := strings.CutSuffix(repo, "/releases/latest")
	if !api || !latest || strings.Count(repo, "/") != 1 {
		return nil, fmt.Errorf("%s is not GitHub's", u.cfg.ReleaseURL)
	}
	releases := "https://github.com/" + repo + "/releases/"
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, releases+"latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", u.cfg.UserAgent)
	client := *u.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	_, tag, ok := strings.Cut(resp.Header.Get("Location"), "/releases/tag/")
	rel := &Release{TagName: tag, downloads: releases + "download/" + tag + "/"}
	if _, valid := rel.Version(); !ok || !valid {
		return nil, fmt.Errorf("%slatest: %s to %q", releases, resp.Status, resp.Header.Get("Location"))
	}
	return rel, nil
}

// Check fetches the latest release and compares it against currentVersion.
// If currentVersion is not a release semver (such as "dev"), CurrentValid and
// UpdateAvailable are false while Latest and Release are still populated.
func (u *Updater) Check(ctx context.Context, currentVersion string) (*CheckResult, error) {
	rel, err := u.Latest(ctx)
	if err != nil {
		return nil, err
	}
	latest, _ := rel.Version()
	cur, ok := ParseVersion(currentVersion)
	return &CheckResult{
		Current:         cur,
		CurrentValid:    ok,
		Latest:          latest,
		Tag:             rel.TagName,
		UpdateAvailable: ok && latest.Compare(cur) > 0,
		Release:         rel,
	}, nil
}

// Download fetches the checksum manifest and binary asset for rel, verifies
// the binary's SHA-256 digest, and returns the verified bytes and lowercase
// hex digest.
func (u *Updater) Download(ctx context.Context, rel *Release) ([]byte, string, error) {
	if rel == nil {
		return nil, "", errors.New("selfupdate: nil release")
	}
	sumsURL, err := rel.AssetURL(u.cfg.ChecksumsName)
	if err != nil {
		return nil, "", err
	}
	binURL, err := rel.AssetURL(u.cfg.AssetName)
	if err != nil {
		return nil, "", err
	}
	sumsData, err := u.fetch(ctx, sumsURL)
	if err != nil {
		return nil, "", fmt.Errorf("selfupdate: download %s: %w", u.cfg.ChecksumsName, err)
	}
	wantSum, err := ParseChecksum(sumsData, u.cfg.AssetName)
	if err != nil {
		return nil, "", err
	}
	binData, err := u.fetch(ctx, binURL)
	if err != nil {
		return nil, "", fmt.Errorf("selfupdate: download %s: %w", u.cfg.AssetName, err)
	}
	if err := VerifySHA256(binData, wantSum); err != nil {
		return nil, "", err
	}
	return binData, wantSum, nil
}

// Replace validates targetPath (via Config.ValidateTarget or
// filepath.EvalSymlinks), re-verifies sha256Hex when non-empty, and installs
// binary using Config.Install or atomicfile.Write(..., 0755).
func (u *Updater) Replace(ctx context.Context, targetPath string, binary []byte, sha256Hex string) error {
	resolved, err := u.resolveTarget(targetPath)
	if err != nil {
		return err
	}
	return u.installResolved(ctx, resolved, binary, sha256Hex)
}

// Update performs an end-to-end self-update: validates currentVersion and
// targetPath, checks the latest release, and when a newer version is available,
// downloads, verifies, and atomically replaces targetPath.
func (u *Updater) Update(ctx context.Context, currentVersion, targetPath string) (*Result, error) {
	if _, ok := ParseVersion(currentVersion); !ok {
		return nil, fmt.Errorf("selfupdate: version %q: %w", currentVersion, ErrNotRelease)
	}
	resolved, err := u.resolveTarget(targetPath)
	if err != nil {
		return nil, err
	}
	chk, err := u.Check(ctx, currentVersion)
	if err != nil {
		return nil, err
	}
	if !chk.UpdateAvailable {
		return &Result{
			Current:    chk.Current,
			Latest:     chk.Latest,
			Updated:    false,
			TargetPath: resolved,
		}, nil
	}
	bin, sum, err := u.Download(ctx, chk.Release)
	if err != nil {
		return nil, err
	}
	if err := u.installResolved(ctx, resolved, bin, sum); err != nil {
		return nil, err
	}
	return &Result{
		Current:    chk.Current,
		Latest:     chk.Latest,
		Updated:    true,
		TargetPath: resolved,
		SHA256:     sum,
	}, nil
}

func (u *Updater) resolveTarget(targetPath string) (string, error) {
	if u.cfg.ValidateTarget != nil {
		resolved, err := u.cfg.ValidateTarget(targetPath)
		if err != nil {
			return "", err
		}
		if resolved == "" {
			return "", errors.New("selfupdate: target path resolved to empty string")
		}
		return resolved, nil
	}
	if targetPath == "" {
		return "", errors.New("selfupdate: target path is empty")
	}
	resolved, err := filepath.EvalSymlinks(targetPath)
	if err != nil {
		return "", fmt.Errorf("selfupdate: resolve target %q: %w", targetPath, err)
	}
	return resolved, nil
}

func (u *Updater) installResolved(ctx context.Context, resolvedPath string, binary []byte, sha256Hex string) error {
	if sha256Hex != "" {
		if err := VerifySHA256(binary, sha256Hex); err != nil {
			return err
		}
		sha256Hex = strings.ToLower(sha256Hex)
	}
	if u.cfg.Install != nil {
		return u.cfg.Install(ctx, resolvedPath, binary, sha256Hex)
	}
	return atomicfile.Write(resolvedPath, binary, 0o755)
}

func (u *Updater) fetch(ctx context.Context, rawURL string) ([]byte, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid URL %q", rawURL)
	}
	if !u.cfg.AllowHTTP && parsed.Scheme != "https" {
		return nil, fmt.Errorf("refusing non-HTTPS URL %s", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", u.cfg.UserAgent)
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{url: rawURL, code: resp.StatusCode, status: resp.Status}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, u.cfg.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > u.cfg.MaxBytes {
		return nil, fmt.Errorf("%s: response exceeds %d bytes", rawURL, u.cfg.MaxBytes)
	}
	return data, nil
}

// statusError is an answer other than 200.
type statusError struct {
	url, status string
	code        int
}

func (e *statusError) Error() string { return e.url + ": " + e.status }
