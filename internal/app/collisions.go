package app

import (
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
// repair-friendly (PROFILE-P3 police must-fix): the commit proceeds
// iff it makes repair progress — for every path colliding after the
// commit, the after owner-set is a strict subset of the before
// owner-set (no new owners or paths anywhere), AND at least one
// collision relation is removed overall (some before-colliding path
// has fewer owners after, or is gone). Removing one collider from a
// 3-way collision (A,B,C → A,B) therefore proceeds as an intermediate
// repair step even though the result still collides; removing an
// unrelated package while a pre-existing collision persists unchanged
// is refused, since that commit would seal a new generation carrying
// the same collision without progress.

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

func ownerSet(collision config.LinkCollision) map[string]bool {
	set := make(map[string]bool, len(collision.Packages))
	for _, owner := range collision.Packages {
		set[owner] = true
	}
	return set
}

// collisionsRepairProgress reports whether `after` makes repair
// progress over `before` (PROFILE-P3 police must-fix definition):
// every path colliding in `after` has an owner-set that is a strict
// subset of its `before` owner-set (so no new owners and no new
// colliding paths appear), and at least one collision relation is
// removed overall — some before-colliding path has fewer owners in
// `after`, or is gone entirely. Paths colliding only in `before` are
// fully repaired and fine.
func collisionsRepairProgress(before, after []config.LinkCollision) bool {
	beforeByPath := make(map[string]map[string]bool, len(before))
	for _, collision := range before {
		beforeByPath[collision.Path] = ownerSet(collision)
	}
	afterByPath := make(map[string]map[string]bool, len(after))
	for _, collision := range after {
		afterByPath[collision.Path] = ownerSet(collision)
	}
	for path, afterOwners := range afterByPath {
		beforeOwners, existed := beforeByPath[path]
		if !existed || len(afterOwners) >= len(beforeOwners) {
			return false
		}
		for owner := range afterOwners {
			if !beforeOwners[owner] {
				return false
			}
		}
	}
	for path, beforeOwners := range beforeByPath {
		if len(afterByPath[path]) < len(beforeOwners) {
			return true
		}
	}
	return false
}

// collisionUnchanged reports whether `after`'s first collision is
// identical (same path, same owners) to a pre-commit collision —
// used to word the refusal for a pre-existing collision.
func collisionUnchanged(before []config.LinkCollision, after config.LinkCollision) bool {
	afterOwners := ownerSet(after)
	for _, collision := range before {
		if collision.Path != after.Path {
			continue
		}
		beforeOwners := ownerSet(collision)
		if len(beforeOwners) != len(afterOwners) {
			continue
		}
		same := true
		for owner := range afterOwners {
			if !beforeOwners[owner] {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}

// validatePlanLinkCollisions refuses a commit whose resulting profile
// closure maps one bin/<name> destination to two different packages,
// unless the commit makes repair progress versus the pre-commit
// closure (see file doc). It uses config.LinkCollisions — the same
// link-map computation BuildLinkChanges applies at commit time.
func validatePlanLinkCollisions(paths platform.AppPaths, db domain.Database, plan *PackagePlan, oldSettings, newSettings domain.Settings) error {
	_, err := validatePlanLinkCollisionsMode(paths, db, plan, oldSettings, newSettings)
	return err
}

// validatePlanLinkCollisionsMode additionally reports whether the
// commit was allowed only as a repair-progress step whose resulting
// closure still collides (repair=true, err=nil). commitPackagePlan
// uses it to let the launcher/link stages apply first-claimant
// targets for that intermediate state instead of refusing strictly
// there; all other callers already refused non-repair collisions, so
// strictness elsewhere is unchanged.
func validatePlanLinkCollisionsMode(paths platform.AppPaths, db domain.Database, plan *PackagePlan, oldSettings, newSettings domain.Settings) (bool, error) {
	candidate := prospectiveDBForCollisionCheck(db, plan, newSettings)
	newSettings = canonicalEnabledCopy(newSettings)
	collisions, err := config.LinkCollisions(paths, candidate, newSettings)
	if err != nil {
		return false, err
	}
	if len(collisions) == 0 {
		return false, nil
	}
	before, beforeErr := config.LinkCollisions(paths, db, canonicalEnabledCopy(oldSettings))
	if beforeErr != nil {
		before = nil
	}
	if collisionsRepairProgress(before, collisions) {
		return true, nil
	}
	detail := collisions[0].Detail()
	if collisionUnchanged(before, collisions[0]) {
		detail = "pre-existing collision: " + detail
	}
	return false, apperrors.New("binary_conflict", detail)
}
