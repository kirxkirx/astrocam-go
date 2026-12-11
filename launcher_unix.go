//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func launchWorker(exe string, args []string) (*os.Process, error) {
	dir := filepath.Dir(exe)
	output, err := os.OpenFile(filepath.Join(dir, "astrocam.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	defer output.Close()
	input, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	return os.StartProcess(exe, append([]string{exe}, args...), &os.ProcAttr{
		Dir: dir, Files: []*os.File{input, output, output},
		Sys: &syscall.SysProcAttr{Setsid: true},
	})
}
