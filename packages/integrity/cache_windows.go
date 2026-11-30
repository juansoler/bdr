//go:build windows

package integrity

import (
	"os"

	"golang.org/x/sys/windows"
)

// DropFileCache fuerza el vaciado de buffers a disco en Windows.
func DropFileCache(f *os.File, offset, length int64) {
	if f == nil {
		return
	}
	_ = windows.FlushFileBuffers(windows.Handle(f.Fd()))
}
