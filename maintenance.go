package snowman

import (
	"fmt"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type doctorCheckStatus string

const (
	doctorOK   doctorCheckStatus = "ok"
	doctorWarn doctorCheckStatus = "warn"
	doctorFail doctorCheckStatus = "fail"
)

type doctorCheckItem struct {
	Status doctorCheckStatus `json:"status"`
	Label  string            `json:"label"`
	Detail string            `json:"detail,omitempty"`
}

type doctorReport struct {
	Items    []doctorCheckItem `json:"items"`
	Failures int               `json:"failures"`
}

type storeGCReport struct {
	RemovedItems   int
	ReclaimedBytes int64
	DryRun         bool
}

func totalDownloadSize(changes []PackageTransactionItem) int64 {
	var total int64
	for _, item := range changes {
		if item.DownloadSize > 0 {
			total += item.DownloadSize
		}
	}
	return total
}

func directorySize(root string) (int64, int) {
	var total int64
	var files int
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, infoErr := d.Info(); infoErr == nil {
			total += info.Size()
			files++
		}
		return nil
	})
	return total, files
}

func collectDoctorReport(paths AppPaths, db Database, settings Settings) doctorReport {
	report := doctorReport{}
	add := func(status doctorCheckStatus, label, detail string) {
		report.Items = append(report.Items, doctorCheckItem{Status: status, Label: label, Detail: detail})
		if status == doctorFail {
			report.Failures++
		}
	}

	for _, name := range []string{"gpgv", "xz"} {
		path, err := exec.LookPath(name)
		if err != nil {
			add(doctorFail, name+" not found in PATH", "")
		} else {
			add(doctorOK, name, path)
		}
	}

	for _, dir := range []struct {
		label string
		path  string
	}{
		{"store", paths.Store},
		{"profiles", paths.Profiles},
		{"bin", paths.Bin},
	} {
		if dir.path == "" {
			add(doctorFail, dir.label+" path is not configured", "")
			continue
		}
		if info, err := os.Stat(dir.path); err != nil || !info.IsDir() {
			if dir.label == "bin" {
				add(doctorWarn, dir.label+" missing: "+dir.path, "")
			} else {
				add(doctorOK, dir.label, "(not initialized yet)")
			}
			continue
		}
		add(doctorOK, dir.label, dir.path)
	}

	if err := store.EnsureProfileClosure(paths, &db, settings); err != nil {
		add(doctorFail, "active profile closure: "+err.Error(), "")
	} else {
		add(doctorOK, "active profile ("+strings.TrimSuffix(settings.ProfileName, ".toml")+")", "")
	}

	corrupt := 0
	for _, pkg := range db.Packages {
		if err := store.VerifyStoredPackage(paths, pkg); err != nil {
			add(doctorFail, fmt.Sprintf("store package %s==%s: %v", pkg.Name, pkg.Version, err), "")
			corrupt++
		}
	}
	if corrupt == 0 {
		add(doctorOK, fmt.Sprintf("store integrity (%d packages verified)", len(db.Packages)), "")
	}

	if paths.Bin != "" {
		inPath := false
		cleanBin := filepath.Clean(paths.Bin)
		for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
			if filepath.Clean(entry) == cleanBin {
				inPath = true
				break
			}
		}
		if !inPath {
			add(doctorWarn, "bin directory not in PATH", paths.Bin)
		}
	}
	for _, ch := range settings.Channels {
		if ch.Keyring != "" {
			if _, err := os.Stat(ch.Keyring); err != nil {
				add(doctorWarn, fmt.Sprintf("channel %s keyring missing", ch.Name), ch.Keyring)
			}
		}
	}
	add(doctorOK, fmt.Sprintf("channels configured: %d", len(settings.Channels)), "")
	return report
}

func collectStoreGC(paths AppPaths, db Database, dryRun bool) (storeGCReport, error) {
	referenced := map[string]bool{}
	for _, pkg := range db.Packages {
		referenced[pkg.Dir] = true
	}
	for _, closure := range db.ProfileClosures {
		for _, artifactID := range closure {
			referenced[artifactID] = true
		}
	}
	profiles, err := config.ListProfileFilenames(paths)
	if err != nil {
		return storeGCReport{}, wrapAppError("io_error", "list profiles for Store garbage collection", err)
	}
	for _, profile := range profiles {
		name := strings.TrimSuffix(profile, ".toml")
		generations, _, err := config.ListProfileGenerations(paths, name)
		if err != nil {
			return storeGCReport{}, err
		}
		for _, generation := range generations {
			for _, artifactID := range generation.Closure {
				referenced[artifactID] = true
			}
		}
	}

	var reclaimedBytes int64
	removedItems := 0

	if entries, err := os.ReadDir(paths.Store); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || referenced[entry.Name()] {
				continue
			}
			target := filepath.Join(paths.Store, entry.Name())
			sz, _ := directorySize(target)
			reclaimedBytes += sz
			removedItems++
			if !dryRun {
				if remErr := os.RemoveAll(target); remErr != nil {
					return storeGCReport{}, wrapAppError("io_error", "remove unreferenced store directory "+entry.Name(), remErr)
				}
			}
		}
	}

	for _, dir := range []string{paths.Cache, paths.Staging} {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			target := filepath.Join(dir, entry.Name())
			var sz int64
			if entry.IsDir() {
				sz, _ = directorySize(target)
			} else if info, infoErr := entry.Info(); infoErr == nil {
				sz = info.Size()
			}
			reclaimedBytes += sz
			removedItems++
			if !dryRun {
				if remErr := os.RemoveAll(target); remErr != nil {
					return storeGCReport{}, wrapAppError("io_error", "clean "+target, remErr)
				}
			}
		}
	}

	return storeGCReport{
		RemovedItems:   removedItems,
		ReclaimedBytes: reclaimedBytes,
		DryRun:         dryRun,
	}, nil
}

func runStoreGC(paths AppPaths, db Database, dryRun bool) error {
	_, err := collectStoreGC(paths, db, dryRun)
	return err
}
