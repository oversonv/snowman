package store

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func cloneTestDB() domain.Database {
	pkg := domain.InstalledPackage{
		Name: "demo", Version: "1.0.0", Dir: "demo-dir", Source: "test",
		Dependencies:      []string{"dep>=1"},
		Files:             []string{"payload/bin/demo"},
		Entrypoints:       []string{"payload/bin/demo"},
		MaintainerScripts: []string{"postinst"},
		Modes:             map[string]uint32{"payload/bin/demo": 0o755},
	}
	db := EmptyDatabase()
	db.Packages["demo"] = pkg
	db.LegacyPackages["demo#1.0.0"] = pkg
	db.Artifacts[pkg.Dir] = pkg
	db.ProfileClosures["default.toml"] = map[string]string{"demo": pkg.Dir, "stale": "stale-dir"}
	db.ProfileFrozen["default.toml"] = map[string]string{"demo": "1.0.0", "stale": "2.0.0"}
	return db
}

// Production-shaped mutations on a clone (plan commit: SetProfileClosure
// adding artifacts, delete from Artifacts, inner-map deletes) must not
// leak into the original held by the caller.
func TestCloneDatabaseProductionShapeMutationsDoNotLeak(t *testing.T) {
	db := cloneTestDB()
	clone := CloneDatabase(db)

	newPkg := domain.InstalledPackage{Name: "other", Version: "2.0.0", Dir: "other-dir"}
	SetProfileClosure(&clone, "default.toml", map[string]domain.InstalledPackage{"other": newPkg})
	delete(clone.Artifacts, "demo-dir")
	delete(clone.ProfileClosures["default.toml"], "other")
	delete(clone.ProfileFrozen["default.toml"], "other")
	clone.Packages["evil"] = newPkg
	delete(clone.LegacyPackages, "demo#1.0.0")

	if _, ok := db.Artifacts["other-dir"]; ok {
		t.Fatal("SetProfileClosure on clone leaked artifact into original")
	}
	if _, ok := db.Artifacts["demo-dir"]; !ok {
		t.Fatal("delete on clone.Artifacts leaked into original")
	}
	if got := db.ProfileClosures["default.toml"]; got["demo"] != "demo-dir" || got["stale"] != "stale-dir" || len(got) != 2 {
		t.Fatalf("clone closure mutation leaked into original: %v", got)
	}
	// SetProfileClosure prunes frozen entries absent from the new
	// closure by deleting from the clone's inner frozen map.
	if got := db.ProfileFrozen["default.toml"]; got["demo"] != "1.0.0" || got["stale"] != "2.0.0" || len(got) != 2 {
		t.Fatalf("clone frozen mutation leaked into original: %v", got)
	}
	if _, ok := db.Packages["evil"]; ok {
		t.Fatal("insert into clone.Packages leaked into original")
	}
	if _, ok := db.LegacyPackages["demo#1.0.0"]; !ok {
		t.Fatal("delete on clone.LegacyPackages leaked into original")
	}
}

// In-place mutation of a cloned package's slices/Modes must not leak:
// struct-value copies still share slice backing arrays and the Modes map.
func TestCloneDatabaseInPlacePackageMutationDoesNotLeak(t *testing.T) {
	db := cloneTestDB()
	clone := CloneDatabase(db)

	for _, mutate := range []struct {
		name string
		fn   func(domain.InstalledPackage) domain.InstalledPackage
	}{
		{"Dependencies element", func(p domain.InstalledPackage) domain.InstalledPackage { p.Dependencies[0] = "evil"; return p }},
		{"Files element", func(p domain.InstalledPackage) domain.InstalledPackage { p.Files[0] = "evil"; return p }},
		{"Entrypoints element", func(p domain.InstalledPackage) domain.InstalledPackage { p.Entrypoints[0] = "evil"; return p }},
		{"MaintainerScripts element", func(p domain.InstalledPackage) domain.InstalledPackage { p.MaintainerScripts[0] = "evil"; return p }},
		{"Modes entry", func(p domain.InstalledPackage) domain.InstalledPackage {
			p.Modes["payload/bin/demo"] = 0o777
			p.Modes["evil"] = 1
			return p
		}},
	} {
		pkg := mutate.fn(clone.Artifacts["demo-dir"])
		clone.Artifacts["demo-dir"] = pkg
		orig := db.Artifacts["demo-dir"]
		if orig.Dependencies[0] != "dep>=1" || orig.Files[0] != "payload/bin/demo" ||
			orig.Entrypoints[0] != "payload/bin/demo" || orig.MaintainerScripts[0] != "postinst" ||
			orig.Modes["payload/bin/demo"] != 0o755 {
			t.Fatalf("%s on clone leaked into original artifact: %+v modes=%v", mutate.name, orig, orig.Modes)
		}
		if _, ok := orig.Modes["evil"]; ok {
			t.Fatalf("%s on clone added Modes entry in original", mutate.name)
		}
		// Restore clone entry for the next mutation case.
		clone.Artifacts["demo-dir"] = cloneTestDB().Artifacts["demo-dir"]
		// Re-clone Modes map state: fresh clone from (unmutated) original
		// gives each case the same starting point after the fix.
		clone = CloneDatabase(db)
	}
}

// Append through a cloned package (with spare capacity) must not write
// into the original's backing array.
func TestCloneDatabaseAppendDoesNotLeak(t *testing.T) {
	db := cloneTestDB()
	// Give Files spare capacity backing shared with the clone pre-fix.
	files := make([]string, 1, 2)
	files[0] = "payload/bin/demo"
	db.Artifacts["demo-dir"] = func(p domain.InstalledPackage) domain.InstalledPackage { p.Files = files; return p }(db.Artifacts["demo-dir"])

	clone := CloneDatabase(db)
	pkg := clone.Artifacts["demo-dir"]
	pkg.Files = append(pkg.Files, "evil")
	clone.Artifacts["demo-dir"] = pkg

	got := db.Artifacts["demo-dir"]
	if len(got.Files) != 1 || got.Files[0] != "payload/bin/demo" {
		t.Fatalf("append on clone leaked into original: %v", got.Files)
	}
	if full := got.Files[:cap(got.Files)]; len(full) == 2 && full[1] == "evil" {
		t.Fatal("append on clone wrote into original backing array spare capacity")
	}
}

// DatabaseForProfile view: inserting/deleting/replacing Artifacts keys
// on the view must not leak into the original database.
func TestDatabaseForProfileArtifactsMapMutationDoesNotLeak(t *testing.T) {
	db := cloneTestDB()
	settings := domain.Settings{ProfileName: "default.toml"}
	view := DatabaseForProfile(db, settings)

	view.Artifacts["evil-dir"] = domain.InstalledPackage{Name: "evil", Version: "9.9.9", Dir: "evil-dir"}
	delete(view.Artifacts, "demo-dir")

	if _, ok := db.Artifacts["evil-dir"]; ok {
		t.Fatal("insert into view.Artifacts leaked into original")
	}
	if _, ok := db.Artifacts["demo-dir"]; !ok {
		t.Fatal("delete from view.Artifacts leaked into original")
	}
	// View still exposes the profile packages.
	if _, ok := view.Packages["demo"]; !ok {
		t.Fatalf("view.Packages missing demo: %v", view.Packages)
	}
}

// CloneDatabase preserves nil vs populated fields and values.
func TestCloneDatabasePreservesValuesAndNil(t *testing.T) {
	db := cloneTestDB()
	db.Packages["bare"] = domain.InstalledPackage{Name: "bare", Version: "0.1", Dir: "bare-dir"}
	clone := CloneDatabase(db)
	bare := clone.Packages["bare"]
	if bare.Dependencies != nil || bare.Files != nil || bare.Entrypoints != nil || bare.MaintainerScripts != nil || bare.Modes != nil {
		t.Fatalf("nil fields not preserved: %+v", bare)
	}
	got := clone.Artifacts["demo-dir"]
	if got.Name != "demo" || got.Version != "1.0.0" || got.Dir != "demo-dir" ||
		len(got.Files) != 1 || len(got.Dependencies) != 1 || len(got.Modes) != 1 {
		t.Fatalf("cloned values wrong: %+v", got)
	}
	if clone.SchemaVersion != SchemaVersion {
		t.Fatalf("clone schema = %d, want %d", clone.SchemaVersion, SchemaVersion)
	}
}
