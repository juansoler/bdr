//go:build !linux && !darwin && !windows

package integrity

import "os"

// DropFileCache es no-op en plataformas sin API dedicada.
func DropFileCache(f *os.File, offset, length int64) {}
