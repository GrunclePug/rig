package execsys

import (
	"os"
	"os/user"
	"slices"
	"strings"
	"testing"
)

func TestCleanEnv(t *testing.T) {
	in := []string{
		"PATH=/tmp/evil:/usr/bin",
		"HOME=/tmp/fakehome",
		"LC_ALL=en_US.UTF-8",
		"LD_PRELOAD=/tmp/evil.so",
		"BASH_ENV=/tmp/evil.sh",
		"SUDO_USER=alice",
		"SUDO_UID=1000",
		"SUDO_GID=1000",
		"EMPTY_VAR=",
		"CUSTOM_ALLOWED=yes",
		"CUSTOM_BLOCKED=no",
	}

	got := CleanEnv(in, "CUSTOM_ALLOWED", "EMPTY_VAR", "PATH", "HOME", "LC_ALL")
	want := []string{
		"PATH=" + DefaultPath,
		"HOME=" + DefaultHome,
		"LC_ALL=" + DefaultLocale,
		"CUSTOM_ALLOWED=yes",
		"SUDO_UID=1000",
		"SUDO_USER=alice",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("CleanEnv =\n%v\nwant\n%v", got, want)
	}
}

func TestScrubEnv(t *testing.T) {
	orig := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, kv := range orig {
			if k, v, ok := strings.Cut(kv, "="); ok {
				_ = os.Setenv(k, v)
			}
		}
	})

	_ = os.Setenv("SUDO_USER", "alice")
	_ = os.Setenv("SUDO_UID", "1000")
	_ = os.Setenv("DANGEROUS_VAR", "payload")
	_ = os.Setenv("KEEP_ME", "ok")

	gotUser, gotUID := ScrubEnv("KEEP_ME")
	if gotUser != "alice" || gotUID != "1000" {
		t.Fatalf("ScrubEnv returned (%q, %q), want (alice, 1000)", gotUser, gotUID)
	}
	if os.Getenv("DANGEROUS_VAR") != "" {
		t.Fatal("DANGEROUS_VAR survived ScrubEnv")
	}
	if os.Getenv("PATH") != DefaultPath || os.Getenv("HOME") != DefaultHome || os.Getenv("LC_ALL") != DefaultLocale {
		t.Fatalf("unexpected baseline env: PATH=%q HOME=%q LC_ALL=%q", os.Getenv("PATH"), os.Getenv("HOME"), os.Getenv("LC_ALL"))
	}
	if os.Getenv("KEEP_ME") != "ok" {
		t.Fatalf("KEEP_ME = %q, want ok", os.Getenv("KEEP_ME"))
	}
}

func TestValidUsername(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"alice", true},
		{"_svc", true},
		{"user-1.name", true},
		{"machine$", true},
		{"root", false},
		{"", false},
		{"1alice", false},
		{".alice", false},
		{"alice bob", false},
		{"alice\n", false},
		{"../root", false},
	}
	for _, tc := range tests {
		if got := ValidUsername(tc.name); got != tc.want {
			t.Errorf("ValidUsername(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVerifyCallerWith(t *testing.T) {
	goodUser := &user.User{Uid: "1000", Gid: "1001", Username: "alice", HomeDir: "/home/alice/"}

	tests := []struct {
		name    string
		deps    CallerDeps
		want    Caller
		wantErr string
	}{
		{
			name: "valid root sudo caller",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					switch k {
					case "SUDO_USER":
						return "alice"
					case "SUDO_UID":
						return "1000"
					}
					return ""
				},
				LookupUID: func(uid string) (*user.User, error) { return goodUser, nil },
			},
			want: Caller{Username: "alice", UID: 1000, GID: 1001, HomeDir: "/home/alice"},
		},
		{
			name: "valid caller with omitted gid in mock",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "alice"
					}
					if k == "SUDO_UID" {
						return "1000"
					}
					return ""
				},
				LookupUID: func(string) (*user.User, error) {
					return &user.User{Uid: "1000", Username: "alice", HomeDir: "/home/alice"}, nil
				},
			},
			want: Caller{Username: "alice", UID: 1000, GID: 0, HomeDir: "/home/alice"},
		},
		{
			name: "non-root euid rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 1000 },
			},
			wantErr: "as root",
		},
		{
			name: "root SUDO_USER rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "root"
					}
					return "1000"
				},
			},
			wantErr: "invalid SUDO_USER",
		},
		{
			name: "padded SUDO_UID rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "alice"
					}
					return "01000"
				},
			},
			wantErr: "invalid SUDO_UID",
		},
		{
			name: "zero SUDO_UID rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "alice"
					}
					return "0"
				},
			},
			wantErr: "invalid SUDO_UID",
		},
		{
			name: "username mismatch rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "bob"
					}
					return "1000"
				},
				LookupUID: func(string) (*user.User, error) { return goodUser, nil },
			},
			wantErr: "does not match",
		},
		{
			name: "relative home dir rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "alice"
					}
					return "1000"
				},
				LookupUID: func(string) (*user.User, error) {
					return &user.User{Uid: "1000", Username: "alice", HomeDir: "home/alice"}, nil
				},
			},
			wantErr: "does not match",
		},
		{
			name: "invalid gid rejected",
			deps: CallerDeps{
				GetEUID: func() int { return 0 },
				Getenv: func(k string) string {
					if k == "SUDO_USER" {
						return "alice"
					}
					return "1000"
				},
				LookupUID: func(string) (*user.User, error) {
					return &user.User{Uid: "1000", Gid: "nope", Username: "alice", HomeDir: "/home/alice"}, nil
				},
			},
			wantErr: "invalid GID",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := VerifyCallerWith(tc.deps)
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
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSpecParse(t *testing.T) {
	spec := Spec{
		Protocol: "1",
		Ops: map[string]OpMode{
			"probe":   OpNoOperands,
			"upgrade": OpNoOperands,
			"install": OpOperands,
			"sync":    OpOptionalOperands,
		},
	}

	good := []struct {
		name string
		args []string
		want Command
	}{
		{
			name: "no operands",
			args: []string{"-proto", "1", "-op", "probe"},
			want: Command{Protocol: "1", Op: "probe"},
		},
		{
			name: "required operands",
			args: []string{"-proto", "1", "-op", "install", "--", "pkg-a", "pkg-b"},
			want: Command{Protocol: "1", Op: "install", Operands: []string{"pkg-a", "pkg-b"}},
		},
		{
			name: "optional operands omitted",
			args: []string{"-proto", "1", "-op", "sync"},
			want: Command{Protocol: "1", Op: "sync"},
		},
		{
			name: "optional operands provided",
			args: []string{"-proto", "1", "-op", "sync", "--", "target1"},
			want: Command{Protocol: "1", Op: "sync", Operands: []string{"target1"}},
		},
	}
	for _, tc := range good {
		t.Run(tc.name, func(t *testing.T) {
			got, err := spec.Parse(tc.args)
			if err != nil {
				t.Fatalf("Parse(%v): %v", tc.args, err)
			}
			if got.Protocol != tc.want.Protocol || got.Op != tc.want.Op || !slices.Equal(got.Operands, tc.want.Operands) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}

	// Returned operands must be cloned so mutating them never alters input args.
	in := []string{"-proto", "1", "-op", "install", "--", "alpha"}
	cmd, err := spec.Parse(in)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Operands[0] = "mutated"
	if in[5] != "alpha" {
		t.Fatalf("mutating parsed Operands mutated input slice: %v", in)
	}

	bad := [][]string{
		nil,
		{"-op", "probe"},
		{"--proto", "1", "-op", "probe"}, // exact token match required
		{"-proto", "1", "--op", "probe"}, // exact token match required
		{"-proto", "2", "-op", "probe"},
		{"-proto", "1", "-op", "unknown"},
		{"-proto", "1", "-op", "probe", "extra"},
		{"-proto", "1", "-op", "upgrade", "--", "foo"},
		// Repeated -op override attempt must always be rejected.
		{"-proto", "1", "-op", "install", "-op", "upgrade", "--", "foo"},
		{"-proto", "1", "-op", "install", "foo"},          // missing --
		{"-proto", "1", "-op", "install", "--"},           // empty operand list
		{"-proto", "1", "-op", "sync", "--"},              // empty operand list after --
		{"-proto", "1", "-op", "install", "--", ""},       // empty operand
		{"-proto", "1", "-op", "install", "--", "-Sy"},    // leading dash
		{"-proto", "1", "-op", "install", "--", "--flag"}, // leading double dash
	}
	for _, args := range bad {
		if got, err := spec.Parse(args); err == nil {
			t.Errorf("Parse(%v) succeeded with %+v, want error", args, got)
		}
	}

	// Custom flag tokens and AllowDashOperands.
	custom := Spec{
		Protocol:          "2",
		ProtoFlag:         "--proto",
		OpFlag:            "--op",
		AllowDashOperands: true,
		Ops:               map[string]OpMode{"raw": OpOperands},
	}
	got, err := custom.Parse([]string{"--proto", "2", "--op", "raw", "--", "-v", "arg"})
	if err != nil {
		t.Fatalf("custom Parse: %v", err)
	}
	if !slices.Equal(got.Operands, []string{"-v", "arg"}) {
		t.Fatalf("custom operands = %v", got.Operands)
	}
	if _, err := custom.Parse([]string{"--proto", "2", "--op", "raw", "--", ""}); err == nil {
		t.Fatal("AllowDashOperands still must reject empty operand")
	}
	if _, err := (Spec{Ops: map[string]OpMode{"a": OpNoOperands}}).Parse([]string{"-proto", "", "-op", "a"}); err == nil {
		t.Fatal("empty spec.Protocol must be rejected")
	}
}
