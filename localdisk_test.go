package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const gib = 1024 * 1024 * 1024

// The real measurement, on whatever system the tests run (Linux, macOS and
// Windows in CI): a folder that exists has a drive, a size and free space.
func TestDiskSpaceMeasuresAFolder(t *testing.T) {
	if !diskSpaceSupported {
		t.Skip("free disk space is not measured on this system")
	}
	dir := t.TempDir()
	volume, free, total, err := diskSpace(dir)
	if err != nil {
		t.Fatalf("diskSpace(%s): %v", dir, err)
	}
	if volume == "" || total == 0 || free > total {
		t.Errorf("diskSpace(%s) = %q, free %d, total %d", dir, volume, free, total)
	}
	// Two folders on one drive are recognised as one drive.
	sub := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	other, _, _, err := diskSpace(sub)
	if err != nil || other != volume {
		t.Errorf("a subfolder is on drive %q (%v), its parent on %q", other, err, volume)
	}
	if _, _, _, err := diskSpace(filepath.Join(dir, "missing")); err == nil {
		t.Errorf("a folder that does not exist was measured")
	}
}

// Tonight's camera folder of a dated layout may not exist yet.
func TestExistingFolderWalksUp(t *testing.T) {
	dir := t.TempDir()
	if got, err := existingFolder(filepath.Join(dir, "2026-12-21", "LIGHT")); got != dir || err != nil {
		t.Errorf("existingFolder = %q, %v, want %q", got, err, dir)
	}
	if got, err := existingFolder(""); got != "" || err != nil {
		t.Errorf("an empty path gave %q, %v", got, err)
	}
}

// Only a folder that does not exist is replaced by its parent: behind any
// other error (no permission, a share that does not answer) the parent is not
// on the same drive.
func TestExistingFolderStopsAtOtherErrors(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user cannot look into")
	}
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0755)
	if got, err := existingFolder(filepath.Join(locked, "inner", "LIGHT")); got != "" || err == nil {
		t.Errorf("existingFolder went past a folder it cannot look into: %q, %v", got, err)
	}
}

// diskCam is an AstroCam with its three folders and a fake measurement: free
// space by folder role, all on one drive unless separate is set.
func diskCam(t *testing.T, free map[string]uint64, separate bool) *AstroCam {
	t.Helper()
	root := t.TempDir()
	folders := map[string]string{}
	for _, role := range []string{"camera", "processed", "temp"} {
		folders[role] = filepath.Join(root, role)
		if err := os.MkdirAll(folders[role], 0755); err != nil {
			t.Fatal(err)
		}
	}
	ac := testCam(t, &Config{
		Count:              3,
		CameraDirectory:    folders["camera"],
		ProcessedDirectory: folders["processed"],
		LowDiskSpaceGB:     DEFAULT_LOW_DISK_SPACE_GB,
		DiskFullGB:         DEFAULT_DISK_FULL_GB,
	}, []string{"Field"})
	ac.tempDirectory = folders["temp"]
	ac.diskSpaceFunc = func(path string) (string, uint64, uint64, error) {
		for role, dir := range folders {
			if path == dir {
				volume := "one drive"
				if separate {
					volume = role + " drive"
				}
				return volume, free[role], 2000 * gib, nil
			}
		}
		return "", 0, 0, errors.New("unexpected folder " + path)
	}
	return ac
}

func setFree(free map[string]uint64, gb uint64) {
	for role := range free {
		free[role] = gb * gib
	}
}

// A warning below 100 GB, an error below 5 GB, one standing problem from start
// to end whatever its level, and a recovery only clearly above the limit.
func TestLocalDiskConditionLevels(t *testing.T) {
	free := map[string]uint64{"camera": 0, "processed": 0, "temp": 0}
	ac := diskCam(t, free, false)

	setFree(free, 500)
	out := captureStdout(t, ac.checkLocalDisk)
	if ac.hasCondition(conditionLocalDisk) || out != "" {
		t.Fatalf("500 GB free raised a problem: %q", out)
	}
	if got := ac.localDiskSentence(); got != "Disk: 500.0 GB free." {
		t.Errorf("status sentence %q", got)
	}

	setFree(free, 60)
	ac.checkLocalDisk()
	cond := ac.conditions[conditionLocalDisk]
	if cond == nil || cond.severity != "WARNING" || cond.reason != "Low disk space on the computer controlling the camera" {
		t.Fatalf("60 GB free: %+v", cond)
	}
	if !strings.Contains(cond.detail, "camera, processed and temp folders") ||
		!strings.Contains(cond.detail, "60.0 GB free of 2000.0 GB") {
		t.Errorf("detail does not say where and how much: %q", cond.detail)
	}
	since := cond.since.Add(-time.Hour)
	cond.since = since

	setFree(free, 3)
	ac.checkLocalDisk()
	cond = ac.conditions[conditionLocalDisk]
	if cond.severity != "ERROR" || !cond.since.Equal(since) || !strings.Contains(cond.action, "NOW") {
		t.Errorf("3 GB free: %+v", cond)
	}

	setFree(free, 50)
	ac.checkLocalDisk()
	if cond = ac.conditions[conditionLocalDisk]; cond.severity != "WARNING" || !cond.since.Equal(since) {
		t.Errorf("back to 50 GB free: %+v", cond)
	}

	// Just above the warning limit is not over yet.
	setFree(free, 105)
	out = captureStdout(t, ac.checkLocalDisk)
	if !ac.hasCondition(conditionLocalDisk) || strings.Contains(out, "RESOLVED") {
		t.Errorf("105 GB free already resolved: %q", out)
	}

	// Exactly a tenth above the limit is not over yet either; one byte more is.
	setFree(free, 110)
	ac.checkLocalDisk()
	if !ac.hasCondition(conditionLocalDisk) {
		t.Errorf("110 GB free already resolved")
	}
	for role := range free {
		free[role] = 110*gib + 1
	}
	captureStdout(t, ac.checkLocalDisk)
	if ac.hasCondition(conditionLocalDisk) {
		t.Errorf("110 GB and a byte free still a problem")
	}

	setFree(free, 60)
	ac.checkLocalDisk()
	setFree(free, 120)
	out = captureStdout(t, ac.checkLocalDisk)
	if ac.hasCondition(conditionLocalDisk) || !strings.Contains(out, "RESOLVED: "+localDiskReason) ||
		!strings.Contains(out, "120.0 GB free again") {
		t.Errorf("120 GB free: condition %v, output %q", ac.hasCondition(conditionLocalDisk), out)
	}
}

// Separate drives are each shown, and the lowest one decides.
func TestLocalDiskSeparateDrives(t *testing.T) {
	free := map[string]uint64{"camera": 800 * gib, "processed": 800 * gib, "temp": 40 * gib}
	ac := diskCam(t, free, true)
	ac.checkLocalDisk()
	if got, want := ac.localDiskSentence(),
		"Disks: 800.0 GB free (camera), 800.0 GB free (processed), 40.0 GB free (temp)."; got != want {
		t.Errorf("status sentence %q, want %q", got, want)
	}
	cond := ac.conditions[conditionLocalDisk]
	if cond == nil || cond.severity != "WARNING" || !strings.Contains(cond.detail, "temp folder (") {
		t.Errorf("a low temp drive was not reported: %+v", cond)
	}
}

// A drive that was short of space and can no longer be measured is not taken
// for one that has recovered.
func TestLocalDiskNoRecoveryWhileADriveIsNotMeasured(t *testing.T) {
	free := map[string]uint64{"camera": 2 * gib, "processed": 500 * gib, "temp": 500 * gib}
	ac := diskCam(t, free, true)
	ac.checkLocalDisk()
	if cond := ac.conditions[conditionLocalDisk]; cond == nil || cond.severity != "ERROR" {
		t.Fatalf("2 GB on the camera drive: %+v", cond)
	}
	fake := ac.diskSpaceFunc
	ac.diskSpaceFunc = func(path string) (string, uint64, uint64, error) {
		if strings.HasSuffix(path, "camera") {
			return "", 0, 0, errors.New("the share does not answer")
		}
		return fake(path)
	}
	out := captureStdout(t, ac.checkLocalDisk)
	if !ac.hasCondition(conditionLocalDisk) || strings.Contains(out, "RESOLVED") {
		t.Errorf("resolved while the short drive was not measured: %q", out)
	}
	// Nor is an ERROR made a WARNING by a drive that has room.
	free["processed"] = 40 * gib
	ac.checkLocalDisk()
	if cond := ac.conditions[conditionLocalDisk]; cond == nil || cond.severity != "ERROR" {
		t.Errorf("downgraded while the short drive was not measured: %+v", cond)
	}
	// A worse drive that is measured still makes it worse.
	free["processed"] = 1 * gib
	ac.checkLocalDisk()
	if cond := ac.conditions[conditionLocalDisk]; cond == nil || !strings.Contains(cond.detail, "1.0 GB free") {
		t.Errorf("a measured drive with 1 GB was not taken up: %+v", cond)
	}
	ac.diskSpaceFunc = fake
	free["processed"] = 500 * gib
	free["camera"] = 500 * gib
	if out := captureStdout(t, ac.checkLocalDisk); ac.hasCondition(conditionLocalDisk) || !strings.Contains(out, "RESOLVED") {
		t.Errorf("not resolved once every drive has room: %q", out)
	}
}

// Two folders found on one drive keep the lower of their figures.
func TestLocalDiskOneDriveKeepsTheLowerFigure(t *testing.T) {
	free := map[string]uint64{"camera": 300 * gib, "processed": 40 * gib, "temp": 300 * gib}
	ac := diskCam(t, free, false)
	ac.checkLocalDisk()
	if got := ac.localDiskSentence(); got != "Disk: 40.0 GB free." {
		t.Errorf("status sentence %q", got)
	}
}

// A drive that takes long to answer does not hold up the cycle: the result is
// taken up by a later one, and no second measurement is started meanwhile.
func TestLocalDiskSlowMeasurementDoesNotBlock(t *testing.T) {
	saved := localDiskWait
	defer func() { localDiskWait = saved }()

	free := map[string]uint64{"camera": 40 * gib, "processed": 40 * gib, "temp": 40 * gib}
	ac := diskCam(t, free, false)
	fake := ac.diskSpaceFunc
	release := make(chan struct{})
	calls := make(chan string, 10)
	ac.diskSpaceFunc = func(path string) (string, uint64, uint64, error) {
		calls <- path
		<-release
		return fake(path)
	}
	localDiskWait = 20 * time.Millisecond
	out := captureStdout(t, func() {
		ac.checkLocalDisk()
		// The measurement has started and is stuck in its first drive.
		select {
		case <-calls:
		case <-time.After(10 * time.Second):
			t.Fatal("the measurement never started")
		}
		ac.checkLocalDisk()
	})
	if strings.Count(out, "takes longer than") != 1 || ac.localDisks != nil || ac.hasCondition(conditionLocalDisk) {
		t.Errorf("while measuring: output %q, disks %v", out, ac.localDisks)
	}
	close(release)
	localDiskWait = 10 * time.Second // the late result is there at once; no timing to race
	ac.checkLocalDisk()
	if got := ac.localDiskSentence(); got != "Disk: 40.0 GB free." || !ac.hasCondition(conditionLocalDisk) {
		t.Errorf("the late result was not taken up: %q", got)
	}
	// One measurement of the three folders, not two.
	if n := len(calls); n != 2 {
		t.Errorf("%d more drive measurements after the first, want 2", n)
	}
}

// The limits come from config.env.
func TestLocalDiskLimitsFromConfig(t *testing.T) {
	free := map[string]uint64{"camera": 0, "processed": 0, "temp": 0}
	ac := diskCam(t, free, false)
	ac.config.LowDiskSpaceGB, ac.config.DiskFullGB = 20, 2
	setFree(free, 60)
	ac.checkLocalDisk()
	if ac.hasCondition(conditionLocalDisk) {
		t.Errorf("60 GB free is a problem with a 20 GB limit")
	}
	setFree(free, 1)
	ac.checkLocalDisk()
	if cond := ac.conditions[conditionLocalDisk]; cond == nil || cond.severity != "ERROR" {
		t.Errorf("1 GB free with a 2 GB limit: %+v", cond)
	}
}

// A drive that cannot be measured is mentioned once and left out.
func TestLocalDiskMeasurementFailureIsToldOnce(t *testing.T) {
	ac := diskCam(t, map[string]uint64{}, false)
	ac.diskSpaceFunc = func(string) (string, uint64, uint64, error) {
		return "", 0, 0, errors.New("not supported")
	}
	out := captureStdout(t, func() {
		ac.checkLocalDisk()
		ac.checkLocalDisk()
	})
	if n := strings.Count(out, "cannot check the free disk space of the camera folder"); n != 1 {
		t.Errorf("told %d times: %q", n, out)
	}
	if ac.localDiskSentence() != "" || ac.hasCondition(conditionLocalDisk) {
		t.Errorf("nothing was measured, yet something is reported")
	}
}

// The status lines carry the free space and still fit the console.
func TestStatusLinesShowFreeDiskSpace(t *testing.T) {
	now := time.Date(2026, 11, 23, 5, 23, 19, 0, time.Local)
	ac := testCam(t, &Config{Count: 2}, []string{"Field"})
	ac.label = "v0.6.0"
	ac.serverOKAt = now.Add(-9 * time.Minute)
	ac.uploadedCount = 37
	ac.lastUploadOK = now.Add(-9 * time.Minute)
	ac.lastImageAt = now.Add(-38 * time.Second)
	ac.localDisks = []localDisk{{volume: "C:\\", roles: []string{"camera", "processed", "temp"}, free: 512 * gib}}

	want := []string{
		"05:23:19 Server OK at 05:14:19. 37 archives uploaded, last at 05:14:19.",
		"  v0.6.0 Queue empty. Last image at 05:22:41. Disk: 512.0 GB free.",
	}
	got := ac.statusLines(now)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("status lines are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	ac.localDisks = []localDisk{
		{roles: []string{"camera"}, free: 123456 * gib},
		{roles: []string{"processed"}, free: 123456 * gib},
		{roles: []string{"temp"}, free: 123456 * gib},
	}
	ac.waitingFields = 4321
	checkWidth(t, ac.statusLines(now))
}

func TestReadConfigDiskLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.env")
	write := func(text string) *Config {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
		var cfg *Config
		captureStdout(t, func() { cfg = readConfig(path) })
		return cfg
	}
	if cfg := write("SAI_COUNT=3\n"); cfg.LowDiskSpaceGB != 100 || cfg.DiskFullGB != 5 {
		t.Errorf("defaults: %g, %g", cfg.LowDiskSpaceGB, cfg.DiskFullGB)
	}
	if cfg := write("SAI_LOW_DISK_SPACE_GB=20 # small disk\nSAI_DISK_FULL_GB=2.5\n"); cfg.LowDiskSpaceGB != 20 || cfg.DiskFullGB != 2.5 {
		t.Errorf("set: %g, %g", cfg.LowDiskSpaceGB, cfg.DiskFullGB)
	}
	for _, bad := range []string{"lots", "-1", "0", "0.001", "1e30", "NaN", "Inf"} {
		if cfg := write("SAI_LOW_DISK_SPACE_GB=" + bad + "\nSAI_DISK_FULL_GB=" + bad + "\n"); cfg.LowDiskSpaceGB != 100 || cfg.DiskFullGB != 5 {
			t.Errorf("invalid value %q was taken: %g, %g", bad, cfg.LowDiskSpaceGB, cfg.DiskFullGB)
		}
	}
	// The warning comes no later than the error, as on the server.
	if cfg := write("SAI_LOW_DISK_SPACE_GB=3\nSAI_DISK_FULL_GB=10\n"); cfg.LowDiskSpaceGB != 10 || cfg.DiskFullGB != 10 {
		t.Errorf("warning below the error limit: %g, %g", cfg.LowDiskSpaceGB, cfg.DiskFullGB)
	}
}

// The pause after a full server disk.
func TestDiskSpacePauseIsTwentyMinutes(t *testing.T) {
	if DISK_SPACE_PAUSE != 20*time.Minute {
		t.Errorf("DISK_SPACE_PAUSE = %v", DISK_SPACE_PAUSE)
	}
	if got := formatPauseDuration(DISK_SPACE_PAUSE); got != "20 minutes" {
		t.Errorf("shown as %q", got)
	}
}
