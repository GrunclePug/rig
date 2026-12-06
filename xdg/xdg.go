// Package xdg resolves XDG Base Directory paths according to the XDG Base
// Directory Specification.
//
// Environment variables containing empty or relative paths are ignored in favor
// of the standard $HOME fallbacks. Lookups accept an injectable getenv function
// so tests never read the host user's environment.
package xdg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNoHome is returned when an XDG fallback requires $HOME, but neither
// Resolver.Home nor HOME is set to an absolute path.
var ErrNoHome = errors.New("HOME is not set or not an absolute path")

// Dirs holds the resolved XDG base directories.
type Dirs struct {
	Config string // XDG_CONFIG_HOME or $HOME/.config
	State  string // XDG_STATE_HOME or $HOME/.local/state
	Cache  string // XDG_CACHE_HOME or $HOME/.cache
	Data   string // XDG_DATA_HOME or $HOME/.local/share
}

// Resolver resolves XDG base directories with an optional environment lookup
// and home directory override. A zero Resolver reads os.Getenv.
type Resolver struct {
	// Getenv looks up environment variables. Defaults to os.Getenv when nil.
	Getenv func(string) string
	// Home overrides $HOME for fallbacks (useful when resolving another user's
	// XDG directories while running as root). When empty, Getenv("HOME") is used.
	Home string
}

// ConfigHome returns XDG_CONFIG_HOME if it is an absolute path, otherwise
// $HOME/.config.
func (r Resolver) ConfigHome() (string, error) {
	return r.resolve("XDG_CONFIG_HOME", ".config")
}

// StateHome returns XDG_STATE_HOME if it is an absolute path, otherwise
// $HOME/.local/state.
func (r Resolver) StateHome() (string, error) {
	return r.resolve("XDG_STATE_HOME", filepath.Join(".local", "state"))
}

// CacheHome returns XDG_CACHE_HOME if it is an absolute path, otherwise
// $HOME/.cache.
func (r Resolver) CacheHome() (string, error) {
	return r.resolve("XDG_CACHE_HOME", ".cache")
}

// DataHome returns XDG_DATA_HOME if it is an absolute path, otherwise
// $HOME/.local/share.
func (r Resolver) DataHome() (string, error) {
	return r.resolve("XDG_DATA_HOME", filepath.Join(".local", "share"))
}

// ConfigDir returns <ConfigHome>/<app>.
func (r Resolver) ConfigDir(app string) (string, error) {
	return appDir(r.ConfigHome, app)
}

// StateDir returns <StateHome>/<app>.
func (r Resolver) StateDir(app string) (string, error) {
	return appDir(r.StateHome, app)
}

// CacheDir returns <CacheHome>/<app>.
func (r Resolver) CacheDir(app string) (string, error) {
	return appDir(r.CacheHome, app)
}

// DataDir returns <DataHome>/<app>.
func (r Resolver) DataDir(app string) (string, error) {
	return appDir(r.DataHome, app)
}

// All resolves Config, State, Cache, and Data base directories.
func (r Resolver) All() (Dirs, error) {
	cfg, err := r.ConfigHome()
	if err != nil {
		return Dirs{}, err
	}
	state, err := r.StateHome()
	if err != nil {
		return Dirs{}, err
	}
	cache, err := r.CacheHome()
	if err != nil {
		return Dirs{}, err
	}
	data, err := r.DataHome()
	if err != nil {
		return Dirs{}, err
	}
	return Dirs{
		Config: cfg,
		State:  state,
		Cache:  cache,
		Data:   data,
	}, nil
}

func (r Resolver) resolve(envKey, fallbackRel string) (string, error) {
	getenv := r.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if v := getenv(envKey); filepath.IsAbs(v) {
		return filepath.Clean(v), nil
	}
	home := r.Home
	if home == "" {
		home = getenv("HOME")
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("xdg: resolve %s: %w", envKey, ErrNoHome)
	}
	return filepath.Join(filepath.Clean(home), fallbackRel), nil
}

func appDir(baseFn func() (string, error), app string) (string, error) {
	clean := filepath.Clean(app)
	if app == "" || clean == "." || filepath.IsAbs(app) || !filepath.IsLocal(app) {
		return "", fmt.Errorf("xdg: invalid app name %q", app)
	}
	base, err := baseFn()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, clean), nil
}

// ConfigHome resolves XDG_CONFIG_HOME using os.Getenv.
func ConfigHome() (string, error) { return (Resolver{}).ConfigHome() }

// StateHome resolves XDG_STATE_HOME using os.Getenv.
func StateHome() (string, error) { return (Resolver{}).StateHome() }

// CacheHome resolves XDG_CACHE_HOME using os.Getenv.
func CacheHome() (string, error) { return (Resolver{}).CacheHome() }

// DataHome resolves XDG_DATA_HOME using os.Getenv.
func DataHome() (string, error) { return (Resolver{}).DataHome() }

// ConfigDir returns <ConfigHome>/<app> using os.Getenv.
func ConfigDir(app string) (string, error) { return (Resolver{}).ConfigDir(app) }

// StateDir returns <StateHome>/<app> using os.Getenv.
func StateDir(app string) (string, error) { return (Resolver{}).StateDir(app) }

// CacheDir returns <CacheHome>/<app> using os.Getenv.
func CacheDir(app string) (string, error) { return (Resolver{}).CacheDir(app) }

// DataDir returns <DataHome>/<app> using os.Getenv.
func DataDir(app string) (string, error) { return (Resolver{}).DataDir(app) }

// Resolve resolves all XDG base directories using getenv (os.Getenv if nil).
func Resolve(getenv func(string) string) (Dirs, error) {
	return (Resolver{Getenv: getenv}).All()
}

// ResolveWithHome resolves all XDG base directories using explicit home and
// getenv (os.Getenv if nil).
func ResolveWithHome(home string, getenv func(string) string) (Dirs, error) {
	return (Resolver{Home: home, Getenv: getenv}).All()
}
