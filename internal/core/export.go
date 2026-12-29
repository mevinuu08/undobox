package core

import (
	"os"
	"path/filepath"
)

func PidAlive(pid int) bool { return pidAlive(pid) }

func WriteAtomic(path string, b []byte, mode os.FileMode) error { return writeAtomic(path, b, mode) }

// TryLockHome takes a named lock in UndoBox's own folder without waiting.
func TryLockHome(name string) (*os.File, error) {
	h, err := ensureHome()
	if err != nil {
		return nil, err
	}
	return lockPath(filepath.Join(h, name), 0)
}
