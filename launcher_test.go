package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const launcherTestEnv = "ASTROCAM_LAUNCHER_TEST_PROCESS"

var workerConsoleError = func() error { return nil }

func TestMain(m *testing.M) {
	if os.Getenv(launcherTestEnv) != "1" {
		os.Exit(m.Run())
	}
	if !isTestLauncher() {
		// Mark each actual worker and let the test stop it, even if the
		// launcher breaks before reporting its PID.
		dir := filepath.Dir(os.Args[0])
		var diagnostic string
		if err := workerConsoleError(); err != nil {
			diagnostic = err.Error()
		}
		marker := filepath.Join(dir, fmt.Sprintf("test-worker-%d", os.Getpid()))
		if err := os.WriteFile(marker, []byte(diagnostic), 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		go func() {
			deadline := time.Now().Add(2 * time.Minute)
			stop := filepath.Join(dir, "test-stop")
			for time.Now().Before(deadline) {
				if _, err := os.Stat(stop); err == nil {
					os.Exit(0)
				}
				time.Sleep(25 * time.Millisecond)
			}
			os.Exit(1)
		}()
	}
	main()
}

func isTestLauncher() bool {
	for _, arg := range os.Args[1:] {
		if arg == "--ensure-running" {
			return true
		}
	}
	return false
}

func TestEnsureRunningUsesOneCompatibleWorker(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "AstroCam install")
	camera := filepath.Join(dir, "camera")
	if err := os.MkdirAll(camera, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(testExe)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, filepath.Base(testExe))
	write(exe, binary, 0700)
	config := fmt.Sprintf("SAI_SERVER=http://127.0.0.1:1/upload.py\nSAI_ARCHIVE_MODE=zip\nSAI_CAMERA_DIRECTORY=%s\n", camera)
	write(filepath.Join(dir, "config.env"), []byte(config), 0600)
	write(filepath.Join(dir, "areas.txt"), []byte("Field\n"), 0600)

	mainLock := filepath.Join(dir, "astrocam.lock")
	// Simulate a previous uploader in its last moments: it still owns the
	// installation but has already released its readiness lock.
	previous, err := acquireFileLock(mainLock)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.release()
	t.Cleanup(func() {
		write(filepath.Join(dir, "test-stop"), nil, 0600)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			busy, err := lockHeld(mainLock)
			if err != nil {
				t.Error(err)
				return
			}
			if !busy {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Error("worker kept its lock after the test ended")
	})

	ctx, cancel := context.WithTimeout(context.Background(), startupTimeout+5*time.Second)
	defer cancel()
	launcher := func(extra ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, append([]string{"--ensure-running"}, extra...)...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), launcherTestEnv+"=1")
		// An incorrectly attached worker must not leave our output pipes open.
		cmd.WaitDelay = time.Second
		return cmd
	}
	const deleteFlag = "--delete-packed-images"
	var outputs [3]bytes.Buffer
	var launches [3]*exec.Cmd
	for i := range launches {
		launches[i] = launcher(deleteFlag)
		launches[i].Stdout, launches[i].Stderr = &outputs[i], &outputs[i]
		if err := launches[i].Start(); err != nil {
			for _, started := range launches[:i] {
				_ = started.Wait()
			}
			t.Fatal(err)
		}
	}
	// Wait until a launcher is actively checking for readiness before the
	// previous uploader exits. The waiting launcher must take over this run.
	for !exists(readyLockPath(dir, false)) && ctx.Err() == nil {
		time.Sleep(startupPoll)
	}
	previous.release()
	started, alreadyRunning := 0, 0
	for i, cmd := range launches {
		if err := cmd.Wait(); err != nil {
			t.Errorf("compatible launch %d failed: %v\n%s", i, err, &outputs[i])
		}
		out := outputs[i].String()
		started += strings.Count(out, "AstroCam started (PID ")
		alreadyRunning += strings.Count(out, "already running with the requested settings")
	}
	if started != 1 || alreadyRunning != 2 {
		t.Errorf("got %d starts and %d duplicate successes, want one start and two duplicate successes", started, alreadyRunning)
	}
	if busy, err := lockHeld(mainLock); err != nil || !busy {
		t.Fatalf("worker did not survive after the launchers exited: busy=%t, error=%v", busy, err)
	}
	if out, err := launcher().CombinedOutput(); err == nil || !strings.Contains(string(out), "already running with --delete-packed-images=true") {
		t.Errorf("different mode did not return the expected error: %v\n%s", err, out)
	}
	markers, err := filepath.Glob(filepath.Join(dir, "test-worker-*"))
	if err != nil || len(markers) != 1 {
		t.Fatalf("expected one worker process, got %v: %v", markers, err)
	}
	if diagnostic, err := os.ReadFile(markers[0]); err != nil || len(diagnostic) != 0 {
		t.Errorf("worker console check failed: %v %s", err, diagnostic)
	}
}
