package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

var errLockBusy = errors.New("another instance of astrocam-go is already running")

const startupTimeout = 10 * time.Second
const startupPoll = 50 * time.Millisecond

// A ready lock is held by the initialized worker, including a manually started
// one. The OS releases it on exit. An empty file left by a crash says nothing.
func readyLockPath(dir string, deletePacked bool) string {
	if deletePacked {
		return filepath.Join(dir, "astrocam-ready-delete.lock")
	}
	return filepath.Join(dir, "astrocam-ready-keep.lock")
}

func lockHeld(path string) (bool, error) {
	lock, err := acquireFileLock(path)
	if errors.Is(err, errLockBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	lock.release()
	return false, nil
}

func lockBefore(path string, deadline time.Time) (*fileLock, error) {
	for {
		lock, err := acquireFileLock(path)
		if !errors.Is(err, errLockBusy) {
			return lock, err
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("timed out waiting for %s: %w", path, err)
		}
		time.Sleep(startupPoll)
	}
}

// NINA and the worker may start in different working directories. Validate
// the installation's own configuration without waiting for the network.
func startConfiguredWorker(exe string, deletePacked bool) (*os.Process, error) {
	configPath := filepath.Join(filepath.Dir(exe), "config.env")
	if _, err := os.Stat(configPath); err != nil {
		return nil, fmt.Errorf("could not use the uploader configuration: %w", err)
	}
	server, err := url.Parse(readConfig(configPath).Server)
	if err != nil || server.Host == "" || (server.Scheme != "http" && server.Scheme != "https") {
		return nil, fmt.Errorf("set SAI_SERVER to an HTTP or HTTPS upload address in %s", configPath)
	}
	var args []string
	if deletePacked {
		args = append(args, "--delete-packed-images")
	}
	worker, err := launchWorker(exe, args)
	if err != nil {
		return nil, fmt.Errorf("could not launch AstroCam: %w", err)
	}
	return worker, nil
}

// Only launchers take the start lock. It prevents two simultaneous nightly
// starts from opening two consoles while the first worker is initializing.
func ensureRunning(exe string, deletePacked bool) error {
	dir := filepath.Dir(exe)
	deadline := time.Now().Add(startupTimeout)
	startLock, err := lockBefore(filepath.Join(dir, "astrocam-start.lock"), deadline)
	if err != nil {
		return err
	}
	defer startLock.release()

	mainLock := filepath.Join(dir, "astrocam.lock")
	var startedPID int
	var exited chan struct{}
	for {
		ready, err := lockHeld(readyLockPath(dir, deletePacked))
		if err != nil {
			return err
		}
		if ready {
			if startedPID != 0 {
				fmt.Printf("AstroCam started (PID %d).\n", startedPID)
			} else {
				fmt.Println("AstroCam is already running with the requested settings.")
			}
			return nil
		}
		otherMode, err := lockHeld(readyLockPath(dir, !deletePacked))
		if err != nil {
			return err
		}
		if otherMode {
			return fmt.Errorf("AstroCam is already running with --delete-packed-images=%t. Restart it once to change this setting", !deletePacked)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("AstroCam did not confirm startup within %s. Check its console. An older or test-mode worker needs to be stopped once", startupTimeout)
		}
		if exited == nil {
			busy, err := lockHeld(mainLock)
			if err != nil {
				return err
			}
			if !busy {
				worker, err := startConfiguredWorker(exe, deletePacked)
				if err != nil {
					return err
				}
				startedPID = worker.Pid
				exited = make(chan struct{})
				go func(done chan struct{}) {
					_, _ = worker.Wait()
					close(done)
				}(exited)
			}
		}
		select {
		case <-exited:
			// A foreground operator may have won the startup race.
			busy, err := lockHeld(mainLock)
			if err != nil {
				return err
			}
			if !busy {
				return errors.New("AstroCam exited during startup; see astrocam-startup.log")
			}
			exited = nil
			startedPID = 0
		case <-time.After(startupPoll):
		}
	}
}

func recordStartupError(dir string, err error) {
	f, openErr := os.OpenFile(filepath.Join(dir, "astrocam-startup.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if openErr == nil {
		fmt.Fprintf(f, "%s %v\n", time.Now().Format(time.RFC3339), err)
		f.Close()
	}
}
