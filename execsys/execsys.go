// Package execsys provides generic helpers for privileged sudo exec-system
// boundaries: allowlist environment scrubbing, sudo caller verification, and
// strict positional argv parsing without flag.FlagSet.
package execsys

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Baseline root environment values applied by CleanEnv and ScrubEnv.
const (
	DefaultPath   = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	DefaultHome   = "/root"
	DefaultLocale = "C.UTF-8"
)

// userNameRe matches standard Linux login names accepted by useradd (excluding
// leading digits or dots).
var userNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*\$?$`)

// CleanEnv returns a scrubbed environment slice containing only the fixed safe
// root baseline (PATH, HOME, LC_ALL) plus non-empty values for SUDO_USER,
// SUDO_UID, and any additional allowlisted variable names listed in keep.
// Keys in keep can never override PATH, HOME, or LC_ALL.
func CleanEnv(environ []string, keep ...string) []string {
	allow := map[string]bool{
		"SUDO_USER": true,
		"SUDO_UID":  true,
	}
	for _, k := range keep {
		if k == "" || k == "PATH" || k == "HOME" || k == "LC_ALL" {
			continue
		}
		allow[k] = true
	}

	kept := make(map[string]string, len(allow))
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || !allow[k] || v == "" {
			continue
		}
		kept[k] = v
	}

	out := make([]string, 0, 3+len(kept))
	out = append(out,
		"PATH="+DefaultPath,
		"HOME="+DefaultHome,
		"LC_ALL="+DefaultLocale,
	)

	keys := make([]string, 0, len(kept))
	for k := range kept {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		out = append(out, k+"="+kept[k])
	}
	return out
}

// ScrubEnv replaces the current process environment with CleanEnv(os.Environ(), keep...).
// Call it at the start of main() before inspecting any other environment state
// when euid == 0 and running a privileged exec-system entrypoint. It returns
// the preserved SUDO_USER and SUDO_UID values.
func ScrubEnv(keep ...string) (sudoUser, sudoUID string) {
	clean := CleanEnv(os.Environ(), keep...)
	os.Clearenv()
	for _, entry := range clean {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		_ = os.Setenv(k, v)
		switch k {
		case "SUDO_USER":
			sudoUser = v
		case "SUDO_UID":
			sudoUID = v
		}
	}
	return sudoUser, sudoUID
}

// ValidUsername reports whether name is a valid non-root Linux username.
func ValidUsername(name string) bool {
	return name != "" && name != "root" && userNameRe.MatchString(name)
}

// Caller describes the verified non-root user who invoked a privileged helper
// via sudo.
type Caller struct {
	Username string
	UID      uint32
	GID      uint32
	HomeDir  string
}

// CallerDeps injects OS lookups so VerifyCallerWith can be tested without root.
// Any nil field falls back to the corresponding standard library function.
type CallerDeps struct {
	GetEUID   func() int
	Getenv    func(string) string
	LookupUID func(uid string) (*user.User, error)
}

// VerifyCaller checks that the process is running as root (euid == 0) via sudo
// on behalf of a valid non-root user whose SUDO_USER matches SUDO_UID in the
// system user database and whose home directory is an absolute path.
func VerifyCaller() (Caller, error) {
	return VerifyCallerWith(CallerDeps{})
}

// VerifyCallerWith performs the same checks as VerifyCaller using injected
// dependencies.
func VerifyCallerWith(d CallerDeps) (Caller, error) {
	if d.GetEUID == nil {
		d.GetEUID = os.Geteuid
	}
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.LookupUID == nil {
		d.LookupUID = user.LookupId
	}

	if d.GetEUID() != 0 {
		return Caller{}, errors.New("execsys: must be run as root via sudo")
	}

	sudoUser := d.Getenv("SUDO_USER")
	if !ValidUsername(sudoUser) {
		return Caller{}, fmt.Errorf("execsys: invalid SUDO_USER %q", sudoUser)
	}

	sudoUIDStr := d.Getenv("SUDO_UID")
	uid64, err := strconv.ParseUint(sudoUIDStr, 10, 32)
	if err != nil || uid64 == 0 || uid64 > math.MaxUint32 || strconv.FormatUint(uid64, 10) != sudoUIDStr {
		return Caller{}, fmt.Errorf("execsys: invalid SUDO_UID %q", sudoUIDStr)
	}

	u, err := d.LookupUID(sudoUIDStr)
	if err != nil || u == nil || u.Username != sudoUser || !filepath.IsAbs(u.HomeDir) {
		return Caller{}, fmt.Errorf("execsys: SUDO_USER %q does not match SUDO_UID %q", sudoUser, sudoUIDStr)
	}

	var gid uint32
	if u.Gid != "" {
		gid64, err := strconv.ParseUint(u.Gid, 10, 32)
		if err != nil {
			return Caller{}, fmt.Errorf("execsys: invalid GID %q for %s", u.Gid, sudoUser)
		}
		gid = uint32(gid64)
	}

	return Caller{
		Username: u.Username,
		UID:      uint32(uid64),
		GID:      gid,
		HomeDir:  filepath.Clean(u.HomeDir),
	}, nil
}

// OpMode controls how a privileged operation accepts trailing operands after
// the "--" separator.
type OpMode uint8

const (
	// OpNoOperands rejects any arguments after the operation name.
	OpNoOperands OpMode = iota
	// OpOperands requires "--" followed by one or more operands.
	OpOperands
	// OpOptionalOperands allows either no trailing arguments or "--" followed
	// by one or more operands.
	OpOptionalOperands
)

// Spec defines the strict positional argv grammar for an exec-system boundary:
//
//	<ProtoFlag> <Protocol> <OpFlag> <op> [-- <operands...>]
//
// Tokens are checked strictly by index without flag.FlagSet so repeated flags
// (such as a second -op) can never override a sudoers-matched prefix.
type Spec struct {
	// Protocol is the required protocol version token (e.g. "1").
	Protocol string
	// ProtoFlag is the exact flag token preceding Protocol. Defaults to "-proto".
	ProtoFlag string
	// OpFlag is the exact flag token preceding the operation name. Defaults to "-op".
	OpFlag string
	// Ops maps allowlisted operation names to their operand mode.
	Ops map[string]OpMode
	// AllowDashOperands permits operands after "--" to begin with "-". By
	// default (false), leading-"-" operands are rejected so they can never be
	// misinterpreted as options by downstream executables.
	AllowDashOperands bool
}

// Command is the validated output of Spec.Parse.
type Command struct {
	Protocol string
	Op       string
	Operands []string
}

// Parse strictly parses positional exec-system arguments against s.
func (s Spec) Parse(args []string) (Command, error) {
	if s.Protocol == "" {
		return Command{}, errors.New("execsys: spec protocol must not be empty")
	}
	protoFlag := s.ProtoFlag
	if protoFlag == "" {
		protoFlag = "-proto"
	}
	opFlag := s.OpFlag
	if opFlag == "" {
		opFlag = "-op"
	}

	if len(args) < 4 || args[0] != protoFlag || args[2] != opFlag {
		return Command{}, fmt.Errorf("execsys: expected %s %s %s <op> [-- <operands...>]", protoFlag, s.Protocol, opFlag)
	}
	if args[1] != s.Protocol {
		return Command{}, fmt.Errorf("execsys: unsupported protocol %q (want %s)", args[1], s.Protocol)
	}

	op := args[3]
	mode, ok := s.Ops[op]
	if !ok {
		return Command{}, fmt.Errorf("execsys: unknown op %q", op)
	}

	switch mode {
	case OpNoOperands:
		if len(args) != 4 {
			return Command{}, fmt.Errorf("execsys: %s takes no extra arguments", op)
		}
		return Command{Protocol: args[1], Op: op}, nil

	case OpOptionalOperands:
		if len(args) == 4 {
			return Command{Protocol: args[1], Op: op}, nil
		}
		fallthrough

	case OpOperands:
		if len(args) < 6 || args[4] != "--" {
			return Command{}, fmt.Errorf("execsys: %s requires '-- <operands...>'", op)
		}
		operands := args[5:]
		if s.AllowDashOperands {
			for _, a := range operands {
				if a == "" {
					return Command{}, fmt.Errorf("execsys: invalid operand %q", a)
				}
			}
		} else {
			if err := CheckOperands(operands); err != nil {
				return Command{}, err
			}
		}
		return Command{
			Protocol: args[1],
			Op:       op,
			Operands: slices.Clone(operands),
		}, nil

	default:
		return Command{}, fmt.Errorf("execsys: invalid mode %d for op %q", mode, op)
	}
}

// CheckOperands verifies that every operand is non-empty and does not start
// with "-".
func CheckOperands(operands []string) error {
	for _, a := range operands {
		if a == "" || strings.HasPrefix(a, "-") {
			return fmt.Errorf("execsys: invalid operand %q", a)
		}
	}
	return nil
}
