package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

func cleanupVisit(t *testing.T) (*AstroCam, []candidate) {
	t.Helper()
	cfg := &Config{CameraDirectory: t.TempDir(), ProcessedDirectory: t.TempDir(), Count: 2}
	ac := testCam(t, cfg, []string{"A-01"})
	ac.tempDirectory = t.TempDir()
	ac.zipCompressed = true
	ac.deletePackedImages = true
	first := fitsFile(t, cfg.CameraDirectory, "A-01_2026-11-22_23-10-00_0001.fits")
	second := fitsFile(t, cfg.CameraDirectory, "A-01_2026-11-22_23-10-40_0002.fits")
	return ac, pairVisit(t, first, second)
}

func frameContents(t *testing.T, visit []candidate) map[string][]byte {
	t.Helper()
	want := make(map[string][]byte)
	for _, c := range visit {
		data, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}
		want[c.name] = data
	}
	return want
}

func checkPackedFrames(t *testing.T, path string, want map[string][]byte) {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	if len(z.File) != len(want) {
		t.Fatalf("%s holds %d members, want %d", path, len(z.File), len(want))
	}
	seen := make(map[string]bool)
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || seen[f.Name] || !bytes.Equal(got, want[f.Name]) {
			t.Fatalf("unexpected archive member %q (%d bytes, read error %v)", f.Name, len(got), err)
		}
		seen[f.Name] = true
	}
}

func withArchiveFlush(t *testing.T, f func(string) error) {
	t.Helper()
	previous := flushArchive
	flushArchive = f
	t.Cleanup(func() { flushArchive = previous })
}

func TestDeletePackedImagesOnlyAppliesToThisVisit(t *testing.T) {
	for _, tc := range []struct {
		name                string
		cleanup, crossDrive bool
	}{
		{"default", false, false},
		{"enabled", true, false},
		{"enabled across drives", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ac, visit := cleanupVisit(t)
			ac.deletePackedImages = tc.cleanup
			if tc.crossDrive {
				failRenames(t, errCrossDevice)
			}
			old := fitsFile(t, ac.config.ProcessedDirectory, "previous-night.fits")
			other := fitsFile(t, ac.config.CameraDirectory, "unrelated.fits")
			want := frameContents(t, visit)
			archive, err := ac.packVisit("A-01", visit)
			if err != nil {
				t.Fatal(err)
			}
			checkPackedFrames(t, archive, want)
			for _, c := range visit {
				if exists(c.path) || exists(filepath.Join(ac.config.ProcessedDirectory, c.name)) == tc.cleanup {
					t.Errorf("unexpected loose copies for %s (cleanup=%t)", c.name, tc.cleanup)
				}
			}
			if !exists(old) || !exists(other) {
				t.Error("packing a visit removed an unrelated FITS file")
			}
		})
	}
}

func TestCleanupKeepsLooseFilesIfArchiveCannotBeFlushed(t *testing.T) {
	ac, visit := cleanupVisit(t)
	want := frameContents(t, visit)
	withArchiveFlush(t, func(string) error { return errors.New("disk flush failed") })
	archive, err := ac.packVisit("A-01", visit)
	if err != nil {
		t.Fatal(err)
	}
	checkPackedFrames(t, archive, want)
	for _, c := range visit {
		data, err := os.ReadFile(c.path)
		if err != nil || !bytes.Equal(data, want[c.name]) {
			t.Errorf("%s missing from camera after flush failure: %v", c.name, err)
		}
	}
}

func TestDeletePackedImagesWithRAR(t *testing.T) {
	rar, ok := findRARExecutable()
	if !ok {
		t.Skip("RAR is not installed")
	}
	ac, visit := cleanupVisit(t)
	ac.useRAR, ac.rarPath, ac.archiveExt = true, rar, ".rar"
	want := frameContents(t, visit)
	archive, err := ac.packVisit("A-01", visit)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range visit {
		data, err := exec.Command(rar, "p", "-inul", archive, c.name).Output()
		if err != nil || !bytes.Equal(data, want[c.name]) {
			t.Fatalf("RAR did not preserve %s: %v", c.name, err)
		}
		if exists(c.path) || exists(filepath.Join(ac.config.ProcessedDirectory, c.name)) {
			t.Fatalf("loose file %s was retained after packing", c.name)
		}
	}
}

func TestCleanupRejectsFileChangedSinceScan(t *testing.T) {
	ac, visit := cleanupVisit(t)
	if err := os.WriteFile(visit[0].path, []byte("partial frame"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ac.packVisit("A-01", visit); err == nil {
		t.Fatal("packed a truncated replacement using the previous scan")
	}
	archives, err := ac.getArchiveFiles()
	if err != nil || len(archives) != 0 || !exists(visit[0].path) || !exists(visit[1].path) {
		t.Fatalf("changed visit lost loose files or published an archive: %v, %v", archives, err)
	}
}

func TestCleanupKeepsReplacementAndOriginalArchive(t *testing.T) {
	ac, visit := cleanupVisit(t)
	noMoveRetryDelay(t)
	want := frameContents(t, visit)
	// A new exposure takes the same pathname between packing and moving.
	// A simultaneous flush failure must also preserve the identity check.
	withArchiveFlush(t, func(string) error {
		if err := os.Rename(visit[0].path, visit[0].path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(visit[0].path, []byte("new exposure"), 0644); err != nil {
			t.Fatal(err)
		}
		return errors.New("flush failed")
	})
	archive, err := ac.packVisit("A-01", visit)
	if err != nil {
		t.Fatal(err)
	}
	checkPackedFrames(t, archive, want)
	data, err := os.ReadFile(visit[0].path)
	if err != nil || string(data) != "new exposure" {
		t.Fatalf("new camera exposure was moved or deleted: %q, %v", data, err)
	}
}

func TestCleanupKeepsSingleArchiveWhenNoMovesSucceed(t *testing.T) {
	ac, visit := cleanupVisit(t)
	noMoveRetryDelay(t)
	failRenames(t, os.ErrPermission)
	want := frameContents(t, visit)
	for i := 0; i < 4; i++ {
		ac.makeJobForAreas()
	}
	archives, err := ac.getArchiveFiles()
	if err != nil || len(archives) != 1 {
		t.Fatalf("want one eligible archive across repeated scans, got %v, %v", archives, err)
	}
	checkPackedFrames(t, archives[0], want)
	for _, c := range visit {
		if !exists(c.path) {
			t.Errorf("failed move removed %s", c.path)
		}
	}
}

func TestCleanupPreservesExistingProcessedNames(t *testing.T) {
	ac, visit := cleanupVisit(t)
	noMoveRetryDelay(t)
	collision := filepath.Join(ac.config.ProcessedDirectory, visit[0].name)
	if err := os.WriteFile(collision, []byte("previous night"), 0644); err != nil {
		t.Fatal(err)
	}
	want := frameContents(t, visit)
	archive, err := ac.packVisit("A-01", visit)
	if err != nil {
		t.Fatal(err)
	}
	checkPackedFrames(t, archive, want)
	data, err := os.ReadFile(collision)
	if err != nil || string(data) != "previous night" || !exists(visit[0].path) {
		t.Fatalf("collision disturbed either FITS: %q, %v", data, err)
	}
}

func TestCleanupPreservesCrossDriveCopyIfCameraFileIsLocked(t *testing.T) {
	ac, visit := cleanupVisit(t)
	failRenames(t, errCrossDevice)
	if runtime.GOOS == "windows" {
		// A reader without FILE_SHARE_DELETE keeps the camera original in place.
		f, err := os.Open(visit[0].path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
	} else {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory write permissions")
		}
		if err := os.Chmod(ac.config.CameraDirectory, 0555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(ac.config.CameraDirectory, 0755) })
	}
	want := frameContents(t, visit)
	archive, err := ac.packVisit("A-01", visit)
	if err != nil {
		t.Fatal(err)
	}
	checkPackedFrames(t, archive, want)
	if !exists(visit[0].path) || !exists(filepath.Join(ac.config.ProcessedDirectory, visit[0].name)) {
		t.Fatal("the locked original and its processed copy must both remain")
	}
}

func TestCleanupRescansReplacementDuringCrossDriveMove(t *testing.T) {
	ac, visit := cleanupVisit(t)
	src := visit[0].path
	original, err := imageFileInfo(src)
	if err != nil {
		t.Fatal(err)
	}
	// The processed copy has just been published. The camera reuses its
	// original filename before the uploader can finish the move.
	dst := fitsFile(t, ac.config.ProcessedDirectory, visit[0].name)
	processed, err := imageFileInfo(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(src, src+".previous"); err != nil {
		t.Fatal(err)
	}
	fitsFile(t, ac.config.CameraDirectory, visit[0].name)
	if _, err := finishPackedCopy(src, dst, original, processed); !errors.Is(err, errPackedImageChanged) {
		t.Fatalf("want changed camera file, got %v", err)
	}
	if !exists(src) || exists(dst) {
		t.Fatal("the replacement must remain in the camera and its old processed name must be free")
	}
	ac.scanDir(ac.config.CameraDirectory, ac.stamps)
	ready := ac.scanDir(ac.config.CameraDirectory, make(map[string]fileStamp)).ready["A-01"]
	if len(ready) != len(visit) {
		t.Fatalf("expected both exposures in the next scan, got %v", names(ready))
	}
}

func TestCleanupQueueSurvivesIncompleteAcknowledgmentAndRestart(t *testing.T) {
	var attempts int32
	padding := strings.Repeat(" ", 128*1024)
	_, ac := startServer(t, say(200, statusOK), func(w http.ResponseWriter, r *http.Request) {
		switch atomic.AddInt32(&attempts, 1) {
		case 1:
			w.Header().Set("Content-Length", "999")
			_, _ = io.WriteString(w, uploadOK)
		case 2:
			_, _ = io.WriteString(w, uploadOK+padding+"UNMW_STATUS:ERROR processing failed")
		default:
			_, _ = io.WriteString(w, padding+"UNMW_STATUS:WARNING low disk space. Upload successful"+padding)
		}
	})
	// Each fresh worker scans the same on-disk queue with no prior state.
	path := queueArchive(t, ac, "visit.zip")
	for attempt := 1; attempt <= 3; attempt++ {
		fresh := testCam(t, ac.config, ac.areas)
		fresh.tempDirectory = ac.tempDirectory
		fresh.deletePackedImages = true
		out := captureStdout(t, fresh.uploadPhase)
		if exists(path) != (attempt < 3) {
			t.Fatalf("after upload attempt %d: archive present = %t", attempt, exists(path))
		}
		if attempt == 2 && !strings.Contains(out, "UNMW_STATUS:ERROR processing failed") {
			t.Errorf("missing the late rejection in the log: %s", out)
		}
		if attempt == 3 && !strings.Contains(out, "WARNING from server: UNMW_STATUS:WARNING low disk space") {
			t.Errorf("missing the late warning in the log: %s", out)
		}
	}
}

func TestUploadReplyMarkersAcrossReads(t *testing.T) {
	for _, tc := range []struct {
		body               string
		confirmed, warning bool
	}{
		{"UNMW_STATUS:OK", true, false},
		{"Upload successful UNMW_STATUS:WARNING", true, true},
		{"Upload successful UNMW_STATUS:ERROR", false, false},
		{"UNMW_STATUS:ERROR UNMW_STATUS:OK", false, false},
	} {
		r := iotest.OneByteReader(strings.NewReader(tc.body))
		confirmed, warning, _, err := readUploadReply(r)
		if err != nil || confirmed != tc.confirmed || warning != tc.warning {
			t.Errorf("%q: confirmed=%t, warning=%t, err=%v", tc.body, confirmed, warning, err)
		}
	}
}

func TestCleanupRechecksTheScannedFITS(t *testing.T) {
	for _, change := range []string{"new file with identical metadata", "rewritten observation time"} {
		t.Run(change, func(t *testing.T) {
			ac, frames := cleanupVisit(t)
			data, err := os.ReadFile(frames[0].path)
			if err != nil {
				t.Fatal(err)
			}
			// Give both frames a DATE-OBS used to select this visit.
			copy(data[3*80:], "DATE-OBS= '2026-11-22T23:10:00'")
			copy(data[4*80:], "END")
			for _, frame := range frames {
				if err := os.WriteFile(frame.path, data, 0644); err != nil {
					t.Fatal(err)
				}
			}
			stamps := make(map[string]fileStamp)
			ac.scanDir(ac.config.CameraDirectory, stamps)
			ac.stamps = stamps
			ready := ac.scanDir(ac.config.CameraDirectory, make(map[string]fileStamp)).ready["A-01"]
			resolveFrameTimes(ready)
			visit := selectVisit(ready, ac.config.Count, visitGap)
			if len(visit) != 2 || !visit[0].hasObs || !visit[1].hasObs {
				t.Fatalf("expected two complete frames with observation times, got %v", visit)
			}

			frame := visit[0]
			if change == "new file with identical metadata" {
				if err := os.Rename(frame.path, frame.path+".original"); err != nil {
					t.Fatal(err)
				}
			} else {
				copy(data[3*80:], "DATE-OBS= '2026-11-25T23:10:00'")
			}
			if err := os.WriteFile(frame.path, data, 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(frame.path, frame.mtime, frame.mtime); err != nil {
				t.Fatal(err)
			}
			if _, err := ac.packVisit("A-01", visit); err == nil {
				t.Fatal("packed a file that no longer matches the scan")
			}
			archives, err := ac.getArchiveFiles()
			if err != nil || len(archives) != 0 || !exists(frame.path) || !exists(visit[1].path) {
				t.Fatalf("expected both loose frames and an empty queue, got archives %v, error %v", archives, err)
			}
		})
	}
}
