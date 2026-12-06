package flexflag

import (
	"errors"
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestParseInterspersedAndTerminator(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantPos     []string
		wantVerbose bool
		wantCount   int
		wantMsg     string
		wantTags    []string
		wantFlagged bool
	}{
		{
			name: "empty args",
			args: nil,
		},
		{
			name:        "flags before positionals",
			args:        []string{"--verbose", "--count", "3", "--msg", "hi", "a", "b"},
			wantPos:     []string{"a", "b"},
			wantVerbose: true,
			wantCount:   3,
			wantMsg:     "hi",
		},
		{
			name:        "flags after positionals",
			args:        []string{"a", "b", "--verbose", "--count=7", "--msg=yo"},
			wantPos:     []string{"a", "b"},
			wantVerbose: true,
			wantCount:   7,
			wantMsg:     "yo",
		},
		{
			name:        "interspersed flags and repeated func flag",
			args:        []string{"pos1", "-tag", "x", "pos2", "--msg=a=b", "-v", "--tag", "y", "pos3"},
			wantPos:     []string{"pos1", "pos2", "pos3"},
			wantVerbose: true,
			wantMsg:     "a=b",
			wantTags:    []string{"x", "y"},
		},
		{
			name:        "string flag value of double-dash is NOT the terminator",
			args:        []string{"--msg", "--", "pos1", "--verbose", "--count", "4"},
			wantPos:     []string{"pos1"},
			wantVerbose: true,
			wantCount:   4,
			wantMsg:     "--",
		},
		{
			name:        "string flag value of double-dash followed by real terminator",
			args:        []string{"--msg", "--", "--", "--verbose", "pos1"},
			wantPos:     []string{"--verbose", "pos1"},
			wantVerbose: false,
			wantMsg:     "--",
		},
		{
			name:    "string flag value of double-dash at end of args",
			args:    []string{"--msg", "--"},
			wantPos: nil,
			wantMsg: "--",
		},
		{
			name:        "equals syntax with double-dash value",
			args:        []string{"--msg=--", "pos1", "-v"},
			wantPos:     []string{"pos1"},
			wantVerbose: true,
			wantMsg:     "--",
		},
		{
			name:        "terminator stops scanning unknown and known flags",
			args:        []string{"pos1", "--", "--verbose", "--unknown", "-x"},
			wantPos:     []string{"pos1", "--verbose", "--unknown", "-x"},
			wantVerbose: false,
		},
		{
			name:    "leading terminator preserves all args as positional",
			args:    []string{"--", "--msg", "ignored"},
			wantPos: []string{"--msg", "ignored"},
		},
		{
			name:    "double terminator preserves second double-dash as positional",
			args:    []string{"pos1", "--", "--", "pos2"},
			wantPos: []string{"pos1", "--", "pos2"},
		},
		{
			name:    "bare terminator alone",
			args:    []string{"--"},
			wantPos: nil,
		},
		{
			name:    "trailing terminator after positional",
			args:    []string{"pos1", "--"},
			wantPos: []string{"pos1"},
		},
		{
			name:        "bool flag does not consume following argument",
			args:        []string{"--verbose", "true", "pos1"},
			wantPos:     []string{"true", "pos1"},
			wantVerbose: true,
		},
		{
			name:        "bool flag explicit false with equals",
			args:        []string{"--verbose", "pos1", "--verbose=false"},
			wantPos:     []string{"pos1"},
			wantVerbose: false,
		},
		{
			name:        "custom BoolFunc flag does not consume next token",
			args:        []string{"--bf", "pos1", "-v"},
			wantPos:     []string{"pos1"},
			wantVerbose: true,
			wantFlagged: true,
		},
		{
			name:        "single dash is positional",
			args:        []string{"-v", "-", "pos2"},
			wantPos:     []string{"-", "pos2"},
			wantVerbose: true,
		},
		{
			name:        "empty string flag value and empty string positional",
			args:        []string{"--msg", "", "", "-v"},
			wantPos:     []string{""},
			wantVerbose: true,
			wantMsg:     "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			fs.SetOutput(io.Discard)

			var (
				verbose bool
				count   int
				msg     string
				tags    []string
				flagged bool
			)
			fs.BoolVar(&verbose, "verbose", false, "")
			fs.BoolVar(&verbose, "v", false, "")
			fs.IntVar(&count, "count", 0, "")
			fs.StringVar(&msg, "msg", "", "")
			fs.Func("tag", "", func(s string) error {
				tags = append(tags, s)
				return nil
			})
			fs.BoolFunc("bf", "", func(string) error {
				flagged = true
				return nil
			})

			pos, err := Parse(fs, tc.args)
			if err != nil {
				t.Fatalf("Parse(%v): %v", tc.args, err)
			}
			if !fs.Parsed() {
				t.Fatal("fs.Parsed() = false after Parse")
			}
			if !slices.Equal(pos, tc.wantPos) {
				t.Errorf("pos = %q, want %q", pos, tc.wantPos)
			}
			if !slices.Equal(fs.Args(), tc.wantPos) {
				t.Errorf("fs.Args() = %q, want %q", fs.Args(), tc.wantPos)
			}
			if verbose != tc.wantVerbose {
				t.Errorf("verbose = %v, want %v", verbose, tc.wantVerbose)
			}
			if count != tc.wantCount {
				t.Errorf("count = %d, want %d", count, tc.wantCount)
			}
			if msg != tc.wantMsg {
				t.Errorf("msg = %q, want %q", msg, tc.wantMsg)
			}
			if !slices.Equal(tags, tc.wantTags) {
				t.Errorf("tags = %q, want %q", tags, tc.wantTags)
			}
			if flagged != tc.wantFlagged {
				t.Errorf("flagged = %v, want %v", flagged, tc.wantFlagged)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := Parse(nil, []string{"a"}); err == nil {
		t.Fatal("Parse(nil, ...) succeeded, want error")
	}

	tests := []struct {
		name       string
		args       []string
		wantErrIs  error
		wantSubstr string
	}{
		{
			name:       "unknown flag before positional",
			args:       []string{"--nope", "pos"},
			wantSubstr: "not defined",
		},
		{
			name:       "unknown flag after positional",
			args:       []string{"pos", "--nope"},
			wantSubstr: "not defined",
		},
		{
			name:       "missing value at end does not consume synthetic double-dash",
			args:       []string{"pos", "--msg"},
			wantSubstr: "needs an argument",
		},
		{
			name:       "bad triple-dash flag syntax",
			args:       []string{"pos", "---bad"},
			wantSubstr: "bad flag syntax",
		},
		{
			name:       "bad leading-equals flag syntax",
			args:       []string{"-=bad"},
			wantSubstr: "bad flag syntax",
		},
		{
			name:       "invalid int value after positional",
			args:       []string{"pos", "--count", "abc"},
			wantSubstr: "invalid value",
		},
		{
			name:      "help flag after positional returns flag.ErrHelp",
			args:      []string{"pos", "--help"},
			wantErrIs: flag.ErrHelp,
		},
		{
			name:      "short help flag returns flag.ErrHelp",
			args:      []string{"-h"},
			wantErrIs: flag.ErrHelp,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			fs.String("msg", "", "")
			fs.Int("count", 0, "")

			_, err := Parse(fs, tc.args)
			if err == nil {
				t.Fatalf("Parse(%v) succeeded, want error", tc.args)
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("err = %v, want %v", err, tc.wantErrIs)
			}
			if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantSubstr)
			}
		})
	}
}
