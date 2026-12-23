package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
)

type DoctorCheckStatus string

const (
	DoctorOK   DoctorCheckStatus = "ok"
	DoctorWarn DoctorCheckStatus = "warn"
	DoctorFail DoctorCheckStatus = "fail"
)

type DoctorCheckItem struct {
	Status DoctorCheckStatus `json:"status"`
	Label  string            `json:"label"`
	Detail string            `json:"detail,omitempty"`
}

type DoctorReport struct {
	Items    []DoctorCheckItem `json:"items"`
	Failures int               `json:"failures"`
}

type StoreGCReport struct {
	RemovedItems   int
	ReclaimedBytes int64
	DryRun         bool
}

func TotalDownloadSize(changes []domain.PackageTransactionItem) int64 {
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

func CollectDoctorReport(paths platform.AppPaths, db domain.Database, settings domain.Settings) DoctorReport {
	report := DoctorReport{}
	add := func(status DoctorCheckStatus, label, detail string) {
		report.Items = append(report.Items, DoctorCheckItem{Status: status, Label: label, Detail: detail})
		if status == DoctorFail {
			report.Failures++
		}
	}

	add(DoctorOK, "openpgp", "built-in (go-crypto)")
	add(DoctorOK, "zstd", "built-in (klauspost/compress)")

	for _, dir := range []struct {
		label string
		path  string
	}{
		{"store", paths.Store},
		{"profiles", paths.Profiles},
		{"bin", paths.Bin},
	} {
		if dir.path == "" {
			add(DoctorFail, dir.label+" path is not configured", "")
			continue
		}
		if info, err := os.Stat(dir.path); err != nil || !info.IsDir() {
			if dir.label == "bin" {
				add(DoctorWarn, dir.label+" missing: "+dir.path, "")
			} else {
				add(DoctorOK, dir.label, "(not initialized yet)")
			}
			continue
		}
		add(DoctorOK, dir.label, dir.path)
	}

	// Corrupt derived cache (store.json present but unparseable /
	// failing validation): read-only loads suppress the derivation
	// warning (they never rewrite the cache, so it would repeat on
	// every command), so doctor — whose purpose is reporting state —
	// surfaces it here instead. Warn, not fail: the view rebuilt
	// cleanly from generations+store, and the next mutating command
	// rewrites the cache. A missing cache is normal and adds no item
	// (same precedent as the declaration check below); a load error
	// here cannot happen after the successful Bootstrap load that
	// produced db, and is ignored for the same reason.
	if paths.Database != "" {
		if _, corrupt, reason, err := store.LoadDatabaseWithCacheStatus(paths.Database, true); err == nil && corrupt {
			add(DoctorWarn, "store cache", fmt.Sprintf("%s is corrupt (%s); rebuilt from generation manifests and store artifacts — run a mutating command to rewrite it", paths.Database, reason))
		}
	}

	// Read-only report: structural closure check only. Content integrity
	// of stored packages is still verified exhaustively by the
	// VerifyStoredPackage loop below, so corruption is still reported.
	if settings.ProfileMissing {
		add(DoctorWarn, "active profile is missing", settings.ProfileName)
	} else if err := store.EnsureProfileClosureLight(paths, &db, settings); err != nil {
		add(DoctorFail, "active profile closure: "+err.Error(), "")
	} else {
		add(DoctorOK, "active profile ("+strings.TrimSuffix(settings.ProfileName, ".toml")+")", "")
	}

	// The closure above is declaration-independent (derived from the
	// sealed generation), so a syntactically broken declaration file
	// would otherwise report fully healthy. Check the declaration
	// itself: a parse failure is a doctor failure (profiles update is
	// the only command that refuses on it; everything else runs on
	// sealed state). A missing file keeps the ProfileMissing warn path
	// above, and a file that does not exist on disk (hand-built
	// settings) adds no item, preserving prior output.
	if !settings.ProfileMissing {
		declarationError := settings.ProfileDeclarationError
		if declarationError == "" {
			declarationPath := settings.ProfilePath
			if declarationPath == "" && settings.ProfileName != "" && paths.Profiles != "" {
				declarationPath = filepath.Join(paths.Profiles, settings.ProfileName)
			}
			if declarationPath != "" {
				if raw, err := os.ReadFile(declarationPath); err == nil {
					if _, parseErr := settingsformat.ParseProfileTOML(string(raw)); parseErr != nil {
						declarationError = declarationPath + ": " + parseErr.Error()
					}
				}
			}
		}
		if declarationError != "" {
			add(DoctorFail, "active profile declaration", declarationError)
		}
	}

	// Verify the active profile's packages, not the raw Packages map:
	// on current-format installs Packages is empty/legacy-only and the
	// installed set lives in Artifacts + ProfileClosures.
	profilePackages := store.PackagesForProfile(db, settings.ProfileName)
	corrupt := 0
	for _, pkg := range profilePackages {
		if err := store.VerifyStoredPackage(paths, pkg); err != nil {
			add(DoctorFail, fmt.Sprintf("store package %s==%s: %v", pkg.Name, pkg.Version, err), "")
			corrupt++
		}
	}
	if corrupt == 0 {
		add(DoctorOK, fmt.Sprintf("store integrity (%d packages verified)", len(profilePackages)), "")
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
			add(DoctorWarn, "bin directory not in PATH", paths.Bin)
		}
		// ENV-ROOTS: shellenv puts the active env bin first in PATH; warn
		// when an existing env root is missing from PATH (the farm alone
		// still resolves tools, so this is a warning, not a failure).
		if settings.ProfileName != "" {
			if envBin, envErr := profilefiles.EnvBinPath(paths.Profiles, settings.ProfileName); envErr == nil {
				if info, statErr := os.Stat(envBin); statErr == nil && info.IsDir() {
					envInPath := false
					for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
						if filepath.Clean(entry) == filepath.Clean(envBin) {
							envInPath = true
							break
						}
					}
					if !envInPath {
						add(DoctorWarn, "active profile env bin not in PATH", envBin)
					}
				}
			}
		}
	}
	for _, ch := range settings.Channels {
		if ch.Keyring != "" {
			if _, err := os.Stat(ch.Keyring); err != nil {
				add(DoctorWarn, fmt.Sprintf("channel %s keyring missing", ch.Name), ch.Keyring)
			}
		}
	}
	add(DoctorOK, fmt.Sprintf("channels configured: %d", len(settings.Channels)), "")
	return report
}

// CollectStoreGC roots are the retained generation closures only
// (Phase 3, finding #8): the database is a derived cache whose
// ProfileClosures equal the current generations' closures in
// consistent states, so generation roots cover every legitimate
// reference — and stale/phantom DB records no longer keep artifacts
// alive. The db parameter is retained for caller compatibility.
func CollectStoreGC(paths platform.AppPaths, db domain.Database, dryRun bool) (StoreGCReport, error) {
	_ = db
	referenced := map[string]bool{}
	if _, err := os.Lstat(paths.Profiles); err == nil {
		referenced, err = profilefiles.ReferencedArtifactIDs(paths.Profiles)
		if err != nil {
			return StoreGCReport{}, err
		}
	} else if !os.IsNotExist(err) {
		return StoreGCReport{}, apperrors.Wrap("io_error", "inspect profiles for Store garbage collection", err)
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
					return StoreGCReport{}, apperrors.Wrap("io_error", "remove unreferenced store directory "+entry.Name(), remErr)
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
					return StoreGCReport{}, apperrors.Wrap("io_error", "clean "+target, remErr)
				}
			}
		}
	}

	return StoreGCReport{
		RemovedItems:   removedItems,
		ReclaimedBytes: reclaimedBytes,
		DryRun:         dryRun,
	}, nil
}

func RunStoreGC(paths platform.AppPaths, db domain.Database, dryRun bool) error {
	_, err := CollectStoreGC(paths, db, dryRun)
	return err
}
