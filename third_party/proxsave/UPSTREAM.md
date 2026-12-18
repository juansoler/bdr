# Upstream ProxSave Vendoring

- **Repository:** https://github.com/tis24dev/proxsave
- **License:** MIT (see `LICENSE` and `NOTICE` in this directory)
- **Commit:** `a4354f6b5eeb790725c025690efab4a20bb0123c`
- **Vendored packages:** `internal/backup`, `internal/environment`, `internal/safefs`, `internal/logging`, `internal/types`, `internal/pbs`, `internal/closeerr`, `internal/safeexec`
- **Local modifications:**
  - Rewrote Go import paths from `github.com/tis24dev/proxsave/` to `github.com/juansoler/bdr/third_party/proxsave/`.
  - Added `//go:build linux` build constraint to all vendored `.go` files so `bdr` continues to cross-compile for Windows and macOS.
  - Added `engine/engine.go` (`//go:build linux`) as a non-internal wrapper exposing `CollectHostConfig` to `apps/agent/internal/jobs`.
  - Cast `syscall.Timespec` fields (`Sec`/`Nsec`) to `int64(...)` in `internal/backup/{archiver,collector}.go` for 32-bit `linux/arm` compatibility.
