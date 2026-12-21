//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// diskSpaceSupported says that diskSpace works on this system.
const diskSpaceSupported = true

var (
	procGetDiskFreeSpaceExW = modkernel32.NewProc("GetDiskFreeSpaceExW")
	procGetVolumePathNameW  = modkernel32.NewProc("GetVolumePathNameW")
)

// diskSpace reports on the drive that holds path: its name ("C:\", or the
// share of a network path), the space this user may still write there (disk
// quotas included), and its size, both in bytes.
func diskSpace(path string) (string, uint64, uint64, error) {
	// GetDiskFreeSpaceExW wants an existing folder; say so plainly otherwise,
	// as statfs does on the other systems.
	if _, err := os.Stat(path); err != nil {
		return "", 0, 0, err
	}
	// A UNC path must end in a backslash; any other folder may.
	dir := path
	if !strings.HasSuffix(dir, `\`) && !strings.HasSuffix(dir, "/") {
		dir += `\`
	}
	name, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return "", 0, 0, err
	}
	var freeToCaller, total, totalFree uint64
	ok, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&freeToCaller)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)))
	if ok == 0 {
		return "", 0, 0, callErr
	}
	return volumeName(path), freeToCaller, total, nil
}

// volumeName is the root of the drive or share that holds path, upper case so
// that two spellings of one drive compare equal.
func volumeName(path string) string {
	name, err := syscall.UTF16PtrFromString(path)
	if err == nil {
		buf := make([]uint16, 1024)
		ok, _, _ := procGetVolumePathNameW.Call(
			uintptr(unsafe.Pointer(name)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)))
		if ok != 0 {
			return strings.ToUpper(syscall.UTF16ToString(buf))
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return strings.ToUpper(filepath.VolumeName(path)) + `\`
}
