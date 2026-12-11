//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func launchWorker(exe string, args []string) (*os.Process, error) {
	app, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	dir, err := syscall.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return nil, err
	}
	words := []string{syscall.EscapeArg(exe)}
	for _, arg := range args {
		words = append(words, syscall.EscapeArg(arg))
	}
	command, err := syscall.UTF16PtrFromString(strings.Join(words, " "))
	if err != nil {
		return nil, err
	}
	// Leave STARTF_USESTDHANDLES unset. Windows then attaches all three
	// streams to the new console, including input for the operator's Ctrl+C.
	const createNewConsole = 0x10
	var startup syscall.StartupInfo
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var proc syscall.ProcessInformation
	if err := syscall.CreateProcess(app, command, nil, nil, false, createNewConsole, nil, dir, &startup, &proc); err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(proc.Thread)
	defer syscall.CloseHandle(proc.Process)
	return os.FindProcess(int(proc.ProcessId))
}
