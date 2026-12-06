package xdg

import (
	"errors"
	"path/filepath"
	"testing"
)

func mapGetenv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		home    string
		env     map[string]string
		want    Dirs
		wantErr error
	}{
		{
			name: "defaults from HOME",
			env:  map[string]string{"HOME": "/home/alice"},
			want: Dirs{
				Config: "/home/alice/.config",
				State:  "/home/alice/.local/state",
				Cache:  "/home/alice/.cache",
				Data:   "/home/alice/.local/share",
			},
		},
		{
			name: "explicit absolute XDG overrides cleaned",
			env: map[string]string{
				"HOME":            "/home/alice",
				"XDG_CONFIG_HOME": "/etc/custom//cfg/",
				"XDG_STATE_HOME":  "/var/lib/custom/state/",
				"XDG_CACHE_HOME":  "/tmp/cache/./sub/..",
				"XDG_DATA_HOME":   "/srv/share/",
			},
			want: Dirs{
				Config: "/etc/custom/cfg",
				State:  "/var/lib/custom/state",
				Cache:  "/tmp/cache",
				Data:   "/srv/share",
			},
		},
		{
			name: "relative XDG values ignored per spec",
			env: map[string]string{
				"HOME":            "/home/alice/",
				"XDG_CONFIG_HOME": "relative/config",
				"XDG_STATE_HOME":  "./state",
				"XDG_CACHE_HOME":  "~/.cache",
				"XDG_DATA_HOME":   "../share",
			},
			want: Dirs{
				Config: "/home/alice/.config",
				State:  "/home/alice/.local/state",
				Cache:  "/home/alice/.cache",
				Data:   "/home/alice/.local/share",
			},
		},
		{
			name: "all absolute XDG succeeds without HOME",
			env: map[string]string{
				"XDG_CONFIG_HOME": "/a/cfg",
				"XDG_STATE_HOME":  "/a/state",
				"XDG_CACHE_HOME":  "/a/cache",
				"XDG_DATA_HOME":   "/a/data",
			},
			want: Dirs{
				Config: "/a/cfg",
				State:  "/a/state",
				Cache:  "/a/cache",
				Data:   "/a/data",
			},
		},
		{
			name: "explicit Home overrides HOME env",
			home: "/home/bob",
			env: map[string]string{
				"HOME":            "/root",
				"XDG_CONFIG_HOME": "/custom/cfg",
			},
			want: Dirs{
				Config: "/custom/cfg",
				State:  "/home/bob/.local/state",
				Cache:  "/home/bob/.cache",
				Data:   "/home/bob/.local/share",
			},
		},
		{
			name:    "missing HOME fails fallback",
			env:     map[string]string{},
			wantErr: ErrNoHome,
		},
		{
			name:    "relative HOME fails fallback",
			env:     map[string]string{"HOME": "home/alice"},
			wantErr: ErrNoHome,
		},
		{
			name:    "relative explicit Home fails fallback",
			home:    "relative/bob",
			env:     map[string]string{"HOME": "/home/alice"},
			wantErr: ErrNoHome,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var (
				got Dirs
				err error
			)
			if tc.home != "" {
				got, err = ResolveWithHome(tc.home, mapGetenv(tc.env))
			} else {
				got, err = Resolve(mapGetenv(tc.env))
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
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

func TestSingleDirFallbackWithoutHome(t *testing.T) {
	r := Resolver{
		Getenv: mapGetenv(map[string]string{
			"XDG_CONFIG_HOME": "/isolated/config",
		}),
	}
	got, err := r.ConfigDir("myapp")
	if err != nil {
		t.Fatalf("ConfigDir: %v", err)
	}
	if got != "/isolated/config/myapp" {
		t.Fatalf("ConfigDir = %q, want /isolated/config/myapp", got)
	}
	if _, err := r.StateDir("myapp"); !errors.Is(err, ErrNoHome) {
		t.Fatalf("StateDir without HOME = %v, want ErrNoHome", err)
	}
}

func TestAppDirValidation(t *testing.T) {
	r := Resolver{Getenv: mapGetenv(map[string]string{"HOME": "/home/u"})}

	good := []struct {
		fn   func(string) (string, error)
		app  string
		want string
	}{
		{r.ConfigDir, "arcus", "/home/u/.config/arcus"},
		{r.StateDir, "tend", "/home/u/.local/state/tend"},
		{r.CacheDir, "aurlock/repos", "/home/u/.cache/aurlock/repos"},
		{r.DataDir, "stream", "/home/u/.local/share/stream"},
	}
	for _, tc := range good {
		got, err := tc.fn(tc.app)
		if err != nil {
			t.Errorf("app=%q unexpected err: %v", tc.app, err)
		}
		if got != tc.want {
			t.Errorf("app=%q got %q, want %q", tc.app, got, tc.want)
		}
	}

	for _, bad := range []string{"", ".", "./.", "..", "../escape", "/etc/passwd"} {
		if got, err := r.ConfigDir(bad); err == nil {
			t.Errorf("ConfigDir(%q) = %q, want error", bad, got)
		}
	}
}

func TestPackageLevelUsesProcessEnv(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "cfg"))
	t.Setenv("XDG_STATE_HOME", "relative-ignored")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("XDG_DATA_HOME", filepath.Join(base, "data"))

	if got, err := ConfigHome(); err != nil || got != filepath.Join(base, "cfg") {
		t.Fatalf("ConfigHome = %q, %v", got, err)
	}
	if got, err := StateHome(); err != nil || got != filepath.Join(base, ".local", "state") {
		t.Fatalf("StateHome = %q, %v", got, err)
	}
	if got, err := CacheHome(); err != nil || got != filepath.Join(base, ".cache") {
		t.Fatalf("CacheHome = %q, %v", got, err)
	}
	if got, err := DataHome(); err != nil || got != filepath.Join(base, "data") {
		t.Fatalf("DataHome = %q, %v", got, err)
	}
	if got, err := ConfigDir("rig"); err != nil || got != filepath.Join(base, "cfg", "rig") {
		t.Fatalf("ConfigDir = %q, %v", got, err)
	}
	if got, err := StateDir("rig"); err != nil || got != filepath.Join(base, ".local", "state", "rig") {
		t.Fatalf("StateDir = %q, %v", got, err)
	}
	if got, err := CacheDir("rig"); err != nil || got != filepath.Join(base, ".cache", "rig") {
		t.Fatalf("CacheDir = %q, %v", got, err)
	}
	if got, err := DataDir("rig"); err != nil || got != filepath.Join(base, "data", "rig") {
		t.Fatalf("DataDir = %q, %v", got, err)
	}
}
