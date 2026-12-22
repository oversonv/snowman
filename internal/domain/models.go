package domain

import "time"

// Channel describes a configured package repository channel.
type Channel struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	Distribution string `json:"distribution,omitempty"`
	Component    string `json:"component,omitempty"`
	Architecture string `json:"architecture,omitempty"`
	Keyring      string `json:"keyring,omitempty"`
	// Format is "" (apt, default) or "spkg" (snowpkg JSON index).
	Format string `json:"format,omitempty"`
}

// Settings holds the active channels and loaded profile target state.
type Settings struct {
	Channels                  []Channel `json:"channels"`
	Enabled                   []string  `json:"enabled"`
	ProfileName               string    `json:"-"`
	ProfilePath               string    `json:"-"`
	GenerationID              string    `json:"-"`
	EnabledNeedsNormalization bool      `json:"-"`
	ProfileDeclarationError   string    `json:"-"`
	ProfileMissing            bool      `json:"-"`
}

// PackageManifest represents parsed package.toml metadata inside a Store package.
type PackageManifest struct {
	Name              string
	Version           string
	Platform          string
	Architecture      string
	Dependencies      []string
	Entrypoints       []string
	MaintainerScripts []string
	License           string
}

// PackageArtifact represents a verified, ready-to-extract package archive.
type PackageArtifact struct {
	Manifest PackageManifest
	Raw      []byte
	RawPath  string
	// RawFileHash is the sha256 of the exact bytes at RawPath captured at
	// inspect time (SEC-10). Unlike Hash — which for deb-converted
	// artifacts is the digest of the downloaded .deb — it always binds the
	// file-backed zip that extraction will read, so a swap of the temp
	// file between inspect and extract is detected. Empty for in-memory
	// (Raw) artifacts; file-backed artifacts must set it (extraction
	// fails closed when it is missing).
	RawFileHash string
	Hash        string
	// TreeHash is the content hash of the payload+maintainer trees
	// (B7, store/treehash.go), computed at inspect time. It addresses
	// the store Dir; empty on hand-built artifacts (Dir then falls
	// back to Hash, the legacy addressing).
	TreeHash      string
	ManifestHash  string
	ChecksumsHash string
	Files         []string
	Modes         map[string]uint32
	Source        string
	InstalledSize int64
}

// InstalledPackage describes a package artifact or profile closure entry in store.json.
type InstalledPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Hash    string `json:"hash"`
	// TreeHash is the payload+maintainer content hash addressing Dir
	// for content-addressed records (B7). Empty on legacy records,
	// whose Dir derives from Hash. Hash remains source provenance.
	TreeHash          string            `json:"tree_hash,omitempty"`
	ManifestHash      string            `json:"manifest_hash"`
	ChecksumsHash     string            `json:"checksums_hash"`
	Dir               string            `json:"dir"`
	Source            string            `json:"source"`
	Description       string            `json:"description,omitempty"`
	Architecture      string            `json:"architecture,omitempty"`
	Size              int64             `json:"size,omitempty"`
	Provides          string            `json:"provides,omitempty"`
	Dependencies      []string          `json:"dependencies"`
	Files             []string          `json:"files"`
	Entrypoints       []string          `json:"entrypoints"`
	MaintainerScripts []string          `json:"maintainer_scripts,omitempty"`
	Modes             map[string]uint32 `json:"modes,omitempty"`
}

// Database represents the persisted store.json state.
type Database struct {
	SchemaVersion int                         `json:"schema_version"`
	Packages      map[string]InstalledPackage `json:"packages"`
	// LegacyPackages is a decode tombstone (LEG-02): the field stays so
	// strict decoding still accepts existing store.json files containing
	// "legacy_packages", but records are promoted into Artifacts and the
	// map cleared on load/save, so it is never persisted populated again.
	// See store.promoteLegacyPackages.
	LegacyPackages  map[string]InstalledPackage  `json:"legacy_packages,omitempty"`
	Artifacts       map[string]InstalledPackage  `json:"artifacts,omitempty"`
	ProfileClosures map[string]map[string]string `json:"profile_closures,omitempty"`
	ProfileFrozen   map[string]map[string]string `json:"profile_frozen,omitempty"`
	// FrozenPackages is the global (store-wide) freeze registry:
	// normalized package name -> pinned version. Per-profile
	// ProfileFrozen pins remain effective forever (union semantics);
	// new freezes write both. Old store.json files without this field
	// decode with a nil map, normalized on load/save.
	FrozenPackages map[string]string `json:"frozen_packages,omitempty"`
}

// ProfileGeneration is an immutable profile snapshot for offline rollback.
type ProfileGeneration struct {
	SchemaVersion int               `json:"schema_version"`
	ID            string            `json:"id"`
	Profile       string            `json:"profile"`
	CreatedAt     time.Time         `json:"created_at"`
	Enabled       []string          `json:"enabled"`
	Closure       map[string]string `json:"closure"`
	Frozen        map[string]string `json:"frozen"`
	// FrozenGlobal is the store-wide freeze registry snapshot as of
	// this generation's seal (DERIVED-DB M-1): normalized name ->
	// pinned version, including pins for packages absent from this
	// profile. A pointer distinguishes "sealed snapshot" (non-nil,
	// possibly empty after a total unfreeze) from pre-change
	// manifests (nil, field absent). omitempty+nil keeps old
	// manifests byte-identical under the digest; derivation takes
	// the newest current generation's snapshot when any sealed
	// snapshot exists, else falls back to the union of per-profile
	// Frozen pins (legacy cohort only).
	FrozenGlobal *map[string]string `json:"frozen_global,omitempty"`
	// Channels is the lock snapshot (PROFILE-P2): per-channel
	// identity of the indexes consulted during THIS resolution.
	// omitempty keeps pre-P2 manifests byte-identical under the
	// digest (Generation.Digest marshals with this field absent),
	// so old generations remain readable and rollback-able.
	Channels []ChannelSnapshot `json:"channels,omitempty"`
	// Seq is the per-profile monotonic seal sequence (B9): the
	// ordering/rollback identity. IDs are content digests and repeat
	// for A→B→A chains; Seq never repeats. omitempty keeps legacy
	// manifests (no seq) byte-identical; listings derive virtual seqs
	// for them in memory. Seq is excluded from the content digest.
	Seq    int64  `json:"seq,omitempty"`
	Digest string `json:"digest"`
}

// ChannelSnapshot records one channel's index identity as used
// during the resolution that sealed a ProfileGeneration.
type ChannelSnapshot struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	Format        string `json:"format"`
	IndexIdentity string `json:"index_identity"`
}

// RepositoryVersion describes a single package version entry in a repository index.
type RepositoryVersion struct {
	URL          string `json:"url"`
	File         string `json:"file"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size,omitempty"`
	Package      string `json:"package,omitempty"`
	Version      string `json:"version,omitempty"`
	Architecture string `json:"architecture,omitempty"`
	// Platform is the GOOS ("android"/"linux") for spkg entries that
	// carry one; empty for APT entries and legacy spkg index entries
	// without a platform field.
	Platform     string `json:"platform,omitempty"`
	Dependencies string `json:"dependencies,omitempty"`
	Conflicts    string `json:"conflicts,omitempty"`
	Description  string `json:"description,omitempty"`
	Provides     string `json:"provides,omitempty"`
	Debian       bool   `json:"debian,omitempty"`
	// Format is "apt"/"spkg" (cache-only; not part of the store schema).
	Format string `json:"format,omitempty"`
}

// ProvidedPackage records one provider of a virtual package name.
// Version is the version declared in a versioned Provides entry
// (e.g. "foo (= 1.0)"); it is empty for an unversioned Provides entry,
// which per Debian policy cannot satisfy a versioned constraint.
type ProvidedPackage struct {
	Package string `json:"package"`
	Version string `json:"version,omitempty"`
}

// RepositoryIndex holds parsed package and virtual-provide mappings for a channel.
type RepositoryIndex struct {
	Packages map[string]map[string]RepositoryVersion `json:"-"`
	Provides map[string][]string                     `json:"-"`
	// ProvidesVersions retains the provided version per virtual name,
	// keyed alongside Provides (which stays name-only for existing
	// callers). The authoritative per-package-version value is parsed
	// from each RepositoryVersion.Provides string at selection time.
	ProvidesVersions map[string][]ProvidedPackage `json:"-"`
	Debian           bool                         `json:"-"`
	// IndexIdentity is the loader-computed identity of the index
	// bytes this index was parsed from (apt: SHA-256 over each
	// architecture's decompressed Packages bytes in load order;
	// spkg: SHA-256 of the raw index.json bytes). Empty for
	// synthetic/legacy in-memory indexes. Recorded into the
	// generation lock snapshot at commit (PROFILE-P2).
	IndexIdentity string `json:"-"`
}

// ChannelStatus describes the result of probing a channel repository.
type ChannelStatus struct {
	Status       int
	Reason       string
	FinalURL     string
	ContentType  string
	PackageCount int
	ElapsedMS    int64
}

// SearchResult is a single package hit from repository/installed search.
type SearchResult struct {
	Channel     string `json:"channel"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Installed   bool   `json:"installed"`
}

// PackageInfo is the detailed inspection record for a package.
type PackageInfo struct {
	Channel           string   `json:"channel"`
	Name              string   `json:"name"`
	Version           string   `json:"version"`
	Architecture      string   `json:"architecture"`
	Size              int64    `json:"size"`
	Dependencies      string   `json:"dependencies,omitempty"`
	HostDependencies  []string `json:"host_dependencies,omitempty"`
	Provides          string   `json:"provides,omitempty"`
	Description       string   `json:"description,omitempty"`
	InstalledVersion  string   `json:"installed_version,omitempty"`
	AvailableVersions []string `json:"available_versions,omitempty"`
}

// PackageFilesReport lists store files and entrypoints for an installed package.
type PackageFilesReport struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	StoreDir    string   `json:"store_dir"`
	Entrypoints []string `json:"entrypoints"`
	Files       []string `json:"files"`
}

// PackageOwnerMatch describes which installed package owns a command or file path.
type PackageOwnerMatch struct {
	Query           string `json:"query"`
	Package         string `json:"package"`
	Version         string `json:"version"`
	Entrypoint      string `json:"entrypoint,omitempty"`
	MatchedFile     string `json:"matched_file"`
	Launcher        string `json:"launcher,omitempty"`
	ProfileLauncher string `json:"profile_launcher,omitempty"`
	Profile         string `json:"profile"`
}

// PackageWhyReport explains why a package is present in the active profile.
type PackageWhyReport struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Explicit    bool     `json:"explicit"`
	DeclaredBy  []string `json:"declared_by"`
	DependsOn   []string `json:"depends_on"`
	ProfileName string   `json:"profile"`
}

// PackageTransactionItem describes a single package change in a planned transaction.
type PackageTransactionItem struct {
	Package       InstalledPackage
	DownloadSize  int64
	InstalledSize int64
	Action        string
}
