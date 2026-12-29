package core

import (
	"fmt"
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

func flushFile(*os.File) error { return nil } // syncTree covers all files at once

// startWriting asks the disk to begin with what is written so far.
func startWriting(f *os.File) { unix.SyncFileRange(int(f.Fd()), 0, 0, unix.SYNC_FILE_RANGE_WRITE) }

// chmodFolder changes a folder that cannot be opened for reading. It never
// follows a link.
func chmodFolder(path string, mode os.FileMode) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return os.Chmod(fmt.Sprintf("/proc/self/fd/%d", fd), mode)
}
