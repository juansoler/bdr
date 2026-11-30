//go:build darwin

package integrity

import (
	"os"

	"golang.org/x/sys/unix"
)

// DropFileCache activa F_NOCACHE en macOS para evitar lecturas desde page cache.
func DropFileCache(f *os.File, offset, length int64) {
	if f == nil {
		return
	}
	_, _ = unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1)
}
