//go:build !unix

package proxmox

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// FileLock holds an exclusive lockfile on non-Unix platforms (for tests/cross-build).
type FileLock struct {
	file *os.File
	path string
}

// AcquireLock creates an exclusive lockfile at path using O_CREATE|O_EXCL.
func AcquireLock(path string) (*FileLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return nil, fmt.Errorf("another bdr-agent pve operation is already running (lock: %s)", path)
		}
		return nil, fmt.Errorf("open lockfile %s: %w", path, err)
	}
	_, _ = f.WriteString(strconv.Itoa(os.Getpid()) + "\n")
	return &FileLock{file: f, path: path}, nil
}

// Release closes and removes the lockfile.
func (l *FileLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	_ = os.Remove(l.path)
	return err
}
