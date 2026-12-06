// Package flexflag parses standard library flag.FlagSets with flags
// interspersed before and after positional arguments.
package flexflag

import (
	"errors"
	"flag"
	"strings"
)

type boolFlag interface {
	flag.Value
	IsBoolFlag() bool
}

// Parse parses args into fs, allowing flags to appear before or after
// positional arguments while stopping flag scanning cleanly at a bare "--"
// terminator.
//
// Unlike naive multi-pass wrappers around fs.Parse, Parse tracks whether each
// known flag consumes a separate value token so a string flag value of "--"
// (for example, --sep -- pos --verbose) is never mistaken for the "--"
// terminator.
//
// Parse invokes fs.Parse once with flag tokens ordered before positional
// arguments, so fs.Args(), fs.NArg(), fs.Arg(), fs.Visit(), flag.ErrHelp, and
// fs's ErrorHandling/Output settings behave identically to flag.FlagSet.Parse.
func Parse(fs *flag.FlagSet, args []string) ([]string, error) {
	if fs == nil {
		return nil, errors.New("flexflag: nil FlagSet")
	}

	var flagTokens []string
	var posTokens []string
	passRaw := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posTokens = append(posTokens, args[i+1:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			posTokens = append(posTokens, arg)
			continue
		}

		numMinuses := 1
		if arg[1] == '-' {
			numMinuses = 2
		}
		name := arg[numMinuses:]
		if len(name) == 0 || name[0] == '-' || name[0] == '=' {
			// Bad flag syntax: pass directly to fs.Parse without appending "--".
			flagTokens = append(flagTokens, arg)
			passRaw = true
			break
		}

		name, _, hasValue := strings.Cut(name, "=")
		f := fs.Lookup(name)
		if f == nil {
			// Unknown flag or default -h/-help: pass to fs.Parse so it reports
			// the exact standard error and invokes fs.Usage.
			flagTokens = append(flagTokens, arg)
			passRaw = true
			break
		}

		if hasValue {
			flagTokens = append(flagTokens, arg)
			continue
		}
		if bf, ok := f.Value.(boolFlag); ok && bf.IsBoolFlag() {
			flagTokens = append(flagTokens, arg)
			continue
		}
		if i+1 >= len(args) {
			// Missing required flag argument: do not append "--" or posTokens,
			// otherwise fs.Parse would treat "--" as the flag's value.
			flagTokens = append(flagTokens, arg)
			passRaw = true
			break
		}
		flagTokens = append(flagTokens, arg, args[i+1])
		i++
	}

	var reordered []string
	if passRaw {
		reordered = flagTokens
	} else {
		reordered = make([]string, 0, len(flagTokens)+1+len(posTokens))
		reordered = append(reordered, flagTokens...)
		if len(posTokens) > 0 {
			reordered = append(reordered, "--")
			reordered = append(reordered, posTokens...)
		}
	}

	if err := fs.Parse(reordered); err != nil {
		return nil, err
	}
	return fs.Args(), nil
}
