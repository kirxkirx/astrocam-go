package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Free disk space on this computer.
//
// The camera software, the packing and the queue all write to the drives of
// this computer, and nothing else watches them: when the drive the camera
// software saves to fills up, images are lost, and the only sign of it used to
// be "Last image at" standing still. So every cycle measures the free space of
// the drives holding the camera folder, the processed folder and the queue
// (temp), shows it in the status lines, and raises a standing problem when one
// of them is low: a WARNING below SAI_LOW_DISK_SPACE_GB, an ERROR below
// SAI_DISK_FULL_GB (by default 100 and 5 GB, the limits of the upload server).
// astrocam-go goes on packing and uploading either way: an upload is what
// frees space in the queue.

// conditionLocalDisk is the kind of standing problem for the drives of this
// computer. Its reason stays the same from WARNING to ERROR and back, so the
// banner keeps saying since when the drive has been short of space.
const conditionLocalDisk = "localdisk"

const localDiskReason = "Low disk space on the computer controlling the camera"

// The warning is withdrawn only once the free space is more than a tenth above
// the warning limit, so a drive hovering at the limit is not announced and
// resolved on every other cycle.
const localDiskClearMarginDivisor = 10

// localDiskWait is how long a cycle waits for the drives to be measured. A
// network drive that does not answer must not hold up packing and uploading:
// the measurement goes on in the background, the cycle carries on with what
// was measured before, and the result is taken up by a later cycle.
var localDiskWait = 5 * time.Second

// localDisk is one drive written to, with what is kept on it.
type localDisk struct {
	volume string   // the same for every folder on this drive
	roles  []string // "camera", "processed", "temp"
	path   string   // the folder of the first role, as measured
	free   uint64   // bytes this user may still write
	total  uint64   // size of the drive in bytes
}

// localDiskFolders lists the folders whose drives are checked, in a fixed
// order. The camera folder may be tonight's folder of a dated layout, which
// does not have to exist yet: its nearest existing parent is on the same drive
// in practice.
func (ac *AstroCam) localDiskFolders() [][2]string {
	var folders [][2]string
	if ac.config != nil {
		folders = append(folders, [2]string{"camera", ac.config.CameraDirectory})
		folders = append(folders, [2]string{"processed", ac.config.ProcessedDirectory})
	}
	folders = append(folders, [2]string{"temp", ac.tempDirectory})
	return folders
}

// existingFolder returns path itself, or, when it does not exist, its nearest
// parent that does. Any other error (a share that does not answer, no
// permission) ends the search: the parent of an unreachable folder is not on
// its drive. Returns "" and the error when nothing can be measured.
func existingFolder(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	for {
		_, err := os.Stat(path)
		if err == nil {
			return path, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		path = parent
	}
}

// diskFailure is a folder whose drive could not be measured.
type diskFailure struct {
	role, path string
	err        error
}

// diskMeasurement is what one measurement of all the folders found.
type diskMeasurement struct {
	disks    []localDisk
	failures []diskFailure
}

// measureDisks measures the drives of the folders, each drive once. It only
// reads its arguments, so it can run in the background while the cycle goes
// on. Two folders on one drive keep the lower of their two figures.
func measureDisks(folders [][2]string, measure func(string) (string, uint64, uint64, error)) diskMeasurement {
	var m diskMeasurement
	byVolume := make(map[string]int)
	for _, folder := range folders {
		role := folder[0]
		dir, err := existingFolder(folder[1])
		if err != nil {
			m.failures = append(m.failures, diskFailure{role, folder[1], err})
			continue
		}
		if dir == "" {
			continue
		}
		volume, free, total, err := measure(dir)
		if err != nil {
			m.failures = append(m.failures, diskFailure{role, dir, err})
			continue
		}
		if i, seen := byVolume[volume]; seen {
			m.disks[i].roles = append(m.disks[i].roles, role)
			if free < m.disks[i].free {
				m.disks[i].free = free
			}
			continue
		}
		byVolume[volume] = len(m.disks)
		m.disks = append(m.disks, localDisk{volume: volume, roles: []string{role}, path: dir, free: free, total: total})
	}
	return m
}

// checkLocalDisk measures the drives and raises, updates or withdraws the
// standing problem about them. The measurement runs in the background, and a
// cycle waits for it at most localDiskWait; one that is still running is not
// started again. A drive that cannot be measured is mentioned once and then
// left out.
func (ac *AstroCam) checkLocalDisk() {
	if ac.diskPending == nil {
		measure := ac.diskSpaceFunc
		if measure == nil {
			measure = diskSpace
		}
		folders := ac.localDiskFolders()
		pending := make(chan diskMeasurement, 1)
		go func() { pending <- measureDisks(folders, measure) }()
		ac.diskPending = pending
	}
	select {
	case m := <-ac.diskPending:
		ac.diskPending = nil
		ac.diskSlowTold = false
		ac.applyDiskMeasurement(m)
	case <-time.After(localDiskWait):
		if !ac.diskSlowTold {
			ac.diskSlowTold = true
			fmt.Printf("NOTE: measuring the free disk space takes longer than %v (a network drive that does not answer?) - going on, and taking the result when it comes\n", localDiskWait)
		}
	}
}

// applyDiskMeasurement takes up one measurement of the drives.
func (ac *AstroCam) applyDiskMeasurement(m diskMeasurement) {
	for _, f := range m.failures {
		if ac.diskCheckTold == nil {
			ac.diskCheckTold = make(map[string]bool)
		}
		if !ac.diskCheckTold[f.role] {
			ac.diskCheckTold[f.role] = true
			fmt.Printf("NOTE: cannot check the free disk space of the %s folder %s: %v\n", f.role, f.path, f.err)
		}
	}
	ac.localDisks = m.disks
	if len(m.disks) == 0 {
		return
	}
	ac.updateLocalDiskCondition(len(m.failures) > 0)
}

// diskLimitBytes converts a limit of config.env, in GB, to bytes.
func diskLimitBytes(gb float64) uint64 {
	return uint64(gb * 1024 * 1024 * 1024)
}

// localDiskLimits returns the warning and error limits in bytes.
func (ac *AstroCam) localDiskLimits() (uint64, uint64) {
	low, full := float64(DEFAULT_LOW_DISK_SPACE_GB), float64(DEFAULT_DISK_FULL_GB)
	if ac.config != nil && ac.config.LowDiskSpaceGB > 0 && ac.config.DiskFullGB > 0 {
		low, full = ac.config.LowDiskSpaceGB, ac.config.DiskFullGB
	}
	return diskLimitBytes(low), diskLimitBytes(full)
}

// updateLocalDiskCondition decides from ac.localDisks whether this computer
// is short of disk space. incomplete says that some folder could not be
// measured: the drive that was short may be that one, so a standing problem
// is not withdrawn then.
func (ac *AstroCam) updateLocalDiskCondition(incomplete bool) {
	low, full := ac.localDiskLimits()
	lowest := ac.localDisks[0]
	for _, d := range ac.localDisks[1:] {
		if d.free < lowest.free {
			lowest = d
		}
	}

	severity := ""
	switch {
	case lowest.free < full:
		severity = "ERROR"
	case lowest.free < low:
		severity = "WARNING"
	case ac.hasCondition(conditionLocalDisk) && lowest.free <= low+low/localDiskClearMarginDivisor:
		severity = "WARNING" // just above the limit: not over yet
	}
	if incomplete && severityRank(severity) < ac.localDiskSeverityRank() {
		// The drive that was short may be the one not measured: neither over
		// nor any better until every drive has been measured again.
		return
	}
	if severity == "" {
		ac.clearCondition(conditionLocalDisk, fmt.Sprintf("the %s folder drive has %s free again",
			lowest.roles[0], humanBytes(int64(lowest.free))))
		return
	}

	lines := []string{fmt.Sprintf("Warning below %s free, error below %s (SAI_LOW_DISK_SPACE_GB, SAI_DISK_FULL_GB in config.env).",
		humanBytes(int64(low)), humanBytes(int64(full)))}
	for _, d := range ac.localDisks {
		lines = append(lines, fmt.Sprintf("%s (%s): %s free of %s.",
			rolesText(d.roles), d.path, humanBytes(int64(d.free)), humanBytes(int64(d.total))))
	}
	action := "carrying on with packing and uploading. Free space on the camera computer soon. "
	if severity == "ERROR" {
		action = "carrying on with packing and uploading. Free space on the camera computer NOW. "
	}
	action += "Freeing space on the upload server will not clear this warning. " +
		"On a full drive the camera software cannot save images and new visits cannot be packed. " +
		"The processed folder is the usual place to make room (see \"Disk space\" in README.md); " +
		"never delete anything in temp: it holds archives that have not been uploaded yet."
	ac.setCondition(conditionLocalDisk, severity, localDiskReason, strings.Join(lines, "\n"), action, time.Time{})
}

// severityRank orders the levels of the standing problem: none, WARNING, ERROR.
func severityRank(severity string) int {
	switch severity {
	case "ERROR":
		return 2
	case "WARNING":
		return 1
	}
	return 0
}

// localDiskSeverityRank is the level of the standing problem about the drives
// in force now.
func (ac *AstroCam) localDiskSeverityRank() int {
	if cond := ac.conditions[conditionLocalDisk]; cond != nil {
		return severityRank(cond.severity)
	}
	return 0
}

// rolesText names the folders kept on one drive: "camera folder", or
// "camera, processed and temp folders".
func rolesText(roles []string) string {
	switch len(roles) {
	case 0:
		return "folder"
	case 1:
		return roles[0] + " folder"
	}
	return strings.Join(roles[:len(roles)-1], ", ") + " and " + roles[len(roles)-1] + " folders"
}

// localDiskSentence is the status line sentence about the drives, or "" when
// nothing has been measured: "Disk: 512.0 GB free." for one drive, or
// "Disks: 512.0 GB free (camera), 1862.0 GB free (processed, temp)."
func (ac *AstroCam) localDiskSentence() string {
	switch len(ac.localDisks) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("Disk: %s free.", humanBytes(int64(ac.localDisks[0].free)))
	}
	parts := make([]string, 0, len(ac.localDisks))
	for _, d := range ac.localDisks {
		parts = append(parts, fmt.Sprintf("%s free (%s)", humanBytes(int64(d.free)), strings.Join(d.roles, ", ")))
	}
	return "Disks: " + strings.Join(parts, ", ") + "."
}
