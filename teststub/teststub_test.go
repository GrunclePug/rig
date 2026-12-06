package teststub

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestWriteLoggedExitAndCalls(t *testing.T) {
	stubs := New(t)
	stubs.PrependPATH()

	stubs.Write("plain", "echo plain-ok")
	stubs.WriteLogged("greet", `echo "hi $1"`)
	stubs.WriteExit("failer", 7, "out 'quoted'\n", "err 'quoted'\n")

	out, err := exec.Command("plain").Output()
	if err != nil || string(out) != "plain-ok\n" {
		t.Fatalf("plain = %q, %v", out, err)
	}

	out, err = exec.Command("greet").Output()
	if err != nil || string(out) != "hi \n" {
		t.Fatalf("greet(0) = %q, %v", out, err)
	}
	out, err = exec.Command("greet", "world", "--flag").Output()
	if err != nil || string(out) != "hi world\n" {
		t.Fatalf("greet(args) = %q, %v", out, err)
	}

	cmd := exec.Command("failer", "arg1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("failer err = %v, want exit status 7", err)
	}
	if stdout.String() != "out 'quoted'\n" || stderr.String() != "err 'quoted'\n" {
		t.Fatalf("failer stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	wantCalls := []string{
		"greet",
		"greet world --flag",
		"failer arg1",
	}
	if got := stubs.Calls(); !slices.Equal(got, wantCalls) {
		t.Fatalf("Calls() = %q, want %q", got, wantCalls)
	}
	if got := stubs.CallsFor("greet"); !slices.Equal(got, []string{"greet", "greet world --flag"}) {
		t.Fatalf("CallsFor(greet) = %q", got)
	}

	stubs.ResetLog()
	if got := stubs.Calls(); len(got) != 0 {
		t.Fatalf("Calls() after ResetLog = %q, want empty", got)
	}
}

func TestIsolatePATHAndPassThrough(t *testing.T) {
	stubs := New(t)
	stubs.IsolatePATH()

	// Unstubbed host tools should not resolve on isolated PATH.
	if _, err := exec.LookPath("uname"); err == nil {
		t.Fatal("expected uname to be hidden under IsolatePATH")
	}

	// PassThrough resolves against the PATH captured before IsolatePATH.
	stubs.PassThrough("uname")
	stubs.PassThroughLogged("true")

	out, err := exec.Command("uname", "-s").Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		t.Fatalf("PassThrough uname = %q, %v", out, err)
	}
	if err := exec.Command("true", "x", "y").Run(); err != nil {
		t.Fatalf("PassThroughLogged true: %v", err)
	}
	if got := stubs.CallsFor("true"); !slices.Equal(got, []string{"true x y"}) {
		t.Fatalf("CallsFor(true) = %q, want [true x y]", got)
	}
}

func TestLoggedStubWorksWithScrubbedEnv(t *testing.T) {
	t.Parallel()
	stubs := New(t)
	stubPath := stubs.WriteExit("scrubbed", 0, "ok", "")

	cmd := exec.Command(stubPath, "one", "two")
	cmd.Env = []string{"PATH=" + stubs.PATH("")}
	out, err := cmd.Output()
	if err != nil || string(out) != "ok" {
		t.Fatalf("stub with empty env = %q, %v", out, err)
	}
	if got := stubs.Calls(); !slices.Equal(got, []string{"scrubbed one two"}) {
		t.Fatalf("Calls() = %q, want [scrubbed one two]", got)
	}
}

func TestStateFiles(t *testing.T) {
	t.Parallel()
	stubs := New(t)

	if got := stubs.ReadFile("missing.txt"); got != "" {
		t.Fatalf("ReadFile(missing) = %q, want empty", got)
	}
	p := stubs.WriteFile("nested/state.txt", "hello\n")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("Stat(%s): %v", p, err)
	}
	if got := stubs.ReadFile("nested/state.txt"); got != "hello\n" {
		t.Fatalf("ReadFile = %q, want hello\\n", got)
	}
}
