package core

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// cloneInto uses APFS copy-on-write clones.
func cloneInto(src *os.File, dstPath string) error {
	err := unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, dstPath, unix.CLONE_NOFOLLOW)
	if err != nil {
		os.Remove(dstPath)
		return err
	}
	return os.Chmod(dstPath, 0o600)
}

// cloneRange is not offered by macOS for a file that already exists.
func cloneRange(src, dst *os.File) error { return errors.ErrUnsupported }

func sysStat(fi fs.FileInfo) (ctime int64, ino uint64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ctimespec.Nano(), st.Ino
	}
	return 0, 0
}

// cloudOnly reports iCloud-style placeholders. Reading one would download it.
func cloudOnly(fi fs.FileInfo) bool {
	const sfDataless = 0x40000000
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Flags&sfDataless != 0
}

func syncTree(string) error { return unix.Sync() }

const flushLate = false

func flushContent(*os.File) error { return nil } // syncTree covers all files at once

func startWriting(*os.File) {}

// chmodFolder changes a folder that cannot be opened for reading. It never
// follows a link.
func chmodFolder(path string, mode os.FileMode) error {
	return unix.Fchmodat(unix.AT_FDCWD, path, modeBits(mode), unix.AT_SYMLINK_NOFOLLOW)
}
