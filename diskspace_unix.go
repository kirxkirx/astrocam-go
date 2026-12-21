//go:build linux || darwin || freebsd

package main

import (
	"fmt"
	"syscall"
)

// diskSpaceSupported says whether diskSpace works on this system.
const diskSpaceSupported = true

// diskSpace reports on the filesystem that holds path: a name that is the same
// for every path on it, the space this user may still write there, and its
// size, both in bytes. statfs gives the same figures as df.
func diskSpace(path string) (string, uint64, uint64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return "", 0, 0, err
	}
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return "", 0, 0, err
	}
	// The field types differ between systems. On FreeBSD the available count
	// is signed and goes below zero once the space reserved for root is in use.
	avail := int64(fs.Bavail)
	if avail < 0 {
		avail = 0
	}
	blockSize := uint64(fs.Bsize)
	return fmt.Sprintf("device %d", uint64(st.Dev)), uint64(avail) * blockSize, uint64(fs.Blocks) * blockSize, nil
}
