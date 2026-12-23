package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
	gversion "github.com/oversonv/snowman/internal/version"
)

// DownloadProgressItem describes a package scheduled for download.
type DownloadProgressItem struct {
	Name  string
	Total int64
}

// ExecutionOptions carries explicit per-invocation context, caching, dry-run,
// confirmation, and progress controls into application operations.
type ExecutionOptions struct {
	Ctx                context.Context
	DryRun             bool
	Yes                bool
	CacheDir           string
	ForceRefresh       bool
	StopProgress       func()
	OnResolveStart     func()
	OnResolveStep      func(name, version string)
	OnDownloadStart    func(items []DownloadProgressItem)
	OnDownloadProgress func(name string, done, total int64)
	OnInstallStart     func(total int)
	OnInstallProgress  func(done, total int)
	// ProfileCommitHook (ATOMIC-P4 fault-injection seam): when set, the
	// store-wide env update invokes it with the profile filename before
	// committing that profile's job; a non-nil error aborts the switch
	// phase and rolls already-committed profiles back to their previous
	// generations. Nil in production; tests only.
	ProfileCommitHook func(profileName string) error
	// Flags lane F1 (spec 02 §A): set by the CLI after parse/gating;
	// consumed by the later resolver (NoDeps/Reinstall/Force) and
	// output (Quiet/NoColor) lanes.
	NoDeps    bool
	Reinstall bool
	Force     bool
	Quiet     bool
	NoColor   bool
}

func (o ExecutionOptions) context() context.Context {
	if o.Ctx != nil {
		return o.Ctx
	}
	return context.Background()
}

func (o ExecutionOptions) cacheOptions() repository.CacheOptions {
	return repository.CacheOptions{
		CacheDir:     o.CacheDir,
		ForceRefresh: o.ForceRefresh,
		DryRun:       o.DryRun,
	}
}

type pendingPackageDownload struct {
	ChannelURL string
	Name       string
	Version    string
	Entry      domain.RepositoryVersion
	Repo       string
}

// explicitPin is a package+version named explicitly on the install
// command line (spec 02 §B.1). Version is the concrete version selected
// from the index (a "latest" request is already resolved by the time the
// pin is recorded), Repo is the channel it resolved in.
type explicitPin struct {
	Repo    string
	Name    string
	Version string
}

type PackagePlan struct {
	Artifacts map[string]domain.PackageArtifact
	Resolved  map[string]domain.InstalledPackage
	// ExplicitPins (spec 02 §B.1, lane F2) carries the command-line
	// pins keyed by normalized package name. Dependency resolution
	// prefers a satisfying pin over installed/index versions and
	// reports dependency_conflict for a violating pin.
	ExplicitPins map[string]explicitPin
	// ExplicitRoots marks the normalized names named on the install
	// command line; --reinstall applies only to those, never to
	// unrelated previously enabled roots re-resolved for the closure.
	ExplicitRoots map[string]bool
	Frozen        map[string]string
	// FrozenGlobal, when non-nil, replaces the global freeze registry
	// (Database.FrozenPackages) at commit. FrozenProfiles, when
	// non-nil, replaces the named profiles' per-profile frozen maps at
	// commit (used by unfreeze to clear pins across all profiles).
	FrozenGlobal       map[string]string
	FrozenProfiles     map[string]map[string]string
	ActivateGeneration string
	// DeclarationDeltas (Phase 2 declaration/state split) are the ONLY
	// caller-sanctioned edits to the user-owned profiles/<name>.toml
	// `enabled` declaration that commitPackagePlan may write: explicit
	// named-package deltas from env install/remove (add/refresh/remove
	// that one entry) and env update version bumps for packages it
	// actually updated. Each delta is applied in place to the RAW file
	// entries (untouched entries preserved verbatim, in file order);
	// a nil/empty list means the commit must not rewrite the declaration
	// at all (other than the in-place legacy name==version
	// canonicalization, the pre-existing migration write). Internal
	// normalized Enabled on Settings still drives closure/link/generation
	// computation and is never itself persisted wholesale any more.
	DeclarationDeltas []profileDeclarationDelta
	// DeclarationReplacement, when HasDeclarationReplacement, replaces
	// the whole declaration entry list. Set ONLY by rollback, whose
	// explicit purpose is restoring the sealed generation's Enabled
	// to the file (existing rollback tests pin this); every other op
	// leaves it unset and may write only named deltas.
	DeclarationReplacement    []string
	HasDeclarationReplacement bool
	Resolving                 map[string]bool
	Replace                   map[string]bool
	Indexes                   map[string]domain.RepositoryIndex
	DownloadSizes             map[string]int64
	PendingDownloads          map[string]pendingPackageDownload
	RemoveArtifacts           []domain.InstalledPackage
	VerifiedDirs              map[string]error
	ParallelDownload          bool
	Opts                      ExecutionOptions
	resolveStartOnce          *sync.Once
	// resolveDepth (Phase 7): nesting depth of ResolvePackage calls on
	// this plan. 0 at entry means this call is a top-level root resolve;
	// outermost failure cleanup keys off it (see ResolvePackage).
	resolveDepth int
	// constraintSrc records every dependency constraint seen for a
	// normalized package name during this plan's resolution, keyed by
	// REQUIRER (the package whose dependency edge carried it), each
	// list in first-seen order, deduplicated. Selection intersects
	// ALL of them (effectiveConstraint), so a diamond (A→C, B→C)
	// resolves C once at the highest version satisfying every
	// requirer, regardless of which requirer is visited first.
	// Provenance matters on eviction: constraints recorded by an
	// evicted version's edges are dropped with its subtree (see
	// pruneEvictedSubtree); constraints recorded by other requirers
	// of the same name survive. Records are otherwise monotonic
	// within a plan (not undo-journaled).
	constraintSrc map[string]map[string][]string
	// resolveEdges is the direct-edge provenance of current
	// selections: parent key -> child keys its successful dependency
	// walk resolved. Together with resolutionRoots it lets eviction
	// prune exactly the packages reachable only through the evicted
	// version (police must-fix, SOLVER-P7).
	resolveEdges map[string][]string
	// resolutionRoots marks keys resolved through outermost
	// ResolvePackage calls — the reachability seeds for pruning.
	resolutionRoots map[string]bool
	// undo is the PERF-09 rollback journal: non-nil only while a
	// dependency-alternative attempt is in flight (see planUndoJournal).
	undo *planUndoJournal
	// artifactIndex indexes db.Artifacts by normalized name (PERF-09),
	// built lazily once per db.Artifacts map identity/length. The db is
	// treated as immutable for the duration of a resolve on this plan,
	// as it already was by the resolver (packages are read, never
	// written, during resolution).
	artifactIndex       map[string][]domain.InstalledPackage
	artifactIndexMapPtr uintptr
	artifactIndexMapLen int
	artifactIndexBuilt  bool
}

// profileDeclarationDelta is one explicit named-package edit to the
// user-owned profile declaration file. Remove=true deletes that
// package's entry (Version ignored); otherwise the entry is upserted
// in place (position preserved) or appended with the concrete Version.
type profileDeclarationDelta struct {
	Name    string
	Version string
	// Channel, when non-empty, upserts the qualified canonical form
	// <channel>#<name>#<version>; empty keeps the legacy grace form.
	Channel string
	Remove  bool
}

func NewPackagePlan() *PackagePlan {
	return newPackagePlanWithOptions(ExecutionOptions{})
}

func newPackagePlanWithOptions(opts ExecutionOptions) *PackagePlan {
	return &PackagePlan{
		Artifacts:        map[string]domain.PackageArtifact{},
		Resolved:         map[string]domain.InstalledPackage{},
		ExplicitPins:     map[string]explicitPin{},
		ExplicitRoots:    map[string]bool{},
		Resolving:        map[string]bool{},
		Replace:          map[string]bool{},
		Indexes:          map[string]domain.RepositoryIndex{},
		DownloadSizes:    map[string]int64{},
		PendingDownloads: map[string]pendingPackageDownload{},
		VerifiedDirs:     map[string]error{},
		constraintSrc:    map[string]map[string][]string{},
		resolveEdges:     map[string][]string{},
		resolutionRoots:  map[string]bool{},
		Opts:             opts,
		resolveStartOnce: &sync.Once{},
	}
}

// planUndoJournal is the PERF-09 replacement for clone-per-alternative
// snapshots: resolveDependencyGroup attempts now run in place on the plan,
// and every map write made through the put* helpers records the prior
// (value, existed) pair under the current checkpoint mark. Rolling back
// replays records newest-first, restoring overwritten values and deleting
// added keys — byte-identical to discarding a cloned plan, at O(writes)
// instead of O(plan size) per attempt.
//
// Mutation analysis (verified by grep over all resolve paths): the only
// plan maps written while resolving are Artifacts, Resolved, Resolving,
// Replace, DownloadSizes and PendingDownloads — exactly the six journaled
// here. Frozen, RemoveArtifacts, ActivateGeneration and ParallelDownload
// are set by top-level callers before resolution and never written during
// it, so the old clone's copies of them were dead weight. (Phase 7
// follow-up: pruneEvictedSubtree additionally deletes from
// resolveEdges/constraintSrc, journaled via delEdges/
// delConstraint* into the edges/constraints segments above.)
// VerifiedDirs and
// Indexes are intentionally NOT journaled: clones shared them too
// (VER-01/PERF-02), and their writes are write-once caches whose retention
// across a failed alternative is the pre-existing behaviour.
type planUndoEntry[V any] struct {
	key     string
	old     V
	existed bool
}

type planUndoMark struct {
	artifacts, resolved, resolving, replace, downloadSizes, pending int
	edges, constraints                                              int
}

type planUndoJournal struct {
	marks         []planUndoMark
	artifacts     []planUndoEntry[domain.PackageArtifact]
	resolved      []planUndoEntry[domain.InstalledPackage]
	resolving     []planUndoEntry[bool]
	replace       []planUndoEntry[bool]
	downloadSizes []planUndoEntry[int64]
	pending       []planUndoEntry[pendingPackageDownload]
	// edges / constraints (Phase 7 follow-up): pruneEvictedSubtree
	// deletions from resolveEdges and constraintSrc are journaled
	// here so an ENCLOSING alternatives rollback (not just the
	// eviction attempt's own local snapshot) restores pruned
	// subtree entries. Constraint entries hold a deep copy of the
	// whole per-key by-requirer map (value type map[string][]string).
	edges       []planUndoEntry[[]string]
	constraints []planUndoEntry[map[string][]string]
}

func (p *PackagePlan) undoMark() {
	if p.undo == nil {
		p.undo = &planUndoJournal{}
	}
	j := p.undo
	j.marks = append(j.marks, planUndoMark{
		artifacts: len(j.artifacts), resolved: len(j.resolved),
		resolving: len(j.resolving), replace: len(j.replace),
		downloadSizes: len(j.downloadSizes), pending: len(j.pending),
		edges: len(j.edges), constraints: len(j.constraints),
	})
}

// undoSuccess pops the top checkpoint, keeping its records so an enclosing
// attempt can still roll them back. When the outermost mark pops the
// journal is emptied, bounding retained memory to one resolve.
func (p *PackagePlan) undoSuccess() {
	j := p.undo
	j.marks = j.marks[:len(j.marks)-1]
	if len(j.marks) == 0 {
		j.artifacts, j.resolved, j.resolving = j.artifacts[:0], j.resolved[:0], j.resolving[:0]
		j.replace, j.downloadSizes, j.pending = j.replace[:0], j.downloadSizes[:0], j.pending[:0]
		j.edges, j.constraints = j.edges[:0], j.constraints[:0]
	}
}

func rollbackEntries[V any](entries []planUndoEntry[V], from int, m map[string]V) {
	for i := len(entries) - 1; i >= from; i-- {
		if entries[i].existed {
			m[entries[i].key] = entries[i].old
		} else {
			delete(m, entries[i].key)
		}
	}
}

// undoRollback restores every journaled write made since the top checkpoint
// and pops it.
func (p *PackagePlan) undoRollback() {
	j := p.undo
	mark := j.marks[len(j.marks)-1]
	rollbackEntries(j.artifacts, mark.artifacts, p.Artifacts)
	rollbackEntries(j.resolved, mark.resolved, p.Resolved)
	rollbackEntries(j.resolving, mark.resolving, p.Resolving)
	rollbackEntries(j.replace, mark.replace, p.Replace)
	rollbackEntries(j.downloadSizes, mark.downloadSizes, p.DownloadSizes)
	rollbackEntries(j.pending, mark.pending, p.PendingDownloads)
	rollbackEntries(j.edges, mark.edges, p.resolveEdges)
	rollbackEntries(j.constraints, mark.constraints, p.constraintSrc)
	j.artifacts = j.artifacts[:mark.artifacts]
	j.resolved = j.resolved[:mark.resolved]
	j.resolving = j.resolving[:mark.resolving]
	j.replace = j.replace[:mark.replace]
	j.downloadSizes = j.downloadSizes[:mark.downloadSizes]
	j.pending = j.pending[:mark.pending]
	j.edges = j.edges[:mark.edges]
	j.constraints = j.constraints[:mark.constraints]
	j.marks = j.marks[:len(j.marks)-1]
}

func (p *PackagePlan) undoActive() bool {
	return p.undo != nil && len(p.undo.marks) > 0
}

func (p *PackagePlan) putArtifact(key string, value domain.PackageArtifact) {
	if p.undoActive() {
		old, ok := p.Artifacts[key]
		p.undo.artifacts = append(p.undo.artifacts, planUndoEntry[domain.PackageArtifact]{key, old, ok})
	}
	p.Artifacts[key] = value
}

func (p *PackagePlan) putResolved(key string, value domain.InstalledPackage) {
	if p.undoActive() {
		old, ok := p.Resolved[key]
		p.undo.resolved = append(p.undo.resolved, planUndoEntry[domain.InstalledPackage]{key, old, ok})
	}
	p.Resolved[key] = value
}

func (p *PackagePlan) putResolving(key string) {
	if p.undoActive() {
		old, ok := p.Resolving[key]
		p.undo.resolving = append(p.undo.resolving, planUndoEntry[bool]{key, old, ok})
	}
	p.Resolving[key] = true
}

func (p *PackagePlan) putReplace(key string) {
	if p.undoActive() {
		old, ok := p.Replace[key]
		p.undo.replace = append(p.undo.replace, planUndoEntry[bool]{key, old, ok})
	}
	p.Replace[key] = true
}

func (p *PackagePlan) putDownloadSize(key string, value int64) {
	if p.undoActive() {
		old, ok := p.DownloadSizes[key]
		p.undo.downloadSizes = append(p.undo.downloadSizes, planUndoEntry[int64]{key, old, ok})
	}
	p.DownloadSizes[key] = value
}

func (p *PackagePlan) putPendingDownload(key string, value pendingPackageDownload) {
	if p.undoActive() {
		old, ok := p.PendingDownloads[key]
		p.undo.pending = append(p.undo.pending, planUndoEntry[pendingPackageDownload]{key, old, ok})
	}
	p.PendingDownloads[key] = value
}

// Journaled deletes (Phase 7 follow-up): pruneEvictedSubtree removes
// entries from the six PERF-09 maps plus resolveEdges/constraintSrc.
// A raw delete would be invisible to an ENCLOSING alternatives-group
// rollback: the journal would restore the evicted provider's old
// version (its put was journaled) but not the pruned subtree, leaving
// a silently broken closure. These helpers record the prior
// (value, existed) pair exactly like put*, so any enclosing
// undoRollback restores pruned entries. No-op (and no journal entry)
// when the key is absent.
func (p *PackagePlan) delArtifact(key string) {
	old, ok := p.Artifacts[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.artifacts = append(p.undo.artifacts, planUndoEntry[domain.PackageArtifact]{key, old, ok})
	}
	delete(p.Artifacts, key)
}

func (p *PackagePlan) delResolved(key string) {
	old, ok := p.Resolved[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.resolved = append(p.undo.resolved, planUndoEntry[domain.InstalledPackage]{key, old, ok})
	}
	delete(p.Resolved, key)
}

func (p *PackagePlan) delReplace(key string) {
	old, ok := p.Replace[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.replace = append(p.undo.replace, planUndoEntry[bool]{key, old, ok})
	}
	delete(p.Replace, key)
}

func (p *PackagePlan) delDownloadSize(key string) {
	old, ok := p.DownloadSizes[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.downloadSizes = append(p.undo.downloadSizes, planUndoEntry[int64]{key, old, ok})
	}
	delete(p.DownloadSizes, key)
}

func (p *PackagePlan) delPendingDownload(key string) {
	old, ok := p.PendingDownloads[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.pending = append(p.undo.pending, planUndoEntry[pendingPackageDownload]{key, old, ok})
	}
	delete(p.PendingDownloads, key)
}

func (p *PackagePlan) delEdges(key string) {
	old, ok := p.resolveEdges[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.edges = append(p.undo.edges, planUndoEntry[[]string]{key, old, ok})
	}
	delete(p.resolveEdges, key)
}

// copyConstraintEntry deep-copies one constraintSrc entry (outer map
// plus each requirer's slice) for journaling/snapshotting.
func copyConstraintEntry(byRequirer map[string][]string) map[string][]string {
	copied := make(map[string][]string, len(byRequirer))
	for requirer, list := range byRequirer {
		copied[requirer] = append([]string(nil), list...)
	}
	return copied
}

// delConstraintKey journaled-deletes a whole constraintSrc entry.
func (p *PackagePlan) delConstraintKey(key string) {
	old, ok := p.constraintSrc[key]
	if !ok {
		return
	}
	if p.undoActive() {
		p.undo.constraints = append(p.undo.constraints, planUndoEntry[map[string][]string]{key, copyConstraintEntry(old), ok})
	}
	delete(p.constraintSrc, key)
}

// delConstraintRequirer journaled-deletes one requirer's records for
// key (one journal entry holding the whole pre-delete entry, so
// rollback restores it wholesale), dropping the key itself when its
// last requirer goes away.
func (p *PackagePlan) delConstraintRequirer(key, requirer string) {
	old, ok := p.constraintSrc[key]
	if !ok {
		return
	}
	if _, present := old[requirer]; !present {
		return
	}
	if p.undoActive() {
		p.undo.constraints = append(p.undo.constraints, planUndoEntry[map[string][]string]{key, copyConstraintEntry(old), ok})
	}
	delete(p.constraintSrc[key], requirer)
	if len(p.constraintSrc[key]) == 0 {
		delete(p.constraintSrc, key)
	}
}

// artifactCandidates returns db.Artifacts entries with the given normalized
// name from the plan's once-per-db index, replacing the linear scan of all
// artifacts on every ResolvePackage call (PERF-09). The fingerprint is the
// Artifacts map identity plus length; a different map, or in-place growth
// of the same map, rebuilds. Same-length content swaps of the same map
// between resolves on one plan are not detected — the resolver already
// treats db as immutable during a resolve.
func (p *PackagePlan) artifactCandidates(db domain.Database, key string) []domain.InstalledPackage {
	if len(db.Artifacts) == 0 {
		return nil
	}
	mapPtr := reflect.ValueOf(db.Artifacts).Pointer()
	if !p.artifactIndexBuilt || p.artifactIndexMapPtr != mapPtr || p.artifactIndexMapLen != len(db.Artifacts) {
		index := make(map[string][]domain.InstalledPackage, len(db.Artifacts))
		for _, candidate := range db.Artifacts {
			name := gversion.NormalizePackageName(candidate.Name)
			index[name] = append(index[name], candidate)
		}
		// Phase 7: db.Artifacts is a map; sort each candidate list
		// so the cached-artifact pick below is deterministic
		// (first verified match) regardless of iteration order.
		for name := range index {
			candidates := index[name]
			sort.Slice(candidates, func(i, j int) bool {
				if candidates[i].Dir != candidates[j].Dir {
					return candidates[i].Dir < candidates[j].Dir
				}
				if candidates[i].Version != candidates[j].Version {
					return candidates[i].Version < candidates[j].Version
				}
				return candidates[i].Hash < candidates[j].Hash
			})
			index[name] = candidates
		}
		p.artifactIndex = index
		p.artifactIndexMapPtr = mapPtr
		p.artifactIndexMapLen = len(db.Artifacts)
		p.artifactIndexBuilt = true
	}
	return p.artifactIndex[key]
}

func verifyStoredPackageCached(paths platform.AppPaths, plan *PackagePlan, p domain.InstalledPackage) error {
	if plan != nil && plan.VerifiedDirs != nil && p.Dir != "" {
		if cachedErr, ok := plan.VerifiedDirs[p.Dir]; ok {
			return cachedErr
		}
		err := store.VerifyStoredPackage(paths, p)
		plan.VerifiedDirs[p.Dir] = err
		return err
	}
	return store.VerifyStoredPackage(paths, p)
}

// packageFrozen reports whether key==version is frozen, preferring the
// plan's target frozen map, then db.ProfileFrozen[settings.ProfileName].
// DatabaseForProfile preserves that profile's frozen map, so profile-scoped
// views resolve here too. No per-package bool exists to fall back to.
// repositoryEntryArchitectureMatches checks the SPKG GOARCH value against the manifest.
func repositoryEntryArchitectureMatches(entry domain.RepositoryVersion, manifestArchitecture string) bool {
	if entry.Architecture == "all" || manifestArchitecture == "all" {
		return true
	}
	return entry.Architecture == "" || strings.EqualFold(entry.Architecture, manifestArchitecture)
}

func packageFrozen(plan *PackagePlan, db domain.Database, settings domain.Settings, key, version string) bool {
	// Global registry first (authoritative when the plan carries a
	// replacement map, e.g. an unfreeze in flight).
	if plan != nil && plan.FrozenGlobal != nil {
		if gversion.Equal(plan.FrozenGlobal[key], version) {
			return true
		}
	} else if gversion.Equal(db.FrozenPackages[key], version) {
		return true
	}
	if plan != nil && plan.Frozen != nil {
		return gversion.Equal(plan.Frozen[key], version)
	}
	if settings.ProfileName != "" {
		if frozen, ok := db.ProfileFrozen[settings.ProfileName]; ok {
			return gversion.Equal(frozen[key], version)
		}
	}
	return false
}

// resolutionConflict is one unsatisfiable dependency edge collected
// during the graph/selection phase (Phase 7). line is the fully
// rendered "requirer requires dep: detail" entry.
type resolutionConflict struct {
	code string
	line string
}

// combinedDependencyError renders ALL collected conflicts as one
// error: detail lines sorted (deterministic regardless of traversal
// order) and deduplicated, code dependency_conflict when any edge is
// a conflict, else dependency_not_found — the same two codes the
// resolver used per-edge before Phase 7; no new codes. cause (the
// first failure encountered) is preserved in the wrap chain.
func combinedDependencyError(conflicts []resolutionConflict, cause error) error {
	lines := make([]string, 0, len(conflicts))
	code := "dependency_not_found"
	for _, c := range conflicts {
		lines = append(lines, c.line)
		if c.code == "dependency_conflict" {
			code = "dependency_conflict"
		}
	}
	sort.Strings(lines)
	deduped := lines[:0]
	for i, line := range lines {
		if i == 0 || line != lines[i-1] {
			deduped = append(deduped, line)
		}
	}
	lines = deduped
	detail := strings.Join(lines, "; ")
	if cause != nil {
		return apperrors.Wrap(code, detail, cause)
	}
	return apperrors.New(code, detail)
}

// recordConstraint stores one dependency constraint for key under
// its requirer (empty requirer = unattributed edge, never pruned by
// an eviction), first-seen order, deduplicated by exact equality.
// Empty constraints are recorded too — effectiveConstraint decides.
func (p *PackagePlan) recordConstraint(key, requirer, constraint string) {
	if p.constraintSrc == nil {
		p.constraintSrc = map[string]map[string][]string{}
	}
	if p.constraintSrc[key] == nil {
		p.constraintSrc[key] = map[string][]string{}
	}
	for _, existing := range p.constraintSrc[key][requirer] {
		if existing == constraint {
			return
		}
	}
	p.constraintSrc[key][requirer] = append(p.constraintSrc[key][requirer], constraint)
}

// effectiveConstraint intersects every recorded constraint for key
// from every requirer (comma-joined; version.Satisfies requires all
// parts to hold; requirers iterated in sorted order for a stable
// string). The current edge's constraint is included by exact-part
// membership, never substring matching. Falls back to current alone.
func (p *PackagePlan) effectiveConstraint(key, current string) string {
	parts := []string{}
	seen := map[string]bool{}
	add := func(c string) {
		if strings.TrimSpace(c) == "" || seen[c] {
			return
		}
		seen[c] = true
		parts = append(parts, c)
	}
	requirers := make([]string, 0, len(p.constraintSrc[key]))
	for requirer := range p.constraintSrc[key] {
		requirers = append(requirers, requirer)
	}
	sort.Strings(requirers)
	for _, requirer := range requirers {
		for _, c := range p.constraintSrc[key][requirer] {
			add(c)
		}
	}
	add(current)
	return strings.Join(parts, ", ")
}

// recordEdge notes that parent's successful dependency walk resolved
// child (direct edge provenance for eviction pruning).
func (p *PackagePlan) recordEdge(parent, child string) {
	if parent == "" || child == "" {
		return
	}
	if p.resolveEdges == nil {
		p.resolveEdges = map[string][]string{}
	}
	for _, existing := range p.resolveEdges[parent] {
		if existing == child {
			return
		}
	}
	p.resolveEdges[parent] = append(p.resolveEdges[parent], child)
}

// recordRoot marks a key resolved through an outermost
// ResolvePackage call (reachability seed for pruning).
func (p *PackagePlan) recordRoot(key string) {
	if p.resolutionRoots == nil {
		p.resolutionRoots = map[string]bool{}
	}
	p.resolutionRoots[key] = true
}

// evictionSnapshot captures everything pruneEvictedSubtree removed,
// so a failed re-resolution attempt can restore the pre-eviction
// state exactly. Prune deletions are also undo-journaled (del*
// helpers), so enclosing rollbacks restore them too; this local
// snapshot makes the immediate-attempt restore independent of
// journal replay order (values are identical, writes idempotent).
type evictionSnapshot struct {
	keys        []string // pruned keys + provider key
	resolved    map[string]domain.InstalledPackage
	pending     map[string]pendingPackageDownload
	sizes       map[string]int64
	artifacts   map[string]domain.PackageArtifact
	replace     map[string]bool
	edges       map[string][]string
	edgePresent map[string]bool
	constraints map[string]map[string][]string // affected key -> requirer -> list copy
}

// pruneEvictedSubtree removes, for the evicted providerKey, every
// package reachable ONLY through the evicted version's dependency
// edges (police must-fix: stale transitive entries from the evicted
// version otherwise leak into the closure, making it visit-order
// dependent). Reachability is re-derived from the roots over the
// CURRENT selections' edges (recorded resolveEdges unioned with
// edges parsed from Resolved.Dependencies, which covers installed/
// seeded packages whose walks predate edge recording), never
// traversing the evicted version's outgoing edges. Constraint
// records written by evicted/pruned requirers are dropped;
// records from surviving requirers of the same names stay. The
// provider's own entries and outgoing records are dropped too
// (its new selection re-records them). Returns a snapshot for
// rollback. Graph phase only — no downloads are started here.
func (p *PackagePlan) pruneEvictedSubtree(providerKey string) *evictionSnapshot {
	// Old subtree: providerKey plus everything reachable from it
	// over recorded edges.
	subtree := map[string]bool{providerKey: true}
	queue := []string{providerKey}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range p.resolveEdges[cur] {
			if !subtree[child] {
				subtree[child] = true
				queue = append(queue, child)
			}
		}
	}
	// Adjacency over current selections: recorded edges unioned
	// with edges parsed from each resolved package's dependency
	// specs (alternatives that name a resolved key; virtual names
	// resolve via recorded edges only).
	adjacency := map[string][]string{}
	addEdge := func(from, to string) {
		if from == to {
			return
		}
		for _, existing := range adjacency[from] {
			if existing == to {
				return
			}
		}
		adjacency[from] = append(adjacency[from], to)
	}
	for from, children := range p.resolveEdges {
		for _, child := range children {
			addEdge(from, child)
		}
	}
	for from, pkg := range p.Resolved {
		for _, dep := range pkg.Dependencies {
			alts, parseErr := store.ParseDependencyGroup(dep)
			if parseErr != nil {
				continue
			}
			for _, alt := range alts {
				key := gversion.NormalizePackageName(alt[0])
				if _, ok := p.Resolved[key]; ok {
					addEdge(from, key)
				}
			}
		}
	}
	// Reachable from roots without traversing the evicted
	// version's outgoing edges.
	reachable := map[string]bool{}
	var visit func(key string)
	visit = func(key string) {
		if reachable[key] {
			return
		}
		reachable[key] = true
		if key == providerKey {
			return // old outgoing edges die with the evicted version
		}
		for _, child := range adjacency[key] {
			visit(child)
		}
	}
	for root := range p.resolutionRoots {
		visit(root)
	}
	for root := range p.ExplicitRoots {
		visit(root)
	}
	pruned := []string{}
	for key := range subtree {
		if key != providerKey && !reachable[key] {
			pruned = append(pruned, key)
		}
	}
	sort.Strings(pruned)

	snap := &evictionSnapshot{
		keys:        append(append([]string{}, pruned...), providerKey),
		resolved:    map[string]domain.InstalledPackage{},
		pending:     map[string]pendingPackageDownload{},
		sizes:       map[string]int64{},
		artifacts:   map[string]domain.PackageArtifact{},
		replace:     map[string]bool{},
		edges:       map[string][]string{},
		edgePresent: map[string]bool{},
		constraints: map[string]map[string][]string{},
	}
	for _, key := range snap.keys {
		if v, ok := p.Resolved[key]; ok {
			snap.resolved[key] = v
		}
		if v, ok := p.PendingDownloads[key]; ok {
			snap.pending[key] = v
		}
		if v, ok := p.DownloadSizes[key]; ok {
			snap.sizes[key] = v
		}
		if v, ok := p.Artifacts[key]; ok {
			snap.artifacts[key] = v
		}
		if v, ok := p.Replace[key]; ok {
			snap.replace[key] = v
		}
		if edges, ok := p.resolveEdges[key]; ok {
			snap.edges[key] = append([]string(nil), edges...)
			snap.edgePresent[key] = true
		}
	}
	// Constraint records to drop: those written BY the provider or
	// any pruned requirer, wherever they were recorded.
	deadRequirers := map[string]bool{providerKey: true}
	for _, key := range pruned {
		deadRequirers[key] = true
	}
	for key, byRequirer := range p.constraintSrc {
		drop := false
		for requirer := range byRequirer {
			if deadRequirers[requirer] {
				drop = true
				break
			}
		}
		// Pruned packages also lose records ABOUT them from
		// surviving requirers: they are no longer selected, and a
		// later live edge re-records on demand.
		if deadRequirers[key] {
			drop = true
		}
		if !drop {
			continue
		}
		copied := map[string][]string{}
		for requirer, list := range byRequirer {
			copied[requirer] = append([]string(nil), list...)
		}
		snap.constraints[key] = copied
	}
	// Apply deletions — journaled (del* helpers), so an enclosing
	// alternatives-group rollback restores the pruned subtree, not
	// just this attempt's local snapshot (police re-audit must-fix).
	// Interaction: on failure of THIS attempt, undoRollback replays
	// these journal entries (restoring the same values the local
	// snapshot holds) and restoreEvictionSnapshot then writes the
	// identical values again — idempotent, no double-apply; the
	// journal segment is truncated by the rollback either way.
	for _, key := range pruned {
		p.delResolved(key)
		p.delPendingDownload(key)
		p.delDownloadSize(key)
		p.delArtifact(key)
		p.delReplace(key)
		p.delEdges(key)
	}
	p.delEdges(providerKey)
	for key := range snap.constraints {
		if deadRequirers[key] {
			p.delConstraintKey(key)
			continue
		}
		dead := []string{}
		for requirer := range p.constraintSrc[key] {
			if deadRequirers[requirer] {
				dead = append(dead, requirer)
			}
		}
		sort.Strings(dead)
		for _, requirer := range dead {
			p.delConstraintRequirer(key, requirer)
		}
	}
	return snap
}

// restoreEvictionSnapshot undoes pruneEvictedSubtree (called after
// undoRollback when the re-resolution attempt failed).
func (p *PackagePlan) restoreEvictionSnapshot(snap *evictionSnapshot) {
	if snap == nil {
		return
	}
	for _, key := range snap.keys {
		if v, ok := snap.resolved[key]; ok {
			p.Resolved[key] = v
		}
		if v, ok := snap.pending[key]; ok {
			p.PendingDownloads[key] = v
		}
		if v, ok := snap.sizes[key]; ok {
			p.DownloadSizes[key] = v
		}
		if v, ok := snap.artifacts[key]; ok {
			p.Artifacts[key] = v
		}
		if v, ok := snap.replace[key]; ok {
			p.Replace[key] = v
		}
		if snap.edgePresent[key] {
			p.resolveEdges[key] = append([]string(nil), snap.edges[key]...)
		} else {
			delete(p.resolveEdges, key)
		}
	}
	for key, byRequirer := range snap.constraints {
		copied := map[string][]string{}
		for requirer, list := range byRequirer {
			copied[requirer] = append([]string(nil), list...)
		}
		p.constraintSrc[key] = copied
	}
}

// ResolvePackage is the deterministic solver entry point (Phase 7,
// B8). Graph collection and selection run purely on index metadata
// (repositoryLoader) plus installed DB state: dependencies come from
// the signed index entry, and downloads are DEFERRED as
// PendingDownloads, executed only by downloadPendingPackages after
// the caller has resolved every root. Selection is therefore fully
// decided before any download starts; on outermost failure the
// pending downloads this call added are removed so a failed resolve
// never leaves downloads queued (seed-repair attempts nested in an
// undo checkpoint keep their pre-existing pending set intact).
func ResolvePackage(paths platform.AppPaths, settings domain.Settings, db domain.Database, plan *PackagePlan, repo, name, version string, allowDowngrade bool) error {
	outermost := plan.resolveDepth == 0
	var beforePending, beforeSizes map[string]bool
	if outermost {
		beforePending = make(map[string]bool, len(plan.PendingDownloads))
		for k := range plan.PendingDownloads {
			beforePending[k] = true
		}
		beforeSizes = make(map[string]bool, len(plan.DownloadSizes))
		for k := range plan.DownloadSizes {
			beforeSizes[k] = true
		}
		// Outermost call = a root of this plan's graph (also when
		// later roots are resolved sequentially on the same plan).
		plan.recordRoot(gversion.NormalizePackageName(name))
	}
	plan.resolveDepth++
	err := resolvePackageInternal(paths, settings, db, plan, repo, name, version, allowDowngrade)
	plan.resolveDepth--
	if err != nil && outermost {
		for k := range plan.PendingDownloads {
			if !beforePending[k] {
				delete(plan.PendingDownloads, k)
			}
		}
		for k := range plan.DownloadSizes {
			if !beforeSizes[k] {
				delete(plan.DownloadSizes, k)
			}
		}
	}
	return err
}

func resolvePackageInternal(paths platform.AppPaths, settings domain.Settings, db domain.Database, plan *PackagePlan, repo, name, version string, allowDowngrade bool) error {
	key := gversion.NormalizePackageName(name)
	// Lane F2 (spec 02 §A): --force bypasses only the downgrade guard
	// (and, in CheckPackageConflicts, the installed-conflict guard).
	// Every other guard site keeps its semantics under --force; see the
	// guard table in .audit/fixers/FLAGS-F2.md.
	effectiveAllowDowngrade := allowDowngrade || plan.Opts.Force
	// --reinstall applies only to packages named on the command line.
	reinstallForced := plan.Opts.Reinstall && plan.ExplicitRoots[key]
	if existing, ok := plan.Artifacts[key]; ok {
		cmp, compareErr := gversion.Compare(existing.Manifest.Version, version)
		if compareErr != nil || cmp != 0 {
			return apperrors.New("dependency_conflict", name+" requires incompatible versions")
		}
		return nil
	}
	if plan.Resolving[key] {
		return apperrors.New("dependency_cycle", name)
	}
	channel, ok := repository.RepositoryChannel(settings, repo)
	if !ok {
		return apperrors.New("channel_not_found", repo)
	}
	if plan.resolveStartOnce == nil {
		plan.resolveStartOnce = &sync.Once{}
	}
	plan.resolveStartOnce.Do(func() {
		if plan.Opts.OnResolveStart != nil {
			plan.Opts.OnResolveStart()
		}
	})
	index, err := repositoryLoader.LoadIndexCached(plan.Opts.context(), channel, plan.Opts.cacheOptions(), plan.Indexes)
	if err != nil {
		return err
	}
	var entry domain.RepositoryVersion
	var resolvedVersion string
	var found bool
	if strings.EqualFold(version, "latest") {
		entry, resolvedVersion, found = repository.LatestRepositoryVersion(index.Packages[key])
	} else {
		entry, resolvedVersion, found = repository.LookupRepositoryVersion(index.Packages[key], version)
	}
	if !found {
		return apperrors.New("version_not_found", name+" "+version)
	}
	version = resolvedVersion
	if conflictErr := CheckPackageConflicts(name, entry.Conflicts, plan, db); conflictErr != nil {
		return conflictErr
	}

	installed, installedExists := db.Packages[key]
	useInstalled := false
	if installedExists {
		if gversion.Equal(installed.Version, version) {
			// Qualified source switch: an installed artifact from a
			// different channel with a different hash than this
			// channel's entry is not reusable — resolution must take
			// the pinned channel's artifact. Identical-hash artifacts
			// and source-less (synthetic) packages keep reuse.
			sourceMismatch := repo != "" && installed.Source != "" && installed.Source != repo && !strings.EqualFold(installed.Hash, entry.SHA256)
			if sourceMismatch {
				plan.putReplace(key)
			} else if verifyStoredPackageCached(paths, plan, installed) == nil {
				if reinstallForced {
					// --reinstall: fall through to a fresh download and
					// mark the stored artifact for replacement instead
					// of reusing the installed copy as-is.
					plan.putReplace(key)
				} else {
					useInstalled = true
				}
			} else {
				plan.putReplace(key)
			}
		}
		if packageFrozen(plan, db, settings, key, installed.Version) && !gversion.Equal(installed.Version, version) {
			return apperrors.New("package_frozen", gversion.FormatPackageVersion(installed.Name, installed.Version))
		}
		cmp, compareErr := gversion.Compare(version, installed.Version)
		if compareErr != nil {
			return apperrors.New("invalid_version", compareErr.Error())
		}
		if cmp < 0 && !effectiveAllowDowngrade {
			return apperrors.New("downgrade_requires_set_update", installed.Name+" "+installed.Version+" -> "+version)
		}
	}

	plan.putResolving(key)
	var cachedArtifact *domain.InstalledPackage
	var plannedPkg *domain.InstalledPackage
	dependencies := []string{}
	if useInstalled {
		dependencies = append(dependencies, installed.Dependencies...)
	} else {
		// --reinstall must re-download even when an identical verified
		// artifact is already in the store, so the cached-artifact
		// shortcut is skipped for forced reinstalls.
		candidates := plan.artifactCandidates(db, key)
		if reinstallForced {
			candidates = nil
		}
		for _, candidate := range candidates {
			if !gversion.Equal(candidate.Version, version) || !strings.EqualFold(candidate.Hash, entry.SHA256) {
				continue
			}
			if verifyStoredPackageCached(paths, plan, candidate) == nil {
				manifestRaw, readErr := os.ReadFile(filepath.Join(paths.Store, candidate.Dir, "package.toml"))
				manifest, parseErr := store.ParsePackageTOML(manifestRaw)
				if readErr != nil || parseErr != nil || entry.Architecture != "" && !repositoryEntryArchitectureMatches(entry, manifest.Architecture) {
					continue
				}
				copy := candidate
				cachedArtifact = &copy
				break
			}
		}
		if cachedArtifact != nil {
			dependencies = append(dependencies, cachedArtifact.Dependencies...)
		} else {
			// Phase 7 (B8): graph/selection phase is pure index
			// metadata in EVERY mode. Dependencies come from the
			// signed index entry; the download itself is deferred
			// as a pending download and executed only by
			// downloadPendingPackages after all roots have been
			// selected (callers already set ParallelDownload, so
			// this preserves the production path; the former
			// serial download-during-resolution branch is gone —
			// it entangled selection with download callbacks and
			// could start downloads before later conflicts were
			// known). Architecture is still verified against the
			// downloaded manifest in downloadPendingPackages.
			dependencies = append(dependencies, parseSPKGDependencyList(entry.Dependencies)...)
			plan.putDownloadSize(key, entry.Size)
			if !plan.Opts.DryRun {
				plan.putPendingDownload(key, pendingPackageDownload{
					ChannelURL: channel.URL,
					Name:       name,
					Version:    version,
					Entry:      entry,
					Repo:       repo,
				})
			}
			plannedPkg = &domain.InstalledPackage{
				Name:         name,
				Version:      version,
				Hash:         entry.SHA256,
				Dir:          store.PackageDirectory(entry.SHA256, name, version),
				Source:       repo,
				Dependencies: append([]string{}, dependencies...),
			}
		}
	}

	// Lane F2 (spec 02 §A): --no-deps skips the dependency closure
	// entirely for every package resolved in this plan. The manifest
	// dependencies stay recorded on the resolved package (metadata);
	// callers that build a whole-profile closure retain previously
	// installed packages themselves (see install.go/update.go).
	if !plan.Opts.NoDeps {
		// Phase 7 (B8): collect EVERY unsatisfiable dependency edge
		// of this package instead of failing on the first, then
		// report them together (sorted, deduplicated). Sibling
		// dependencies are still attempted so independent conflicts
		// surface in one error; no download has started yet because
		// downloads are deferred pending entries (see above) and
		// the outermost ResolvePackage wrapper drops them on error.
		// A dependency_conflict from below (e.g. a violating
		// command-line pin, spec B.1) keeps its code in its entry
		// and is not masked as dependency_not_found.
		var conflicts []resolutionConflict
		var firstErr error
		for _, dependency := range dependencies {
			childKey, dependencyErr := resolveDependencyGroup(paths, settings, db, plan, key, dependency, repo, effectiveAllowDowngrade)
			if dependencyErr == nil {
				plan.recordEdge(key, childKey)
			}
			if dependencyErr != nil {
				if firstErr == nil {
					firstErr = dependencyErr
				}
				code := "dependency_not_found"
				line := name + " requires " + dependency
				if appErr, ok := apperrors.As(dependencyErr); ok {
					if appErr.Code == "dependency_conflict" {
						code = "dependency_conflict"
					}
					if appErr.Detail != "" {
						line += ": " + appErr.Detail
					}
				}
				conflicts = append(conflicts, resolutionConflict{code: code, line: line})
			}
		}
		if len(conflicts) > 0 {
			delete(plan.Resolving, key)
			return combinedDependencyError(conflicts, firstErr)
		}
	}
	delete(plan.Resolving, key)
	if cachedArtifact != nil {
		plan.putResolved(key, *cachedArtifact)
	} else if plannedPkg != nil {
		plan.putResolved(key, *plannedPkg)
	} else if useInstalled {
		plan.putResolved(key, installed)
	}
	if resolved, ok := plan.Resolved[key]; ok {
		if entry.Description != "" {
			resolved.Description = entry.Description
			resolved.Architecture = entry.Architecture
			resolved.Size = entry.Size
		}
		plan.putResolved(key, resolved)
	}
	if plan.Opts.OnResolveStep != nil {
		plan.Opts.OnResolveStep(name, version)
	}
	return nil
}

func parseSPKGDependencyList(raw string) []string {
	parts := strings.Split(raw, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		// The SPKG/2 schema uses package-name strings. Accept the common
		// constraint spelling in migrated indexes as a convenience.
		part = strings.NewReplacer(" ", "", "\t", "", "(", "", ")", "").Replace(part)
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}

func CheckPackageConflicts(name, conflictsField string, plan *PackagePlan, db domain.Database) error {
	if strings.TrimSpace(conflictsField) == "" {
		return nil
	}
	groups := parseSPKGDependencyList(conflictsField)
	selfKey := gversion.NormalizePackageName(name)
	for _, group := range groups {
		alts, altErr := store.ParseDependencyGroup(group)
		if altErr != nil {
			continue
		}
		for _, alt := range alts {
			cKey := gversion.NormalizePackageName(alt[0])
			if cKey == selfKey {
				continue
			}
			constraint := alt[1]
			if resolved, ok := plan.Resolved[cKey]; ok {
				if satisfied, err := gversion.Satisfies(resolved.Version, constraint); err == nil && satisfied {
					return apperrors.New("dependency_conflict", name+" conflicts with "+gversion.FormatPackageVersion(resolved.Name, resolved.Version))
				}
			}
			// Lane F2: --force bypasses only this installed-conflict
			// guard (the conflicting package is left installed; the
			// user owns the inconsistency). A conflict against a
			// package already resolved in this same plan stays guarded.
			if plan != nil && plan.Opts.Force {
				continue
			}
			if installed, ok := db.Packages[cKey]; ok {
				if satisfied, err := gversion.Satisfies(installed.Version, constraint); err == nil && satisfied {
					return apperrors.New("dependency_conflict", name+" conflicts with installed "+gversion.FormatPackageVersion(installed.Name, installed.Version))
				}
			}
		}
	}
	return nil
}

func downloadPendingPackages(plan *PackagePlan) error {
	if len(plan.PendingDownloads) == 0 {
		return nil
	}
	keys := make([]string, 0, len(plan.PendingDownloads))
	for k := range plan.PendingDownloads {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if plan.Opts.OnDownloadStart != nil {
		items := make([]DownloadProgressItem, 0, len(keys))
		for _, k := range keys {
			item := plan.PendingDownloads[k]
			items = append(items, DownloadProgressItem{Name: item.Name, Total: item.Entry.Size})
		}
		plan.Opts.OnDownloadStart(items)
	}

	workers := 4
	if len(keys) < workers {
		workers = len(keys)
	}
	// Downloads stream to disk, so worker count no longer multiplies
	// RAM (PERF-03). Keep a small fixed worker pool to bound concurrent
	// network activity and temporary Store staging files.
	jobs := make(chan string, len(keys))
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)

	// C-1: derived ctx so the first failure cancels in-flight sibling
	// downloads instead of letting them run to completion on a doomed install.
	ctx, cancel := context.WithCancel(plan.Opts.context())
	defer cancel()

	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				mu.Lock()
				failed := firstErr != nil
				mu.Unlock()
				if failed {
					return
				}
				item := plan.PendingDownloads[k]
				var lastTotal int64 = item.Entry.Size
				resolved, downloadErr := downloadRepositoryPackage(ctx, item.ChannelURL, item.Name, item.Version, item.Entry, item.Repo, func(done, total int64) {
					if total > 0 {
						lastTotal = total
					}
					if plan.Opts.OnDownloadProgress != nil {
						plan.Opts.OnDownloadProgress(item.Name, done, lastTotal)
					}
				}, nil)
				if downloadErr == nil && plan.Opts.OnDownloadProgress != nil {
					if lastTotal <= 0 {
						lastTotal = artifactTotalSize(resolved)
					}
					plan.Opts.OnDownloadProgress(item.Name, lastTotal, lastTotal)
				}
				if downloadErr == nil && item.Entry.Architecture != "" && !repositoryEntryArchitectureMatches(item.Entry, resolved.Manifest.Architecture) {
					downloadErr = apperrors.New("invalid_package", "SPKG architecture does not match the signed channel index")
				}
				if downloadErr != nil {
					// A discarded download (e.g. architecture mismatch)
					// never enters the plan; remove its temp file here.
					removeArtifactRawPath(resolved)
				}
				mu.Lock()
				if downloadErr != nil {
					if firstErr == nil {
						firstErr = downloadErr
						cancel()
					}
				} else {
					plan.Artifacts[k] = resolved
					pkg := installedPackageFromArtifact(resolved)
					plan.Resolved[k] = pkg
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		// Callers abort without committing on download failure, so
		// artifacts downloaded before the failure are cleaned up here.
		cleanupPlanArtifactTemps(plan)
		return firstErr
	}
	plan.PendingDownloads = map[string]pendingPackageDownload{}
	return nil
}

// artifactDir derives the store Dir for an artifact (B7): content-
// addressed by TreeHash when inspect computed one, falling back to the
// legacy source-hash addressing for hand-built artifacts.
func artifactDir(artifact domain.PackageArtifact) string {
	hash := artifact.TreeHash
	if hash == "" {
		hash = artifact.Hash
	}
	return store.PackageDirectory(hash, artifact.Manifest.Name, artifact.Manifest.Version)
}

func installedPackageFromArtifact(artifact domain.PackageArtifact) domain.InstalledPackage {
	return domain.InstalledPackage{
		Name: artifact.Manifest.Name, Version: artifact.Manifest.Version,
		Hash: artifact.Hash, TreeHash: artifact.TreeHash, ManifestHash: artifact.ManifestHash,
		ChecksumsHash: artifact.ChecksumsHash,
		Dir:           artifactDir(artifact),
		Source:        artifact.Source, Dependencies: append([]string{}, artifact.Manifest.Dependencies...),
		Files: append([]string{}, artifact.Files...), Entrypoints: append([]string{}, artifact.Manifest.Entrypoints...),
		MaintainerScripts: append([]string{}, artifact.Manifest.MaintainerScripts...),
		Modes:             cloneFileModes(artifact.Modes),
	}
}

// resolveDependencyGroup resolves one dependency group (alternatives
// "a | b") and returns the normalized key of the package that
// satisfied it ("" on failure), so callers can record the direct
// edge for eviction pruning. requirer is the normalized key of the
// package whose edge this is ("" when unattributed, e.g. seed
// repair) and stamps constraint provenance.
func resolveDependencyGroup(paths platform.AppPaths, settings domain.Settings, db domain.Database, plan *PackagePlan, requirer, dependency, preferredRepo string, allowDowngrade bool) (string, error) {
	alternatives, err := store.ParseDependencyGroup(dependency)
	if err != nil {
		return "", err
	}
	var lastErr error
	for _, alternative := range alternatives {
		name, constraint := alternative[0], alternative[1]
		key := gversion.NormalizePackageName(name)
		// Phase 7: record every constraint edge for this name so
		// later selection intersects all requirers (diamond rule).
		plan.recordConstraint(key, requirer, constraint)
		// Lane F2 (spec 02 §B.1): an explicit command-line pin for this
		// name outranks already-installed and index candidates. A
		// satisfying pin is resolved exactly (never a second version);
		// a violating pin is a dependency_conflict naming the
		// requirement and the pin, and this alternative is not
		// satisfied by silently picking another version. --force does
		// not bypass this guard (see guard table in FLAGS-F2 worklog);
		// --no-deps never reaches here because the closure is skipped.
		if pin, hasPin := plan.ExplicitPins[key]; hasPin {
			if satisfied, checkErr := gversion.Satisfies(pin.Version, constraint); checkErr != nil || !satisfied {
				lastErr = apperrors.New("dependency_conflict", dependency+" conflicts with explicitly requested "+gversion.FormatPackageVersion(pin.Name, pin.Version))
				continue
			}
			if planned, exists := plan.Artifacts[key]; exists && gversion.Equal(planned.Manifest.Version, pin.Version) {
				return key, nil
			}
			if resolved, exists := plan.Resolved[key]; exists && gversion.Equal(resolved.Version, pin.Version) {
				return key, nil
			}
			pinRepo := pin.Repo
			if pinRepo == "" {
				pinRepo = preferredRepo
			}
			plan.undoMark()
			if resolveErr := ResolvePackage(paths, settings, db, plan, pinRepo, pin.Name, pin.Version, allowDowngrade); resolveErr != nil {
				plan.undoRollback()
				lastErr = resolveErr
				continue
			}
			plan.undoSuccess()
			return key, nil
		}
		if planned, exists := plan.Artifacts[key]; exists {
			if satisfied, checkErr := gversion.Satisfies(planned.Manifest.Version, constraint); checkErr == nil && satisfied {
				return key, nil
			}
		} else if resolved, exists := plan.Resolved[key]; exists {
			if satisfied, checkErr := gversion.Satisfies(resolved.Version, constraint); checkErr == nil && satisfied {
				return key, nil
			}
		}
		if installed, exists := db.Packages[key]; exists {
			if satisfied, checkErr := gversion.Satisfies(installed.Version, constraint); checkErr == nil && satisfied && verifyStoredPackageCached(paths, plan, installed) == nil {
				plan.undoMark()
				if closureErr := ensureInstalledDependencies(paths, settings, db, plan, installed, installed.Source, allowDowngrade); closureErr == nil {
					// Keep reused dependencies in the resulting profile closure. Merely
					// checking an installed package here made re-installing an existing
					// root silently drop its transitive dependencies from the closure.
					plan.putResolved(key, installed)
					plan.undoSuccess()
					return key, nil
				} else {
					plan.undoRollback()
					lastErr = closureErr
				}
			}
		}
	}

	for _, alternative := range alternatives {
		name, constraint := alternative[0], alternative[1]
		// A pinned alternative was fully decided in the first loop
		// (resolved exactly, or failed with the recorded conflict /
		// pin error in lastErr); never fall through to picking a
		// different index version for it.
		if _, hasPin := plan.ExplicitPins[gversion.NormalizePackageName(name)]; hasPin {
			continue
		}
		key := gversion.NormalizePackageName(name)
		// Phase 7: intersect ALL constraints recorded for this name
		// (diamond: A→C and B→C select once, satisfying both), not
		// just the edge being resolved right now.
		effective := plan.effectiveConstraint(key, constraint)
		repo, _, resolvedVersion, selectedEntry, selectErr := repositoryLoader.SelectVersionCached(plan.Opts.context(), settings, name, effective, preferredRepo, plan.Opts.cacheOptions(), plan.Indexes)
		if selectErr != nil {
			lastErr = selectErr
			continue
		}
		// resolvedVersion is the provider's real version. When the
		// dependency named a virtual package, ResolvePackage must look
		// up the providing package, not the virtual name. SPKG/2 has
		// no Provides list; entry.Package is the only provider signal
		// and Select's total order makes its choice deterministic.
		resolveName := name
		if selectedEntry.Package != "" && gversion.NormalizePackageName(selectedEntry.Package) != gversion.NormalizePackageName(name) {
			resolveName = selectedEntry.Package
		}
		providerKey := gversion.NormalizePackageName(resolveName)
		plan.undoMark()
		// Late-arriving constraint (diamond visited in the other
		// order): an earlier selection for this provider that the
		// intersected selection supersedes must be evicted before
		// re-resolving, else ResolvePackage's already-planned
		// check reports a spurious conflict. Eviction prunes the
		// provider AND every package reachable only through the
		// evicted version's edges (with their constraint records),
		// else stale transitive entries leak into the closure and
		// make it visit-order dependent (police must-fix). The
		// snapshot restores all of it if this attempt rolls back
		// (deletes are not journaled).
		var snap *evictionSnapshot
		if priorResolved, hadResolved := plan.Resolved[providerKey]; hadResolved && !gversion.Equal(priorResolved.Version, resolvedVersion) {
			snap = plan.pruneEvictedSubtree(providerKey)
		}
		if resolveErr := ResolvePackage(paths, settings, db, plan, repo, resolveName, resolvedVersion, allowDowngrade); resolveErr != nil {
			plan.undoRollback()
			plan.restoreEvictionSnapshot(snap)
			lastErr = resolveErr
			continue
		}
		plan.undoSuccess()
		return providerKey, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", apperrors.New("dependency_not_found", dependency)
}

func ensureInstalledDependencies(paths platform.AppPaths, settings domain.Settings, db domain.Database, plan *PackagePlan, installed domain.InstalledPackage, preferredRepo string, allowDowngrade bool) error {
	key := gversion.NormalizePackageName(installed.Name)
	if plan.Resolving[key] {
		return apperrors.New("dependency_cycle", installed.Name)
	}
	plan.putResolving(key)
	defer func() {
		delete(plan.Resolving, key)
	}()
	for _, dependency := range installed.Dependencies {
		childKey, err := resolveDependencyGroup(paths, settings, db, plan, key, dependency, preferredRepo, allowDowngrade)
		if err != nil {
			return fmt.Errorf("%s requires %s: %w", installed.Name, dependency, err)
		}
		plan.recordEdge(key, childKey)
	}
	return nil
}

// declarationFileContent computes the profile declaration file content
// for this commit under the Phase 2 split: the RAW file entries with
// only (a) in-place legacy name==version canonicalization (the
// pre-existing ingest migration, preserving order and duplicates) and
// (b) plan.DeclarationDeltas applied. NormalizeSettings' sorted /
// deduped / max-picked view (oldSettings/newSettings.Enabled) is NEVER
// persisted: when neither (a) nor (b) changes an entry, changed=false
// and the caller must not touch the file at all (byte-identical, file
// formatting included). A missing file falls back to oldSettings.Enabled
// as the entry list so a named delta can still create it; an empty
// ProfilePath yields changed=false (hand-built Settings in tests).
func declarationFileContent(oldSettings domain.Settings, plan *PackagePlan) ([]byte, bool, error) {
	if oldSettings.ProfilePath == "" {
		return nil, false, nil
	}
	if oldSettings.ProfileDeclarationError != "" && (plan == nil || !plan.HasDeclarationReplacement) {
		return nil, false, nil
	}
	rawEntries, rawErr := readRawProfileEntries(oldSettings)
	hasReplacement := plan != nil && plan.HasDeclarationReplacement
	if rawErr != nil && !hasReplacement {
		return nil, false, rawErr
	}
	source := rawEntries
	if hasReplacement {
		source = plan.DeclarationReplacement
	}
	desired := make([]string, 0, len(source))
	for _, entry := range source {
		canonical, migrated, canonErr := gversion.CanonicalizeStoredSpec(entry)
		if canonErr == nil && migrated {
			desired = append(desired, canonical)
		} else {
			desired = append(desired, entry)
		}
	}
	if plan != nil {
		for _, delta := range plan.DeclarationDeltas {
			desired = applyDeclarationDelta(desired, delta)
		}
	}
	if rawErr != nil {
		// Replacement present but the on-disk declaration could not be
		// parsed (rollback on a broken file): the sealed replacement
		// overwrites it wholesale — that overwrite is the heal, so the
		// file is always rewritten here even if desired is empty.
		return []byte(settingsformat.EncodeProfileTOML(desired)), true, nil
	}
	if store.SameStrings(rawEntries, desired) {
		return nil, false, nil
	}
	return []byte(settingsformat.EncodeProfileTOML(desired)), true, nil
}

func readRawProfileEntries(settings domain.Settings) ([]string, error) {
	rawBytes, err := os.ReadFile(settings.ProfilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return append([]string(nil), settings.Enabled...), nil
		}
		return nil, apperrors.New("io_error", err.Error())
	}
	enabled, err := settingsformat.ParseProfileTOML(string(rawBytes))
	if err != nil {
		return nil, apperrors.New("invalid_config", settings.ProfilePath+": "+err.Error())
	}
	return enabled, nil
}

// applyDeclarationDelta applies one named delta in place: removals drop
// every entry for the (normalized) name; upserts replace the first
// matching entry at its existing position (keeping its name spelling)
// and drop later duplicates of that same name, or append when absent.
func applyDeclarationDelta(entries []string, delta profileDeclarationDelta) []string {
	key := gversion.NormalizePackageName(delta.Name)
	out := entries[:0:0]
	out = append(out, entries...)
	if delta.Remove {
		filtered := out[:0]
		for _, entry := range out {
			if name, ok := declarationEntryName(entry); ok && gversion.NormalizePackageName(name) == key {
				continue
			}
			filtered = append(filtered, entry)
		}
		return filtered
	}
	replaced := false
	result := make([]string, 0, len(out)+1)
	for _, entry := range out {
		name, ok := declarationEntryName(entry)
		if ok && gversion.NormalizePackageName(name) == key {
			if replaced {
				continue
			}
			result = append(result, gversion.FormatStoredSpec(delta.Channel, name, delta.Version))
			replaced = true
			continue
		}
		result = append(result, entry)
	}
	if !replaced {
		result = append(result, gversion.FormatStoredSpec(delta.Channel, delta.Name, delta.Version))
	}
	return result
}

func declarationEntryName(entry string) (string, bool) {
	canonical, _, err := gversion.CanonicalizeStoredSpec(entry)
	if err != nil {
		return "", false
	}
	name, _, err := gversion.ParseStoredPackageVersion(canonical)
	if err != nil {
		return "", false
	}
	return name, true
}

// generationEnabledRoots derives the generation manifest's Enabled
// from the RESOLVED plan: settings.Enabled (internal, normalized)
// entries that resolved at exactly the same concrete version. Manual
// additions not installed by this op and manually-removed retained
// packages therefore never leak into a sealed generation; profiles
// update seeds exactly these resolved roots. With no resolved set
// (artifact-only commits) the internal list is used unchanged as the
// fallback — such commits seal no generation in practice.
func generationEnabledRoots(settings domain.Settings, plan *PackagePlan) []string {
	if plan == nil || plan.Resolved == nil {
		return append([]string(nil), settings.Enabled...)
	}
	roots := make([]string, 0, len(settings.Enabled))
	for _, spec := range settings.Enabled {
		channel, name, version, qualified, err := gversion.ParseStoredSpec(spec)
		if err != nil {
			roots = append(roots, spec)
			continue
		}
		if pkg, ok := plan.Resolved[gversion.NormalizePackageName(name)]; ok && gversion.Equal(pkg.Version, version) {
			// Seal the qualified canonical form from the resolved
			// package's source channel; a synthetic/legacy package
			// with no Source falls back to the entry's channel when
			// qualified, else the legacy grace form.
			sealChannel := pkg.Source
			if sealChannel == "" && qualified {
				sealChannel = channel
			}
			roots = append(roots, gversion.FormatStoredSpec(sealChannel, name, version))
		}
	}
	return roots
}

func commitPackagePlan(paths platform.AppPaths, db domain.Database, plan *PackagePlan, oldSettings, newSettings, oldActive, newActive domain.Settings, switchLoaded bool) error {
	// Plan artifacts own their RawPath temp files. Remove them on every
	// exit: skipped extraction, extraction/validation failures, and
	// success. Artifacts already removed by the extraction closure make
	// this a no-op (os.Remove errors are ignored).
	defer cleanupPlanArtifactTemps(plan)
	if err := plan.Opts.context().Err(); err != nil {
		return err
	}
	if plan.Opts.DryRun {
		// PROFILE-P3: dry-run must report destination collisions too
		// (no writes by construction — validation runs on the
		// prospective closure only).
		return validatePlanLinkCollisions(paths, db, plan, oldSettings, newSettings)
	}
	if err := settingsformat.NormalizeSettings(&newSettings); err != nil {
		return err
	}
	// Internal normalized-Enabled diff: drives generation sealing and
	// the no-op early exit only. It must NEVER be persisted to the
	// profile file (Phase 2): EnabledNeedsNormalization (sort/dedupe/
	// max-pick/legacy at load) no longer triggers a file rewrite.
	profileChanged := settingsformat.EncodeProfileTOML(oldSettings.Enabled) != settingsformat.EncodeProfileTOML(newSettings.Enabled)
	// User-owned declaration file: written only for explicit named
	// deltas (plan.DeclarationDeltas) plus in-place legacy
	// canonicalization — see declarationFileContent.
	declarationContent, declarationChanged, declarationErr := declarationFileContent(oldSettings, plan)
	if declarationErr != nil {
		return declarationErr
	}
	loadedChanged := switchLoaded && oldActive.ProfileName != newActive.ProfileName
	activeChanged := settingsformat.EncodeProfileTOML(oldActive.Enabled) != settingsformat.EncodeProfileTOML(newActive.Enabled) || oldActive.ProfileName != newActive.ProfileName
	closureChanged := db.SchemaVersion < store.SchemaVersion
	metadataChanged := false
	if plan.Resolved != nil {
		for _, pkg := range plan.Resolved {
			old, exists := db.Artifacts[pkg.Dir]
			if !exists || old.Description != pkg.Description || old.Architecture != pkg.Architecture || old.Size != pkg.Size {
				metadataChanged = true
				break
			}
		}
	}
	if plan.Resolved != nil && newSettings.ProfileName != "" {
		oldClosure := db.ProfileClosures[newSettings.ProfileName]
		if len(oldClosure) != len(plan.Resolved) {
			closureChanged = true
		} else {
			for name, pkg := range plan.Resolved {
				if oldClosure[name] != pkg.Dir {
					closureChanged = true
					break
				}
			}
		}
	}
	frozenChanged := false
	if plan.Frozen != nil && newSettings.ProfileName != "" {
		currentFrozen := db.ProfileFrozen[newSettings.ProfileName]
		if len(currentFrozen) != len(plan.Frozen) {
			frozenChanged = true
		} else {
			for name, version := range plan.Frozen {
				if !gversion.Equal(currentFrozen[gversion.NormalizePackageName(name)], version) {
					frozenChanged = true
					break
				}
			}
		}
	}
	if plan.FrozenGlobal != nil {
		if len(db.FrozenPackages) != len(plan.FrozenGlobal) {
			frozenChanged = true
		} else {
			for name, version := range plan.FrozenGlobal {
				if !gversion.Equal(db.FrozenPackages[gversion.NormalizePackageName(name)], version) {
					frozenChanged = true
					break
				}
			}
		}
	}
	for profile, frozen := range plan.FrozenProfiles {
		currentFrozen := db.ProfileFrozen[profile]
		if len(currentFrozen) != len(frozen) {
			frozenChanged = true
			break
		}
		differs := false
		for name, version := range frozen {
			if !gversion.Equal(currentFrozen[gversion.NormalizePackageName(name)], version) {
				differs = true
				break
			}
		}
		if differs {
			frozenChanged = true
			break
		}
	}
	activeGeneration := ""
	if newSettings.ProfileName != "" {
		var generationErr error
		activeGeneration, generationErr = profilefiles.ReadCurrent(paths.Profiles, newSettings.ProfileName)
		if generationErr != nil {
			return generationErr
		}
	}
	if plan.ActivateGeneration != "" && plan.ActivateGeneration != activeGeneration {
		closureChanged = true
	}
	// ENV-ROOTS legacy migration: a profile whose env root has not been
	// materialized yet (links only in the global Bin from before the
	// upgrade) must not take the no-op early exit — the first
	// post-upgrade mutating op syncs its env root from the current
	// generation while the (already correct) farm links stay untouched.
	envStale := false
	if newSettings.ProfileName != "" {
		if stale, staleErr := config.EnvRootStale(paths, db, newSettings); staleErr == nil {
			envStale = stale
		}
	}
	if len(plan.Artifacts) == 0 && !profileChanged && !declarationChanged && !closureChanged && !metadataChanged && !frozenChanged && !loadedChanged && !activeChanged && !envStale {
		return nil
	}
	// PROFILE-P3 Phase A validation: refuse destination collisions in
	// the resulting closure before extraction, journal, or any
	// visible write (repair-progress exception inside). A repair
	// commit whose resulting closure still collides (3-way → 2-way)
	// proceeds with first-claimant launcher/link targets below.
	collisionRepair, err := validatePlanLinkCollisionsMode(paths, db, plan, oldSettings, newSettings)
	if err != nil {
		return err
	}
	if err := platform.EnsureDirectory(paths.Store, 0o755); err != nil {
		return apperrors.New("io_error", err.Error())
	}
	if err := platform.EnsureDirectory(paths.Bin, 0o755); err != nil {
		return apperrors.New("io_error", err.Error())
	}
	if err := platform.EnsureDirectory(paths.Staging, 0o755); err != nil {
		return apperrors.New("io_error", err.Error())
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-")
	if err != nil {
		return apperrors.New("io_error", err.Error())
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageRoot)
		}
	}()
	oldDB := db
	newDB := store.CloneDatabase(db)
	keys := make([]string, 0, len(plan.Artifacts))
	for k := range plan.Artifacts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 0 && plan.Opts.OnInstallStart != nil {
		plan.Opts.OnInstallStart(len(keys))
		plan.Opts.OnInstallProgress(0, len(keys))
	}
	moves := []transaction.Move{}
	for idx, key := range keys {
		a := plan.Artifacts[key]
		dir := artifactDir(a)
		final := filepath.Join(paths.Store, dir)
		needsExtract := plan.Replace[key]
		if _, statErr := os.Lstat(final); statErr == nil {
			checkRecord := domain.InstalledPackage{Name: a.Manifest.Name, Version: a.Manifest.Version, Dir: dir, Files: a.Files, Dependencies: a.Manifest.Dependencies, Entrypoints: a.Manifest.Entrypoints, MaintainerScripts: a.Manifest.MaintainerScripts, Modes: a.Modes}
			if verifyStoredPackageCached(paths, plan, checkRecord) != nil {
				needsExtract = true
			}
		} else if os.IsNotExist(statErr) {
			needsExtract = true
		} else {
			return apperrors.New("io_error", statErr.Error())
		}
		if needsExtract {
			if _, statErr := os.Lstat(final); statErr == nil {
				backup := filepath.Join(stageRoot, "old", dir)
				moves = append(moves, transaction.Move{Kind: "remove", Source: final, Destination: backup})
			}
			stage := filepath.Join(stageRoot, "new", dir)
			extractErr := func() error {
				if a.RawPath != "" {
					// File-backed artifact: stream extraction from disk.
					// Never ReadFile the whole archive into memory here.
					f, openErr := os.Open(a.RawPath)
					if openErr != nil {
						return openErr
					}
					defer f.Close()
					defer os.Remove(a.RawPath)
					info, statErr := f.Stat()
					if statErr != nil {
						return statErr
					}
					if !info.Mode().IsRegular() {
						return fmt.Errorf("file-backed artifact %s is not a regular file", a.Manifest.Name)
					}
					// SEC-10: bind the bytes about to be extracted to the
					// digest captured at inspect time. The path is only
					// resolved by the Open above; verification and
					// extraction both read this one fd (ReaderAt), so a
					// rename-swap of RawPath after inspect — or after this
					// open — cannot change what gets installed.
					if err := verifyArtifactRawFileHash(f, info.Size(), a); err != nil {
						return err
					}
					// INT-01: maintainer scripts are extracted (declared
					// members only, by ExtractPackageArchive*) for
					// transparency but never executed; installs are
					// declarative (unpack + profile switch).
					_, err := store.ExtractPackageArchiveAt(plan.Opts.context(), f, info.Size(), stage, a.Manifest)
					return err
				}
				_, err := store.ExtractPackageArchive(plan.Opts.context(), a.Raw, stage, a.Manifest)
				return err
			}()
			if extractErr != nil {
				// Preserve cancellation (BUG-13): store returns ctx.Err()
				// bare; flattening it via New(code, err.Error()) would
				// drop the errors.Is(context.Canceled) chain reportError
				// relies on for exit 130. Nothing is committed yet, so
				// reporting cancellation here is correct.
				if errors.Is(extractErr, context.Canceled) || errors.Is(extractErr, context.DeadlineExceeded) {
					return extractErr
				}
				return apperrors.New("invalid_package", extractErr.Error())
			}
			moves = append(moves, transaction.Move{Kind: "install", Source: stage, Destination: final})
		}
		pkg := installedPackageFromArtifact(a)
		newDB.Artifacts[dir] = pkg
		if plan.Opts.OnInstallProgress != nil {
			plan.Opts.OnInstallProgress(idx+1, len(keys))
		}
	}
	if plan.Resolved != nil && newSettings.ProfileName != "" {
		store.SetProfileClosure(&newDB, newSettings.ProfileName, plan.Resolved)
		if plan.Frozen != nil {
			newDB.ProfileFrozen[newSettings.ProfileName] = map[string]string{}
			for name, version := range plan.Frozen {
				newDB.ProfileFrozen[newSettings.ProfileName][gversion.NormalizePackageName(name)] = version
			}
		}
	}
	if plan.FrozenGlobal != nil {
		newDB.FrozenPackages = map[string]string{}
		for name, version := range plan.FrozenGlobal {
			newDB.FrozenPackages[gversion.NormalizePackageName(name)] = version
		}
	}
	for profile, frozen := range plan.FrozenProfiles {
		replacement := map[string]string{}
		for name, version := range frozen {
			replacement[gversion.NormalizePackageName(name)] = version
		}
		newDB.ProfileFrozen[profile] = replacement
	}
	removedDirs := make(map[string]domain.InstalledPackage)
	// Build the generation-referenced set at most once, and only if a
	// removal candidate actually passes the closure guard below. This
	// preserves the previous behaviour of never scanning generations
	// (and never surfacing a broken generation) when nothing is removed.
	var generationReferenced map[string]bool
	generationReferencedLoaded := false
	for _, requested := range plan.RemoveArtifacts {
		for dir, artifact := range newDB.Artifacts {
			if dir != requested.Dir || gversion.NormalizePackageName(artifact.Name) != gversion.NormalizePackageName(requested.Name) || store.ArtifactReferencedByClosure(newDB.ProfileClosures, dir) {
				continue
			}
			if !generationReferencedLoaded {
				referenced, historyErr := profilefiles.ReferencedArtifactIDs(paths.Profiles)
				if historyErr != nil {
					return historyErr
				}
				generationReferenced = referenced
				generationReferencedLoaded = true
			}
			if generationReferenced[dir] {
				continue
			}
			if _, err := os.Lstat(filepath.Join(paths.Store, dir)); err == nil {
				removedDirs[dir] = artifact
			} else if !os.IsNotExist(err) {
				return apperrors.Wrap("io_error", "inspect package Store artifact", err)
			}
		}
	}
	for dir := range removedDirs {
		// INT-01: prerm/postrm are not executed (declarative removal).
		delete(newDB.Artifacts, dir)
		for key, pkg := range newDB.Packages {
			if pkg.Dir == dir {
				delete(newDB.Packages, key)
			}
		}
		// LEG-02: no LegacyPackages loop here — legacy records are promoted
		// into Artifacts on load and deleted by the Artifacts loop above.
		moves = append(moves, transaction.Move{Kind: "remove", Source: filepath.Join(paths.Store, dir), Destination: filepath.Join(stageRoot, "old", dir)})
	}
	profileDB := domain.Database{Packages: store.PackagesForProfile(newDB, newSettings.ProfileName)}
	// Lane F2 (M-1): --no-deps tolerates unsatisfied dependencies only
	// for requirers new or changed in this plan (see
	// noDepsForgivenRequirers); validation still runs over the full
	// resulting closure, so breakage of untouched packages — a shared
	// dep replaced under a retained dependent, or a retained orphan
	// requiring a removed target — still aborts the commit. Non-
	// --no-deps plans validate fully. --force does NOT bypass this
	// validation.
	if plan.Opts.NoDeps {
		if err := validateInstalledDependenciesScoped(profileDB, noDepsForgivenRequirers(db, newSettings.ProfileName, plan)); err != nil {
			return err
		}
	} else if err := validateInstalledDependencies(profileDB); err != nil {
		return err
	}
	// PROFILE-P2 two-phase activation. Everything above this point
	// (downloads, extraction to stageRoot, validation, change-set
	// computation) is Phase A: failures return before the journal
	// is prepared, so the selector, links and profile file are
	// untouched. The journal FileChanges below are applied by
	// transaction.Apply in slice order, then Links. Ordering here
	// makes activation single-point: [manifest, launchers...,
	// pointer] — the new manifest and its (per-generation,
	// unlinked) launcher scripts land invisibly first, the
	// .generation pointer switch is the LAST file change, and bin
	// links (which point at the new generation's launchers) apply
	// immediately after. ATOMIC-P4: transaction.Apply applies Files
	// (hence the pointer) and Links BEFORE the profile-declaration
	// singleton, the current-profile singleton, and the derived-cache
	// DB write — the selector is the single activation point and no
	// reader can observe a new declaration/DB against the old
	// generation. The declaration singleton is already journaled with
	// a backup (ProfileChanged/ProfileBackup above), so it rolls back
	// with a failed activation exactly like a Files entry; no journal
	// format change was needed. A failure/crash after the journal is
	// prepared rolls back every element (pointer, profile TOML,
	// DB, links, moves) via journal backups — see
	// transaction.Recover; the reordering bounds the visible
	// window to the journaled apply itself.
	fileChanges := []transaction.FileChange{}
	var manifestChange *transaction.FileChange
	var pointerChange *transaction.FileChange
	if plan.ActivateGeneration != "" {
		newSettings.GenerationID = plan.ActivateGeneration
		if newActive.ProfilePath == newSettings.ProfilePath {
			newActive.GenerationID = plan.ActivateGeneration
		}
		change, changeErr := config.GenerationPointerChange(paths, newSettings.ProfileName, plan.ActivateGeneration)
		if changeErr != nil {
			return changeErr
		}
		pointerChange = &change
	} else if newSettings.ProfileName != "" && (profileChanged || declarationChanged || closureChanged || frozenChanged) {
		// Sealed Enabled = resolved concrete roots (see
		// generationEnabledRoots), never the raw declaration verbatim.
		generation, generationErr := profilefiles.NewGenerationWithSnapshot(generationEnabledRoots(newSettings, plan), newDB.ProfileClosures[newSettings.ProfileName], newDB.ProfileFrozen[newSettings.ProfileName], newSettings.ProfileName, channelSnapshotForPlan(plan, newSettings))
		if generationErr != nil {
			return generationErr
		}
		// DERIVED-DB M-1: seal the post-commit global freeze registry
		// so cache-less derivation regenerates it exactly (global-only
		// pins included; newest snapshot wins on rebuild).
		generation, generationErr = profilefiles.WithFrozenGlobal(generation, newDB.FrozenPackages)
		if generationErr != nil {
			return generationErr
		}
		// B9: Seq is the per-profile ordering identity (IDs repeat for
		// identical content). Assigned under the Bootstrap exclusive
		// lock; excluded from the content digest.
		seq, seqErr := profilefiles.NextSeq(paths.Profiles, newSettings.ProfileName)
		if seqErr != nil {
			return seqErr
		}
		generation.Seq = seq
		newSettings.GenerationID = generation.ID
		if newActive.ProfilePath == newSettings.ProfilePath {
			newActive.GenerationID = generation.ID
		}
		mChange, changeErr := config.GenerationManifestChange(paths, generation)
		if changeErr != nil {
			return changeErr
		}
		manifestChange = &mChange
		pChange, changeErr := config.GenerationPointerChange(paths, newSettings.ProfileName, generation.ID)
		if changeErr != nil {
			return changeErr
		}
		pointerChange = &pChange
	}
	launcherChanges, launcherErr := profileLauncherChangesMode(paths, newDB, newSettings, collisionRepair)
	if launcherErr != nil {
		return launcherErr
	}
	if manifestChange != nil {
		fileChanges = append(fileChanges, *manifestChange)
	}
	fileChanges = append(fileChanges, launcherChanges...)
	if pointerChange != nil {
		fileChanges = append(fileChanges, *pointerChange)
	}
	buildLinks := config.BuildLinkChanges
	if collisionRepair {
		buildLinks = config.BuildLinkChangesRepairTolerant
	}
	// ENV-ROOTS M-1: on an active-profile switch both farm sides are
	// derived from the sealed generations, not the declarations — a
	// legacy destination whose declaration Enabled is empty/skewed
	// would otherwise compute an empty farm/env map and flip `current`
	// to a root that never materializes. (When the destination
	// generation was just sealed by this commit its manifest is not on
	// disk yet and the forced helper falls back to newSettings, which
	// carries the intended enabled set.)
	farmOldActive, farmNewActive := oldActive, newActive
	if oldActive.ProfileName != "" && newActive.ProfileName != "" && oldActive.ProfileName != newActive.ProfileName {
		farmOldActive = generationEffectiveSettingsForced(paths, oldActive)
		farmNewDest := newActive
		if newActive.ProfileName == newSettings.ProfileName {
			farmNewDest = newSettings
		}
		farmNewActive = generationEffectiveSettingsForced(paths, farmNewDest)
	}
	links, err := buildLinks(paths, oldDB, newDB, farmOldActive, farmNewActive)
	if err != nil {
		return err
	}
	// ENV-ROOTS: the target profile's env-root links ride the same
	// journal (Dir-scoped links). The farm links above are computed
	// from oldActive->newActive only, so a commit for a non-active
	// profile leaves the global farm untouched; a commit that switches
	// the active profile re-syncs the farm to the new active map.
	buildEnvLinks := config.BuildEnvLinkChanges
	if collisionRepair {
		buildEnvLinks = config.BuildEnvLinkChangesRepairTolerant
	}
	envLinks, err := buildEnvLinks(paths, oldDB, newDB, oldSettings, newSettings)
	if err != nil {
		return err
	}
	// ENV-ROOTS M-1: on an active-profile switch the farm flip makes
	// the DESTINATION profile's env root live, so that root must be
	// materialized from the destination's sealed generation in this
	// same journal — BuildEnvLinkChanges above returns nil on switch
	// (target old/new are the destination itself, or an unrelated
	// target), leaving a legacy destination (no env root yet, or a
	// stale one) dangling behind the flipped `current`. When the
	// destination is the commit target, materialization (desired vs
	// on-disk) replaces the target diff (it also covers a missing
	// root and on-disk state skewed from oldSettings); otherwise it
	// is appended. Destination settings are generation-effective:
	// the sealed generation manifest is the source of truth, except
	// when the destination generation was just sealed by this commit
	// (manifest not on disk yet), where newSettings carries the
	// intended enabled set.
	if oldActive.ProfileName != "" && newActive.ProfileName != "" && oldActive.ProfileName != newActive.ProfileName {
		destBase := newActive
		if newActive.ProfileName == newSettings.ProfileName {
			destBase = newSettings
		}
		dest := generationEffectiveSettingsForced(paths, destBase)
		buildMat := config.BuildEnvMaterializeChanges
		if collisionRepair {
			buildMat = config.BuildEnvMaterializeChangesRepairTolerant
		}
		matLinks, matErr := buildMat(paths, newDB, dest)
		if matErr != nil {
			return matErr
		}
		if dest.ProfileName == newSettings.ProfileName {
			envLinks = matLinks
		} else {
			envLinks = append(envLinks, matLinks...)
		}
	}
	// Env-root links apply BEFORE the farm links (additions, flip,
	// removals): on a switch the destination env root is fully
	// populated before `current` flips to it.
	links = append(envLinks, links...)
	exists, backup, err := transaction.DatabaseBackup(paths.Database)
	if err != nil {
		return apperrors.New("io_error", err.Error())
	}
	journal := transaction.Journal{StageRoot: stageRoot, DatabaseExisted: exists, DatabaseBackup: backup, Moves: moves, Links: links, Files: fileChanges}
	if declarationChanged {
		profileExisted, profileBackup, profileErr := transaction.DatabaseBackup(newSettings.ProfilePath)
		if profileErr != nil {
			return apperrors.New("io_error", profileErr.Error())
		}
		journal.ProfileChanged = true
		journal.ProfileName = newSettings.ProfileName
		journal.ProfileExisted = profileExisted
		journal.ProfileBackup = profileBackup
		journal.ProfileContent = declarationContent
	}
	if loadedChanged {
		currentExisted, currentBackup, currentErr := transaction.DatabaseBackup(paths.CurrentProfile)
		if currentErr != nil {
			return apperrors.New("io_error", currentErr.Error())
		}
		journal.CurrentProfileChanged = true
		journal.CurrentProfileExisted = currentExisted
		journal.CurrentProfileBackup = currentBackup
		journal.CurrentProfileContent = []byte(newActive.ProfileName + "\n")
	}
	// Last pre-commit poll (BUG-13): cancellation here is still a
	// correct failure — nothing has been committed and the deferred
	// stage cleanup discards the staged extraction.
	if err := plan.Opts.context().Err(); err != nil {
		return err
	}
	cleanupStage = false
	if err := transaction.ApplyContext(plan.Opts.context(), paths, journal, newDB, config.JournalHooks()); err != nil {
		// Preserve cancellation chain (see extraction wrap above);
		// ApplyContext only returns it before its committed-journal
		// point of no return, after which it returns nil.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return apperrors.New("transaction_failed", err.Error())
	}
	// Deliberately no ctx.Err() check after Apply succeeds (BUG-13
	// sub-claim C): the transaction is committed, so a cancellation
	// arriving now must not turn the completed install into a reported
	// failure. (RunCLI's blanket post-run ctx override in cli.go is
	// outside this change's allowed files; see report.)
	return nil
}

func validateInstalledDependencies(db domain.Database) error {
	return validateInstalledDependenciesScoped(db, nil)
}

// validateInstalledDependenciesScoped is validateInstalledDependencies
// with a per-requirer forgiveness set (normalized names): an
// unsatisfied dependency is tolerated only when its REQUIRING package
// is in forgiven. Lane F2 M-1: --no-deps forgives only requirers that
// are new or changed in this plan; untouched packages (including
// retained orphans on env remove --no-deps) still fail validation.
func validateInstalledDependenciesScoped(db domain.Database, forgiven map[string]bool) error {
	for key, pkg := range db.Packages {
		for _, dep := range pkg.Dependencies {
			alternatives, err := store.ParseDependencyGroup(dep)
			if err != nil {
				return err
			}
			if !DependencyGroupSatisfiedInDatabase(db, alternatives) {
				if forgiven[gversion.NormalizePackageName(key)] {
					continue
				}
				return apperrors.New("dependency_conflict", pkg.Name+" requires "+dep)
			}
		}
	}
	return nil
}

// noDepsForgivenRequirers computes the M-1 forgiveness set for a
// --no-deps plan: requirers in plan.Resolved that are new, or whose
// version/artifact Dir changed, versus the pre-plan profile closure
// (db is the pre-plan snapshot passed to commitPackagePlan), plus any
// requirer this plan explicitly replaces (plan.Replace — a
// same-version --reinstall refreshes the artifact, so its recorded
// dependencies are this plan's responsibility). Reinstall at the same
// version with the same Dir and no Replace entry would be "untouched";
// its dependencies are byte-identical to the prior state either way.
func noDepsForgivenRequirers(db domain.Database, profileName string, plan *PackagePlan) map[string]bool {
	prior := store.PackagesForProfile(db, profileName)
	forgiven := map[string]bool{}
	for key, pkg := range plan.Resolved {
		priorPkg, existed := prior[key]
		if !existed || !gversion.Equal(priorPkg.Version, pkg.Version) || priorPkg.Dir != pkg.Dir || plan.Replace[key] {
			forgiven[key] = true
		}
	}
	return forgiven
}

func DependencyGroupSatisfiedInDatabase(db domain.Database, alternatives [][2]string) bool {
	for _, alternative := range alternatives {
		name, constraint := alternative[0], alternative[1]
		if installed, ok := db.Packages[gversion.NormalizePackageName(name)]; ok {
			if satisfies, err := gversion.Satisfies(installed.Version, constraint); err == nil && satisfies {
				return true
			}
		}
	}
	return false
}

// verifyArtifactRawFileHash streams sha256 over the opened artifact file
// and compares it to the digest captured at inspect time (SEC-10). It
// fails closed when RawFileHash is missing: a RawPath artifact without a
// binding digest cannot prove the extracted bytes are the inspected bytes.
func verifyArtifactRawFileHash(f *os.File, size int64, artifact domain.PackageArtifact) error {
	expected := strings.ToLower(strings.TrimSpace(artifact.RawFileHash))
	if expected == "" {
		return fmt.Errorf("file-backed artifact %s: missing raw file digest", artifact.Manifest.Name)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, io.NewSectionReader(f, 0, size)); err != nil {
		return err
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != expected {
		return fmt.Errorf("file-backed artifact %s: raw file digest mismatch (temp file changed after inspection)", artifact.Manifest.Name)
	}
	return nil
}

// removeArtifactRawPath deletes a file-backed artifact's temp file, if any.
func removeArtifactRawPath(artifact domain.PackageArtifact) {
	if artifact.RawPath != "" {
		_ = os.Remove(artifact.RawPath)
	}
}

// cleanupPlanArtifactTemps removes the RawPath temp file of every artifact
// in the plan. It is idempotent: artifacts already removed during
// extraction make the second remove a no-op.
func cleanupPlanArtifactTemps(plan *PackagePlan) {
	if plan == nil {
		return
	}
	for _, artifact := range plan.Artifacts {
		removeArtifactRawPath(artifact)
	}
}

func artifactTotalSize(artifact domain.PackageArtifact) int64 {
	if artifact.Raw != nil {
		return int64(len(artifact.Raw))
	}
	if artifact.RawPath != "" {
		if info, err := os.Stat(artifact.RawPath); err == nil {
			return info.Size()
		}
	}
	return 0
}
