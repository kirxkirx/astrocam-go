//go:build !linux && !darwin && !freebsd && !windows

package main

import "errors"

// diskSpaceSupported says whether diskSpace works on this system.
const diskSpaceSupported = false

// diskSpace is not implemented on this system: the free space check is
// skipped there.
func diskSpace(path string) (string, uint64, uint64, error) {
	return "", 0, 0, errors.New("free disk space cannot be checked on this system")
}
