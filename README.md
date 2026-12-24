# rig

Shared Linux OS and CLI plumbing library for Go command-line tools.

## Overview

`rig` provides small, independent, standard-library-only Go packages for recurring Linux system and CLI primitives: crash-safe file replacement, advisory file locking, XDG directory resolution, real terminal detection and child-safe `SIGPIPE` handling, privileged `sudo exec-system` boundary helpers, interspersed flag parsing, checksum-verified GitHub self-updates, and `PATH`-stub test harnesses. It is built for pure-Go Linux CLIs (`CGO_ENABLED=0`) that want explicit, deterministic plumbing without pulling in CLI frameworks or third-party runtime dependencies.

## Features

* **Atomic file writes**: writes a temporary file in the target directory, sets ownership and mode on the open descriptor, fsyncs the file, atomically renames, and fsyncs the parent directory.
* **Hardened advisory locking**: wraps Linux `flock(2)` with `EINTR` retry, `O_NOFOLLOW` and `O_NONBLOCK` regular-file checks, shared and exclusive modes, and context-aware acquisition.
* **Spec-compliant XDG paths**: resolves `XDG_CONFIG_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`, and `XDG_DATA_HOME` ignoring relative environment values with injectable `getenv` and home overrides.
* **Real TTY and safe SIGPIPE**: uses the Linux `TCGETS` ioctl instead of `os.ModeCharDevice`, installs `signal.Notify` handlers that never leak `SIG_IGN` to child processes, and provides a broken-pipe-absorbing writer.
* **Privileged boundary helpers**: scrubs environments to a fixed root allowlist, cross-checks `SUDO_USER` against `SUDO_UID`, and parses positional `exec-system` arguments without `flag.FlagSet`.
* **Interspersed flag parsing**: parses standard `flag.FlagSet` flags before and after positional arguments while handling `"--"` flag values without mistaking them for the `"--"` terminator.
* **Verified self-update**: fetches GitHub latest releases, also past the API's anonymous request limit, compares strict `MAJOR.MINOR.PATCH` semver, enforces HTTPS and size caps, verifies SHA-256 manifests, and replaces binaries atomically.
* **Zero runtime dependencies**: pure Go standard library only (`CGO_ENABLED=0`), organized as flat leaf packages.

## Installation

### Requirements

* Linux
* Go 1.27.4 or newer
* Make (for development targets)

### Module

```sh
go get github.com/grunclepug/rig
```

## Usage

Import only the leaf packages your tool needs:

```go
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/grunclepug/rig/atomicfile"
	"github.com/grunclepug/rig/flexflag"
	"github.com/grunclepug/rig/tty"
	"github.com/grunclepug/rig/xdg"
)

func main() {
	stop := tty.CatchSIGPIPE()
	defer stop()

	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	verbose := fs.Bool("v", false, "verbose output")
	pos, err := flexflag.Parse(fs, os.Args[1:])
	if err != nil {
		os.Exit(2)
	}

	dir, err := xdg.StateDir("demo")
	if err != nil {
		os.Exit(1)
	}
	_ = atomicfile.Write(dir+"/last", []byte(fmt.Sprintf("tty=%v v=%v pos=%v\n", tty.IsTerminal(os.Stdin), *verbose, pos)), 0o600)
}
```

## Packages

| Package | Purpose |
|---|---|
| `atomicfile` | Crash-safe `Write`, `WriteOwned`, and `SyncDir` using temp file + fsync + rename + parent-dir fsync. |
| `flock` | Linux advisory `flock(2)` (`Acquire`, `AcquireShared`, `AcquireBlocking`, `AcquireContext`, `AcquireRetry`, `IsHeld`) with `EINTR` retry and symlink/FIFO rejection. |
| `xdg` | XDG Base Directory resolution requiring absolute environment paths, with `Resolver` for injectable `Getenv` and `Home`. |
| `tty` | Linux `TCGETS` `IsTerminal`/`IsTerminalFD`, child-safe `CatchSIGPIPE`, `IsBrokenPipe`, and `SafeWriter`. |
| `execsys` | Root-boundary `CleanEnv`/`ScrubEnv`, `VerifyCaller`/`VerifyCallerWith`, and strict positional `Spec.Parse` without `flag.FlagSet`. |
| `flexflag` | Interspersed `flag.FlagSet` parsing (`Parse`) that distinguishes flag values of `"--"` from the `"--"` terminator and preserves `fs.Args()`. |
| `selfupdate` | GitHub release lookup, strict semver comparison, HTTPS/size-capped downloads that give up when they stall, SHA-256 verification, and atomic binary replacement with injectable target validation and install hooks. |
| `teststub` | Sandboxed fake-`PATH` executable stub harness (`Write`, `WriteLogged`, `WriteExit`, `PassThrough`, `PrependPATH`, `IsolatePATH`, `Calls`) for `go test`. |

## Development

```sh
make test   # run all tests with CGO_ENABLED=0
make fmt    # format Go files
make lint   # run go vet and staticcheck
make clean  # remove temporary test artifacts
```

## Contributing

Fork the repository and open a pull request.

## License

MIT. See [LICENSE](LICENSE).

## Author

Chad Humphries | [Website](https://grunclepug.com/) | [GitHub](https://github.com/GrunclePug) | [More projects](https://github.com/GrunclePug?tab=repositories)
