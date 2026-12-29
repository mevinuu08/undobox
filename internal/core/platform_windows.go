package core

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const openNoFollow = 0

const badInName = "/\\:\x00"

func ownership(fs.FileInfo) (mine, myGroup bool) { return true, true }

func hardLinks(fs.FileInfo) uint64 { return 1 }

func chmodFolder(path string, mode os.FileMode) error { return os.Chmod(path, mode) }

// cloneInto uses block cloning, which ReFS and Dev Drive support. NTFS does
// not, so callers fall back to a plain copy there.
func cloneInto(src *os.File, dstPath string) error {
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	err = cloneRange(src, dst)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dstPath)
	}
	return err
}

// cloneRange fills an empty, open file with src's blocks.
func cloneRange(src, dst *os.File) error {
	const (
		fsctlDuplicateExtents = 0x00098344
		fsctlGetIntegrity     = 0x0009027C
	)
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	// Only ReFS answers this call; it also reports the cluster size.
	var integ struct {
		Checksum, Reserved    uint16
		Flags, Chunk, Cluster uint32
	}
	var n uint32
	if err := windows.DeviceIoControl(windows.Handle(src.Fd()), fsctlGetIntegrity, nil, 0,
		(*byte)(unsafe.Pointer(&integ)), uint32(unsafe.Sizeof(integ)), &n, nil); err != nil {
		return err
	}
	if integ.Cluster == 0 {
		return errors.New("no cluster size")
	}
	if err := dst.Truncate(fi.Size()); err != nil {
		return err
	}
	cluster := int64(integ.Cluster)
	end := (fi.Size() + cluster - 1) / cluster * cluster
	const step = int64(1) << 30
	for off := int64(0); off < end; off += step {
		arg := struct {
			Src                 windows.Handle
			SrcOff, DstOff, Len int64
		}{windows.Handle(src.Fd()), off, off, min(step, end-off)}
		if err := windows.DeviceIoControl(windows.Handle(dst.Fd()), fsctlDuplicateExtents,
			(*byte)(unsafe.Pointer(&arg)), uint32(unsafe.Sizeof(arg)), nil, 0, &n, nil); err != nil {
			dst.Truncate(0)
			return err
		}
	}
	return nil
}

func sysStat(fs.FileInfo) (ctime int64, ino uint64) { return 0, 0 }

// cloudOnly reports OneDrive-style placeholders. Reading one would download it.
func cloudOnly(fi fs.FileInfo) bool {
	const recallOnOpen, recallOnDataAccess = 0x00040000, 0x00400000
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return ok && d.FileAttributes&(recallOnOpen|recallOnDataAccess) != 0
}

func tryLock(f *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return false, nil
	}
	return err == nil, err
}

func freeSpace(dir string) (free, total int64, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0, err
	}
	var avail, tot, all uint64
	err = windows.GetDiskFreeSpaceEx(p, &avail, &tot, &all)
	return int64(avail), int64(tot), err
}

func syncDir(string) error { return nil } // NTFS journals renames itself

var ntFlush = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtFlushBuffersFileEx")

// flushContent sends a file's content to the drive, but not its date and size,
// and does not make the drive empty its own cache. One full flush does that later.
func flushContent(f *os.File) error {
	const dataOnly = 1 // FLUSH_FLAGS_FILE_DATA_ONLY; NTFS and ReFS know it
	if ntFlush.Find() == nil {
		var st windows.IO_STATUS_BLOCK
		if r, _, _ := ntFlush.Call(f.Fd(), dataOnly, 0, 0, uintptr(unsafe.Pointer(&st))); r == 0 {
			return nil
		}
	}
	return f.Sync()
}

// syncTree makes the drive keep what flushContent sent to it.
func syncTree(dir string) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil // some network drives do not offer this
	}
	defer windows.CloseHandle(h)
	windows.FlushFileBuffers(h)
	return nil
}

const flushLate = true

func pidAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == 259
}

// Detach makes cmd outlive the program that starts it, with no console window.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

func startWriting(*os.File) {}
