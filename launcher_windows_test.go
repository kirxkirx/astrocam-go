//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
)

func init() {
	workerConsoleError = func() error {
		for _, stream := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
			var mode uint32
			if err := syscall.GetConsoleMode(syscall.Handle(stream.Fd()), &mode); err != nil {
				return fmt.Errorf("%s is not connected to the worker console: %w", stream.Name(), err)
			}
		}
		return nil
	}
}
