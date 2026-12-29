package core

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// cloneInto makes dst share src's blocks (Btrfs, XFS with reflink, bcachefs).
// It fails quickly on filesystems without copy-on-write; callers then copy.
func cloneInto(src *os.File, dstPath string) error {
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dstPath)
	}
	return err
}

// cloneRange fills an empty, open file with src's blocks.
func cloneRange(src, dst *os.File) error { return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) }

func sysStat(fi fs.FileInfo) (ctime int64, ino uint64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ctim.Nano(), st.Ino
	}
	return 0, 0
}

func cloudOnly(fs.FileInfo) bool { return false }

// syncTree flushes everything written on the filesystem that holds dir.
func syncTree(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return unix.Syncfs(int(d.Fd()))
}

const syncEachFile = false
