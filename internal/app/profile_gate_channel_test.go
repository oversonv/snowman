package app

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	gversion "github.com/oversonv/snowman/internal/version"
)

// M-1: a channel-only declaration edit (qualified entry channel !=
// installed Source, same version) is a STAGED edit: gate must flag it
// so env install/remove surface the unapplied-changes notice and
// operate on installed state. The root stays matched (seeds from
// installed state); only profiles update applies the re-pin.
func TestGateFlagsChannelOnlyStagedEdit(t *testing.T) {
	settings := domain.Settings{
		Channels: []domain.Channel{{Name: "fixture"}, {Name: "second"}},
		Enabled:  []string{"second#pkgx#1.0.0"},
	}
	installed := map[string]domain.InstalledPackage{
		gversion.NormalizePackageName("pkgx"): {Name: "pkgx", Version: "1.0.0", Source: "fixture"},
	}
	state, err := gateTargetProfile(settings, installed)
	if err != nil {
		t.Fatal(err)
	}
	if !state.staged {
		t.Fatal("channel-only edit not flagged staged (notice would be missed)")
	}
	if len(state.channelMismatched) != 1 || state.channelMismatched[0] != "second#pkgx#1.0.0" {
		t.Fatalf("channelMismatched = %#v, want [second#pkgx#1.0.0]", state.channelMismatched)
	}
	if len(state.matchedRoots) != 1 {
		t.Fatalf("matchedRoots = %#v, want root still matched for installed-state seeding", state.matchedRoots)
	}
	if len(state.retained) != 0 {
		t.Fatalf("retained = %#v, want empty (root reachable via matchedRoots)", state.retained)
	}

	// Same-channel qualified and legacy entries are not staged.
	for _, enabled := range []string{"fixture#pkgx#1.0.0", "pkgx#1.0.0"} {
		settings.Enabled = []string{enabled}
		state, err := gateTargetProfile(settings, installed)
		if err != nil {
			t.Fatal(err)
		}
		if state.staged {
			t.Fatalf("entry %q flagged staged, want clean match", enabled)
		}
	}
}

// Seeding ignores entry channel entirely: an installed root whose
// Source differs from a (staged) qualified entry channel still seeds
// from installed state for a non-requested root.
func TestSeedInstalledRootClosureIgnoresEntryChannelMismatch(t *testing.T) {
	pkg := seedTestPkg("pkga", "1.0.0", "pkga-1.0.0") // Source "main"
	db := domain.Database{Packages: map[string]domain.InstalledPackage{"pkga": pkg}}
	verified := map[string]error{verifiedCacheKey(pkg): nil}
	plan := seedTestPlan()
	if !seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, plan, db, "pkga", "1.0.0", verified) {
		t.Fatal("did not seed installed root (entry channel must be inert for non-requested roots)")
	}
	if got := plan.Resolved["pkga"]; got.Source != "main" || got.Dir != "pkga-1.0.0" {
		t.Fatalf("seeded pkga = %+v, want installed main/pkga-1.0.0", got)
	}
}
