//go:build linux

package integrity

import (
	"os"

	"golang.org/x/sys/unix"
)

// DropFileCache solicita al kernel Linux descartar las páginas en caché de
// [offset, offset+length) para que la siguiente lectura proceda del disco físico.
func DropFileCache(f *os.File, offset, length int64) {
	if f == nil || length <= 0 {
		return
	}
	_ = unix.Fadvise(int(f.Fd()), offset, length, unix.FADV_DONTNEED)
}
