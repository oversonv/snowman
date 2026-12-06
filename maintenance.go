package snowman

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type cliPlanControlKey struct{}

type cliPlanControl struct {
	dryRun       bool
	yes          bool
	stopProgress *func()
}

func currentPlanControl() cliPlanControl {
	ctrl, _ := currentCLIContext().Value(cliPlanControlKey{}).(cliPlanControl)
	return ctrl
}

func isInteractiveFile(file *os.File) bool {
	if file == nil {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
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

func confirmTransactionChanges(changes []PackageTransactionItem) error {
	ctrl := currentPlanControl()
	if ctrl.dryRun {
		return nil
	}
	if ctrl.yes || len(changes) == 0 || !isInteractiveFile(os.Stdin) || !isInteractiveFile(os.Stdout) {
		return nil
	}
	if ctrl.stopProgress != nil && *ctrl.stopProgress != nil {
		(*ctrl.stopProgress)()
	}
	for _, item := range changes {
		fmt.Println(uvPackageChange(item.Action, item.Package))
	}
	if dl := totalDownloadSize(changes); dl > 0 {
		fmt.Printf("%s %s\n", uvDim("Download size:"), uvText(formatHumanBytes(dl)))
	}
	fmt.Printf("%s ", uvAccent("Proceed? [Y/n]"))
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer != "" && answer != "y" && answer != "yes" {
		return appError("operation_cancelled", "aborted by user")
	}
	return nil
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

func runDoctor(paths AppPaths, db Database, settings Settings) int {
	colored := uvColorsEnabled()
	okTag := styleUsage("[ok]  ", colorUsageBlueBold, colored)
	warnTag := styleUsage("[warn]", colorUsageLightGray, colored)
	failTag := styleUsage("[fail]", colorUsageWhiteBold, colored)

	failures := 0
	checkBinary := func(name string) {
		path, err := exec.LookPath(name)
		if err != nil {
			fmt.Printf("%s %s not found in PATH\n", failTag, uvText(name))
			failures++
			return
		}
		fmt.Printf("%s %s (%s)\n", okTag, uvText(name), styleUsage(path, colorUsageLightGray, colored))
	}
	checkBinary("gpgv")
	checkBinary("xz")

	for _, dir := range []struct {
		label string
		path  string
	}{
		{"store", paths.Store},
		{"profiles", paths.Profiles},
		{"bin", paths.Bin},
	} {
		if dir.path == "" {
			fmt.Printf("%s %s path is not configured\n", failTag, uvText(dir.label))
			failures++
			continue
		}
		if info, err := os.Stat(dir.path); err != nil || !info.IsDir() {
			if dir.label == "bin" {
				fmt.Printf("%s %s missing: %s\n", warnTag, uvText(dir.label), uvText(dir.path))
			} else {
				fmt.Printf("%s %s %s\n", okTag, uvText(dir.label), styleUsage("(not initialized yet)", colorUsageLightGray, colored))
			}
			continue
		}
		fmt.Printf("%s %s (%s)\n", okTag, uvText(dir.label), styleUsage(dir.path, colorUsageLightGray, colored))
	}

	if err := ensureProfileClosure(paths, &db, settings); err != nil {
		fmt.Printf("%s active profile closure: %s\n", failTag, uvText(err.Error()))
		failures++
	} else {
		fmt.Printf("%s active profile (%s)\n", okTag, uvText(strings.TrimSuffix(settings.ProfileName, ".toml")))
	}

	corrupt := 0
	for _, pkg := range db.Packages {
		if err := verifyStoredPackage(paths, pkg); err != nil {
			fmt.Printf("%s store package %s==%s: %v\n", failTag, uvText(pkg.Name), uvText(pkg.Version), err)
			corrupt++
			failures++
		}
	}
	if corrupt == 0 {
		fmt.Printf("%s store integrity (%s packages verified)\n", okTag, uvText(fmt.Sprintf("%d", len(db.Packages))))
	}

	fmt.Printf("%s channels configured: %s\n", okTag, uvText(fmt.Sprintf("%d", len(settings.Channels))))
	if failures > 0 {
		return 1
	}
	return 0
}

func runStoreGC(paths AppPaths, db Database, dryRun bool) error {
	colored := uvColorsEnabled()
	referenced := map[string]bool{}
	for _, pkg := range db.Packages {
		referenced[pkg.Dir] = true
	}
	for _, closure := range db.ProfileClosures {
		for _, artifactID := range closure {
			referenced[artifactID] = true
		}
	}
	profiles, err := listProfileFilenames(paths)
	if err != nil {
		return wrapAppError("io_error", "list profiles for Store garbage collection", err)
	}
	for _, profile := range profiles {
		name := strings.TrimSuffix(profile, ".toml")
		generations, _, err := listProfileGenerations(paths, name)
		if err != nil {
			return err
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
					return wrapAppError("io_error", "remove unreferenced store directory "+entry.Name(), remErr)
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
					return wrapAppError("io_error", "clean "+target, remErr)
				}
			}
		}
	}

	prefix := "Cleaned"
	if dryRun {
		prefix = "Would clean"
	}
	fmt.Printf("%s %d items (%s)\n",
		styleUsage(prefix, colorUsageBlueBold, colored),
		removedItems,
		styleUsage(formatHumanBytes(reclaimedBytes), colorUsageWhiteBold, colored),
	)
	return nil
}
