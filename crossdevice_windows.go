//go:build windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// errCrossDevice is what a rename returns when the destination is on another
// drive than the source: ERROR_NOT_SAME_DEVICE, "The system cannot move the
// file to a different disk drive."
const errCrossDevice = syscall.Errno(17)

var moveFileEx = modkernel32.NewProc("MoveFileExW")

// Both names are on the queue drive. Request a write-through publication,
// then packVisit flushes the archive itself before discarding any loose FITS.
func publishArchive(src, dst string) error {
	from, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	const moveFileWriteThrough = 0x8
	ok, _, err := moveFileEx.Call(uintptr(unsafe.Pointer(from)), uintptr(unsafe.Pointer(to)), moveFileWriteThrough)
	if ok == 0 {
		return &os.LinkError{Op: "MoveFileExW", Old: src, New: dst, Err: err}
	}
	return nil
}

// syncDir does nothing on Windows. Go cannot open a folder with the write
// access that FlushFileBuffers needs, and NTFS commits a rename through its
// own journal; finishPartialCopies at the next start covers what is missed.
func syncDir(dir string) error {
	return nil
}
