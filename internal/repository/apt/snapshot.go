package apt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// LOCK-P1 index snapshot store: content-addressed copies of repository
// indexes, keyed by IndexIdentity, under <CacheDir>/index-snapshots/.
// A generation manifest's Channels lock (PROFILE-P2) records the
// identity; this store keeps the bytes that identity was computed from
// so locked resolution (profiles update default) can reconstruct the
// exact RepositoryIndex offline. Snapshots are a cache: pruning them
// degrades to live resolution with a warning at the app layer, never
// to silent wrong data — a present-but-corrupt snapshot is a hard
// error (identity recompute mismatch), checked on every locked load.

// snapshotArchFile is one architecture's decompressed Packages bytes.
type snapshotArchFile struct {
	Arch string `json:"arch"`
	Data []byte `json:"data"`
}

// indexSnapshot is the on-disk snapshot form. Apt snapshots store the
// per-arch decompressed Packages in identity-feed order; spkg
// snapshots store the raw signed index.json bytes whose SHA-256 is
// the identity.
type indexSnapshot struct {
	Format   string             `json:"format"`
	Identity string             `json:"identity"`
	Arches   []snapshotArchFile `json:"arches,omitempty"`
	Raw      []byte             `json:"raw,omitempty"`
}

// IndexSnapshotDir returns the snapshot store directory for cacheDir.
func IndexSnapshotDir(cacheDir string) string {
	return filepath.Join(cacheDir, "index-snapshots")
}

func validIndexIdentity(identity string) bool {
	if len(identity) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(identity)
	return err == nil && hex.EncodeToString(decoded) == strings.ToLower(identity)
}

func indexSnapshotPath(cacheDir, identity string) string {
	return filepath.Join(IndexSnapshotDir(cacheDir), strings.ToLower(identity)+".json")
}

// IndexSnapshotExists reports whether a snapshot file for identity is
// present in the store (regular file). Invalid identities (path
// traversal shapes from a hand-edited manifest) report false.
func IndexSnapshotExists(cacheDir, identity string) bool {
	if cacheDir == "" || !validIndexIdentity(identity) {
		return false
	}
	info, err := os.Lstat(indexSnapshotPath(cacheDir, identity))
	return err == nil && info.Mode().IsRegular()
}

func shortIdentity(identity string) string {
	if len(identity) > 12 {
		return identity[:12]
	}
	return identity
}

// persistIndexSnapshot writes snap to the store idempotently: the
// store is content-addressed, so an existing file for this identity
// is left untouched.
func persistIndexSnapshot(cacheDir string, snap indexSnapshot) error {
	if cacheDir == "" || !validIndexIdentity(snap.Identity) {
		return nil
	}
	if IndexSnapshotExists(cacheDir, snap.Identity) {
		return nil
	}
	dir := IndexSnapshotDir(cacheDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(indexSnapshotPath(cacheDir, snap.Identity), payload, 0o600)
}

// persistAPTIndexSnapshot stores the decompressed per-arch Packages
// for a freshly loaded (or cache-verified) apt index.
func persistAPTIndexSnapshot(cacheDir string, index domain.RepositoryIndex, arches []snapshotArchFile) error {
	if index.IndexIdentity == "" || len(arches) == 0 {
		return nil
	}
	// Defensive copy slice header only; marshaling copies the bytes.
	return persistIndexSnapshot(cacheDir, indexSnapshot{
		Format:   "apt",
		Identity: index.IndexIdentity,
		Arches:   append([]snapshotArchFile(nil), arches...),
	})
}

// persistSpkgIndexSnapshot stores raw spkg index bytes (identity is
// their SHA-256, set by parseSnowpkgIndex).
func persistSpkgIndexSnapshot(cacheDir string, index domain.RepositoryIndex, raw []byte) error {
	if index.IndexIdentity == "" || len(raw) == 0 {
		return nil
	}
	return persistIndexSnapshot(cacheDir, indexSnapshot{
		Format:   "spkg",
		Identity: index.IndexIdentity,
		Raw:      append([]byte(nil), raw...),
	})
}

// LoadIndexSnapshot loads the snapshot for identity from the store
// and reconstructs the RepositoryIndex for channel, verifying the
// recomputed identity equals the locked identity. Returns
// found=false (no error) when no snapshot file exists — callers fall
// back to the live index with a warning. A present-but-corrupt or
// identity-mismatching snapshot is a hard invalid_repository error
// naming the channel and both identities (short forms).
func LoadIndexSnapshot(cacheDir string, channel domain.Channel, identity string) (domain.RepositoryIndex, bool, error) {
	channel = domain.DefaultChannel(channel)
	if cacheDir == "" || !validIndexIdentity(identity) {
		return domain.RepositoryIndex{}, false, nil
	}
	identity = strings.ToLower(identity)
	if _, err := os.Lstat(indexSnapshotPath(cacheDir, identity)); os.IsNotExist(err) {
		return domain.RepositoryIndex{}, false, nil
	}
	payload, err := readCappedCacheFile(indexSnapshotPath(cacheDir, identity), maxSnapshotFileBytes)
	if err != nil {
		return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository",
			fmt.Sprintf("lock snapshot for channel %s (identity %s) is unreadable: %v", channel.Name, shortIdentity(identity), err))
	}
	var snap indexSnapshot
	if err := json.Unmarshal(payload, &snap); err != nil {
		return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository",
			fmt.Sprintf("lock snapshot for channel %s (identity %s) is corrupt: %v", channel.Name, shortIdentity(identity), err))
	}
	if !validIndexIdentity(snap.Identity) || !strings.EqualFold(snap.Identity, identity) {
		return domain.RepositoryIndex{}, false, identityMismatchError(channel, identity, snap.Identity)
	}
	if snap.Format == "spkg" || IsSnowpkgChannel(channel) {
		sum := sha256.Sum256(snap.Raw)
		got := hex.EncodeToString(sum[:])
		if got != identity {
			return domain.RepositoryIndex{}, false, identityMismatchError(channel, identity, got)
		}
		index, parseErr := parseSnowpkgIndex(snap.Raw)
		if parseErr != nil {
			return domain.RepositoryIndex{}, false, parseErr
		}
		return index, true, nil
	}
	// Apt: recompute the identity over the stored (arch, decompressed)
	// pairs in stored order — the identical feed the loaders hashed.
	hash := indexIdentityHasher()
	for _, archFile := range snap.Arches {
		if !domain.ValidDebianArchitecture(archFile.Arch) {
			return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository",
				fmt.Sprintf("lock snapshot for channel %s (identity %s) has an invalid architecture %q", channel.Name, shortIdentity(identity), archFile.Arch))
		}
		indexIdentityAdd(hash, archFile.Arch, archFile.Data)
	}
	if got := indexIdentitySum(hash); got != identity {
		return domain.RepositoryIndex{}, false, identityMismatchError(channel, identity, got)
	}
	result := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{}, Debian: true}
	loadedNative := false
	seenArch := map[string]bool{}
	for _, archFile := range snap.Arches {
		if seenArch[archFile.Arch] {
			return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository",
				fmt.Sprintf("lock snapshot for channel %s (identity %s) repeats architecture %s", channel.Name, shortIdentity(identity), archFile.Arch))
		}
		seenArch[archFile.Arch] = true
		entries, err := ParseAPTPackages(archFile.Data)
		if err != nil {
			return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository",
				fmt.Sprintf("lock snapshot for channel %s (identity %s) does not parse: %v", channel.Name, shortIdentity(identity), err))
		}
		if err := mergeAPTEntries(&result, entries, channel.Architecture); err != nil {
			return domain.RepositoryIndex{}, false, err
		}
		if archFile.Arch == channel.Architecture {
			loadedNative = true
		}
	}
	if !loadedNative {
		return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository",
			fmt.Sprintf("lock snapshot for channel %s (identity %s) has no %s Packages index", channel.Name, shortIdentity(identity), channel.Architecture))
	}
	result.IndexIdentity = identity
	BuildProvidesIndex(&result)
	return result, true, nil
}

func identityMismatchError(channel domain.Channel, expected, got string) error {
	return apperrors.New("invalid_repository",
		fmt.Sprintf("lock snapshot identity mismatch for channel %s: expected %s, got %s; refusing to resolve against mismatched index bytes", channel.Name, shortIdentity(expected), shortIdentity(got)))
}

// maxSnapshotFileBytes bounds a snapshot read: apt snapshots hold at
// most 2 architectures × maxAPTIndexDecompressed, base64-inflated;
// spkg snapshots hold the 32 MiB index cap. Slack for JSON keys.
var maxSnapshotFileBytes = 2*repositoryCacheBase64Len(maxAPTIndexDecompressed) +
	repositoryCacheBase64Len(maxSnowpkgIndexBytes) + (1 << 20)
