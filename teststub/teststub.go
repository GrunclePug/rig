// Package teststub provides a fake-PATH executable stub harness for sandboxed
// go test suites.
package teststub

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Env manages a temporary directory of fake executables, a state directory, and
// an invocation log file for a single test.
type Env struct {
	t        testing.TB
	BinDir   string // directory containing generated executable stubs
	StateDir string // scratch directory for stub state files
	LogPath  string // file receiving lines from WriteLogged / WriteExit / PassThroughLogged
	origPATH string
}

// New creates a sandboxed stub environment backed by t.TempDir(). It does not
// modify the process PATH until PrependPATH or IsolatePATH is called, so
// parallel tests can also use PATH() with per-command cmd.Env slices.
func New(t testing.TB) *Env {
	t.Helper()
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	stateDir := filepath.Join(base, "state")
	for _, dir := range []string{binDir, stateDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("teststub: mkdir %s: %v", dir, err)
		}
	}
	return &Env{
		t:        t,
		BinDir:   binDir,
		StateDir: stateDir,
		LogPath:  filepath.Join(stateDir, "calls.log"),
		origPATH: os.Getenv("PATH"),
	}
}

// PATH returns BinDir prepended to base using os.PathListSeparator.
func (e *Env) PATH(base string) string {
	if base == "" {
		return e.BinDir
	}
	return e.BinDir + string(os.PathListSeparator) + base
}

// PrependPATH prepends BinDir to the test process PATH via t.Setenv.
func (e *Env) PrependPATH() {
	e.t.Helper()
	e.t.Setenv("PATH", e.PATH(os.Getenv("PATH")))
}

// IsolatePATH sets the test process PATH strictly to BinDir via t.Setenv so
// host executables cannot leak into tests unless explicitly added via
// PassThrough or PassThroughLogged.
func (e *Env) IsolatePATH() {
	e.t.Helper()
	e.t.Setenv("PATH", e.BinDir)
}

// Write creates an executable stub named name in BinDir. If body does not begin
// with "#!", a "#!/bin/sh" shebang is prepended. Returns the stub's full path.
func (e *Env) Write(name, body string) string {
	e.t.Helper()
	e.checkName(name)
	if !strings.HasPrefix(body, "#!") {
		body = "#!/bin/sh\n" + body
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	p := filepath.Join(e.BinDir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		e.t.Fatalf("teststub: write stub %s: %v", name, err)
	}
	return p
}

// WriteLogged creates a POSIX /bin/sh stub that appends "<name> <args>" (or
// "<name>" when called without arguments) to LogPath before running body.
// The log path is embedded directly in the script so logging still works when
// a caller overrides or scrubs cmd.Env.
func (e *Env) WriteLogged(name, body string) string {
	e.t.Helper()
	e.checkName(name)
	if strings.HasPrefix(body, "#!") {
		e.t.Fatalf("teststub: WriteLogged(%q): body must not include a shebang", name)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	writeLogSnippet(&b, name, e.LogPath)
	if body != "" {
		b.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			b.WriteByte('\n')
		}
	}
	return e.Write(name, b.String())
}

// WriteExit creates a logged stub that prints stdout to stdout (if non-empty),
// stderr to stderr (if non-empty), and exits with code.
func (e *Env) WriteExit(name string, code int, stdout, stderr string) string {
	e.t.Helper()
	var b strings.Builder
	if stdout != "" {
		fmt.Fprintf(&b, "printf '%%s' %s\n", shellQuote(stdout))
	}
	if stderr != "" {
		fmt.Fprintf(&b, "printf '%%s' %s >&2\n", shellQuote(stderr))
	}
	fmt.Fprintf(&b, "exit %s\n", strconv.Itoa(code))
	return e.WriteLogged(name, b.String())
}

// PassThrough creates a stub in BinDir that execs the real binary resolved from
// the PATH captured when New was called, allowing selective host binaries (such
// as git) inside an IsolatePATH test.
func (e *Env) PassThrough(name string) string {
	e.t.Helper()
	e.checkName(name)
	realPath, err := lookPathIn(name, e.origPATH, e.BinDir)
	if err != nil {
		e.t.Fatalf("teststub: PassThrough(%q): %v", name, err)
	}
	return e.Write(name, fmt.Sprintf("exec %s \"$@\"", shellQuote(realPath)))
}

// PassThroughLogged is like PassThrough, but also records each invocation in
// LogPath before execing the real binary.
func (e *Env) PassThroughLogged(name string) string {
	e.t.Helper()
	e.checkName(name)
	realPath, err := lookPathIn(name, e.origPATH, e.BinDir)
	if err != nil {
		e.t.Fatalf("teststub: PassThroughLogged(%q): %v", name, err)
	}
	return e.WriteLogged(name, fmt.Sprintf("exec %s \"$@\"", shellQuote(realPath)))
}

// WriteFile writes content to rel inside StateDir (creating parent directories
// as needed) and returns its absolute path.
func (e *Env) WriteFile(rel, content string) string {
	e.t.Helper()
	if !filepath.IsLocal(rel) || filepath.Clean(rel) == "." {
		e.t.Fatalf("teststub: invalid state path %q", rel)
	}
	p := filepath.Join(e.StateDir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatalf("teststub: mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatalf("teststub: write %s: %v", rel, err)
	}
	return p
}

// ReadFile reads rel inside StateDir, returning "" if the file does not exist.
func (e *Env) ReadFile(rel string) string {
	e.t.Helper()
	if !filepath.IsLocal(rel) || filepath.Clean(rel) == "." {
		e.t.Fatalf("teststub: invalid state path %q", rel)
	}
	data, err := os.ReadFile(filepath.Join(e.StateDir, rel))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		e.t.Fatalf("teststub: read %s: %v", rel, err)
	}
	return string(data)
}

// Calls returns all logged invocations from LogPath in order. Returns nil when
// nothing has been logged yet.
func (e *Env) Calls() []string {
	e.t.Helper()
	data, err := os.ReadFile(e.LogPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		e.t.Fatalf("teststub: read log: %v", err)
	}
	var out []string
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// CallsFor returns the subset of Calls() recorded for command name.
func (e *Env) CallsFor(name string) []string {
	e.t.Helper()
	prefix := name + " "
	var out []string
	for _, line := range e.Calls() {
		if line == name || strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}

// ResetLog removes LogPath so subsequent Calls() reflect only new invocations.
func (e *Env) ResetLog() {
	e.t.Helper()
	if err := os.Remove(e.LogPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		e.t.Fatalf("teststub: reset log: %v", err)
	}
}

func (e *Env) checkName(name string) {
	e.t.Helper()
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		e.t.Fatalf("teststub: invalid stub name %q", name)
	}
}

func writeLogSnippet(b *strings.Builder, name, logPath string) {
	qName := shellQuote(name)
	qLog := shellQuote(logPath)
	fmt.Fprintf(b, "if [ \"$#\" -eq 0 ]; then\n  printf '%%s\\n' %s >> %s\nelse\n  printf '%%s %%s\\n' %s \"$*\" >> %s\nfi\n", qName, qLog, qName, qLog)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func lookPathIn(name, pathEnv, skipDir string) (string, error) {
	cleanSkip := filepath.Clean(skipDir)
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || filepath.Clean(dir) == cleanSkip {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH", name)
}
