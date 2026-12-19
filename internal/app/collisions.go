package app

import (
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

// PROFILE-P3: destination-path collision detection during commit
// validation (Phase A of commitPackagePlan, before the journal and
// before any visible switch/write; dry-run reports the same refusal).
//
// Error code choice: binary_conflict — the existing registry category
// users already see when two packages claim the same binary
// (errors.go: "A binary with this name is already owned by another
// file or package"; config's link map previously raised it for
// exactly this case, with only the bare binary name as detail).
// dependency_conflict is reserved for version/dependency requirement
// conflicts and invalid_package for malformed archives, so neither
// fits a destination claim by two well-formed packages.
//
// Remove-path decision: the resulting closure is validated on every
// commitPackagePlan path (install, remove, profiles update, env
// update store-wide, rollback/use). The one exception is
// repair-friendly: when the resulting collision set is a strict
// subset of the pre-commit collision set, the commit proceeds — a
// remove (or rollback) that drops a collider repairs legacy state.
// Removing an unrelated package while a pre-existing collision
// persists unchanged is refused, since that commit would seal a new
// generation carrying the same collision.

// prospectiveDBForCollisionCheck mirrors the DB mutations
// commitPackagePlan applies (plan artifacts become InstalledPackage
// records keyed by store dir; plan.Resolved becomes the profile
// closure) without touching disk, so collision validation can run
// before extraction and on dry-run.
func prospectiveDBForCollisionCheck(db domain.Database, plan *PackagePlan, newSettings domain.Settings) domain.Database {
	candidate := store.CloneDatabase(db)
	for _, artifact := range plan.Artifacts {
		dir := store.PackageDirectory(artifact.Hash, artifact.Manifest.Name, artifact.Manifest.Version)
		candidate.Artifacts[dir] = installedPackageFromArtifact(artifact)
	}
	if plan.Resolved != nil && newSettings.ProfileName != "" {
		for _, pkg := range plan.Resolved {
			candidate.Artifacts[pkg.Dir] = pkg
		}
		store.SetProfileClosure(&candidate, newSettings.ProfileName, plan.Resolved)
	} else {
		for _, removed := range plan.RemoveArtifacts {
			delete(candidate.Artifacts, removed.Dir)
		}
	}
	return candidate
}

// canonicalEnabledCopy returns a settings copy whose Enabled specs are
// silently canonicalized (legacy name==version migrated) for collision
// computation. Unlike NormalizeSettings it emits no warnings and never
// fails: an unparseable spec is left as-is and the link-map walk
// reports it.
func canonicalEnabledCopy(settings domain.Settings) domain.Settings {
	copied := config.CloneSettings(settings)
	for i, spec := range copied.Enabled {
		if canonical, _, err := gversion.CanonicalizeStoredSpec(spec); err == nil {
			copied.Enabled[i] = canonical
		}
	}
	return copied
}

func collisionKey(collision config.LinkCollision) string {
	return collision.Path + "\x00" + strings.Join(collision.Packages, "\x00")
}

// collisionsStrictlyShrink reports whether every resulting collision
// already existed before the commit and at least one is gone.
func collisionsStrictlyShrink(before, after []config.LinkCollision) bool {
	if len(after) >= len(before) {
		return false
	}
	beforeKeys := make(map[string]bool, len(before))
	for _, collision := range before {
		beforeKeys[collisionKey(collision)] = true
	}
	for _, collision := range after {
		if !beforeKeys[collisionKey(collision)] {
			return false
		}
	}
	return true
}

// validatePlanLinkCollisions refuses a commit whose resulting profile
// closure maps one bin/<name> destination to two different packages,
// unless the collision set strictly shrinks versus the pre-commit
// closure (see file doc). It uses config.LinkCollisions — the same
// link-map computation BuildLinkChanges applies at commit time.
func validatePlanLinkCollisions(paths platform.AppPaths, db domain.Database, plan *PackagePlan, oldSettings, newSettings domain.Settings) error {
	candidate := prospectiveDBForCollisionCheck(db, plan, newSettings)
	newSettings = canonicalEnabledCopy(newSettings)
	collisions, err := config.LinkCollisions(paths, candidate, newSettings)
	if err != nil {
		return err
	}
	if len(collisions) == 0 {
		return nil
	}
	before, beforeErr := config.LinkCollisions(paths, db, canonicalEnabledCopy(oldSettings))
	if beforeErr != nil {
		before = nil
	}
	if collisionsStrictlyShrink(before, collisions) {
		return nil
	}
	return apperrors.New("binary_conflict", collisions[0].Detail())
}
