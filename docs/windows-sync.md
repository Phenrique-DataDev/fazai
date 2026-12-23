# Keeping Linux and Windows in step

The Windows port lives beside the Linux code, not in a fork of it: most packages are shared, and
each platform adds only its own files. macOS follows the same split, and [fazai on macOS](./macos.md)
says what is still untested there. This page is the routine for changes going either way.

## How the code is split

| Kind | How to recognise it | Who it affects |
|---|---|---|
| Shared | no build constraint | every platform; tests run on all of them |
| Unix | `//go:build !windows`, often in a `_unix.go` file | Linux and macOS |
| Linux only | `//go:build linux`, `_linux.go`, cgo (GTK, layer shell), or a Linux-only package such as `wl/wire`, `desktop/wayland`, `desktop/niri`, `desktop/atspi` | Linux |
| macOS only | `_darwin.go`, and the package `macsys` | macOS |
| Windows only | `//go:build windows` or `_windows.go`, such as the native files of `ui/winhud` | Windows |

`ui/winhud` mixes both kinds: its scene and raster files are portable and tested on both
platforms, while the files that talk to Win32 are Windows only. The frozen contracts
(`internal/desktop` interfaces, `internal/core`) are shared, so both backends implement the same
thing; `internal/wl/wire` is Wayland framing and Linux only. Where a Linux-only area has a Windows
counterpart, `sync-upstream.ps1` names it as a hint (its `$counterparts` table): for example
`internal/ui/` maps to `internal/ui/winhud/`. A hint is a place to look, not a rule.

## Guards that run on every change

- `make check` includes `cross`: `CGO_ENABLED=0 go vet ./...` for `GOOS=windows` and for
  `GOOS=darwin`. A Linux contributor who changes a shared signature finds out on their own machine
  that Windows or macOS no longer compiles, without either toolchain. It only compiles and vets:
  no Windows or macOS test runs there.
- CI has a `windows` job (`windows-latest`, `CGO_ENABLED=0`). It runs the script tests, gofmt, `go vet`, `go test`, and a
  release build that must not embed local paths (`scripts/windows/build.ps1 -Check`).
- CI has a `macos` job on Apple silicon and on Intel: `go vet`, `go test`, the race detector on the
  packages with macOS code of their own, `scripts/macos/build.sh`, and the headless demo.
- The Linux job is unchanged: `make check` in the Arch container.

## Linux → Windows: bringing upstream in

`pwsh scripts/windows/sync-upstream.ps1` (PowerShell 7 or later) reports what upstream changed
since the current branch diverged from it: the new commits and each changed file. By default it
only reads: it uses the remote-tracking ref you already have (`origin/main`), fetches nothing,
runs no checks and leaves the checkout, index and refs as they were.

Each Go file is classified by asking the Go toolchain which platforms compile it in this
checkout:

- **shared**: compiled for Windows and Linux, so the Windows tests cover it;
- **linux-only**: the Windows counterpart may need the same change (the hint names it);
- **windows-only**, **other build tag**, and **not go** for the rest;
- **deleted**: upstream removed the file;
- **not in this checkout (unclassified)**: upstream added a file this branch does not have yet.

Until upstream is merged, the checkout is not the revision being classified, and upstream may
have changed a file's build constraints: the report says so. After `-Merge` the classification is
of the merged tree. While classifying, go runs with `GOTOOLCHAIN=local`, `GOPROXY=off`,
`GONOPROXY=none`, `GOWORK=off`, `GOENV=off` and no inherited `GOFLAGS`, and git with
`GIT_NO_LAZY_FETCH=1`, so neither downloads anything, even in a partial clone.

Every other effect needs its own option:

| Option | Effect |
|---|---|
| `-Upstream`, `-UpstreamBranch` | the remote (default `origin`, must be configured) and branch (default `main`); plain names only |
| `-Fetch` | asks the remote which commit its branch names (`git ls-remote`), fetches exactly that commit into the object store (no tags, no submodules, no configured refspecs, no pruning, no `FETCH_HEAD`), then moves `refs/remotes/<remote>/<branch>` itself, never through a symbolic ref, and only as a fast-forward of the value it held before the fetch. A rewritten upstream or a symbolic tracking ref stops the script and keeps the old ref. The remote must allow fetching an advertised commit by ID, as GitHub does |
| `-Range a..b` | classifies that range instead (e.g. to review an older sync); needs no remote, works offline; not with `-Merge` |
| `-Merge` | creates a branch `sync/upstream-<sha>` from the current one, switches to it and merges upstream there: a merge, never a rebase, so a branch under review keeps its history. It needs a clean tree (untracked files included), a checked-out branch, and no branch of that name yet. It runs none of the merged code (your own git hooks still run). On a conflict it lists the files and exits 2 with the merge in progress on the new branch: resolve, commit, then run with `-Verify` |
| `-Verify` | runs gofmt, `go vet` and `go test` for Windows, `go vet` for Linux on every package that needs no cgo, and the release-build path check, which builds into a new temporary folder it then removes. This executes the checked-out code, writes the Go build cache, and go may download modules with your `GOPROXY` settings |
| `-Linux` | implies `-Verify` and also runs `make check` in the existing `fazai-ci` image (build it once with `bash scripts/ci.sh true` from WSL). The checkout is mounted read-only and the `fz-go` volume holds the caches; the image is never built or pulled, and a missing image fails the run. The container may download modules |
| `-Report <file>` | also writes the report to a new file; an existing file is never overwritten |

So only `-Fetch`, `-Verify` and `-Linux` reach the network. Merge only revisions you already
trust, and run `-Verify` on them deliberately. Nothing is ever pushed. The exit code is 0 when
everything passed, 1 on an error or a failed check, and 2 on a merge conflict.

```powershell
pwsh scripts/windows/sync-upstream.ps1                         # what changed upstream? (offline)
pwsh scripts/windows/sync-upstream.ps1 -Fetch                  # fetch first, then report
pwsh scripts/windows/sync-upstream.ps1 -Merge                  # merge into sync/upstream-<sha>
pwsh scripts/windows/sync-upstream.ps1 -Verify -Linux -Report sync.md   # then check it
pwsh scripts/windows/sync-upstream.ps1 -Range a1b2c3..d4e5f6   # classify an older range
```

`scripts/windows/sync-upstream.test.ps1` tests the script with git, go, gofmt, docker and the
build script replaced by mocks; it touches no repository, network or container.

## Windows → Linux: sending a change upstream

1. Keep Windows code in Windows files. A change to a shared file needs a reason that holds on
   Linux too.
2. Run `make check` in the Linux container (`scripts/ci.sh make check`, or `-Linux` above) and
   the live suites a change could touch. Linux behaviour must not move.
3. Run `go test ./...` on Windows.
4. Say in the pull request which shared files changed and why.
