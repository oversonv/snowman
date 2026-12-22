package spkg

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

type indexSnapshot struct {
	Format   string `json:"format"`
	Identity string `json:"identity"`
	Raw      []byte `json:"raw,omitempty"`
}

func IndexSnapshotDir(cacheDir string) string { return filepath.Join(cacheDir, "index-snapshots") }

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

func IndexSnapshotExists(cacheDir, identity string) bool {
	if cacheDir == "" || !validIndexIdentity(identity) {
		return false
	}
	info, err := os.Lstat(indexSnapshotPath(cacheDir, identity))
	return err == nil && info.Mode().IsRegular()
}

func persistIndexSnapshot(cacheDir string, snap indexSnapshot) error {
	if cacheDir == "" || !validIndexIdentity(snap.Identity) || len(snap.Raw) == 0 {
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

func persistSpkgIndexSnapshot(cacheDir string, index domain.RepositoryIndex, raw []byte) error {
	if index.IndexIdentity == "" || len(raw) == 0 {
		return nil
	}
	return persistIndexSnapshot(cacheDir, indexSnapshot{Format: "spkg", Identity: index.IndexIdentity, Raw: append([]byte(nil), raw...)})
}

func LoadIndexSnapshot(cacheDir string, channel domain.Channel, identity string) (domain.RepositoryIndex, bool, error) {
	if cacheDir == "" || !validIndexIdentity(identity) {
		return domain.RepositoryIndex{}, false, nil
	}
	identity = strings.ToLower(identity)
	path := indexSnapshotPath(cacheDir, identity)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return domain.RepositoryIndex{}, false, nil
	}
	payload, err := readCappedCacheFile(path, maxSnapshotFileBytes)
	if err != nil {
		return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository", fmt.Sprintf("lock snapshot for channel %s (identity %s) is unreadable: %v", channel.Name, shortIdentity(identity), err))
	}
	var snap indexSnapshot
	if err := json.Unmarshal(payload, &snap); err != nil {
		return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository", fmt.Sprintf("lock snapshot for channel %s (identity %s) is corrupt: %v", channel.Name, shortIdentity(identity), err))
	}
	if snap.Format != "spkg" {
		return domain.RepositoryIndex{}, false, apperrors.New("invalid_repository", "legacy non-SPKG index snapshots are no longer supported; refresh the channel")
	}
	if !validIndexIdentity(snap.Identity) || !strings.EqualFold(snap.Identity, identity) {
		return domain.RepositoryIndex{}, false, identityMismatchError(channel, identity, snap.Identity)
	}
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

func shortIdentity(identity string) string {
	if len(identity) > 12 {
		return identity[:12]
	}
	return identity
}

func identityMismatchError(channel domain.Channel, expected, got string) error {
	return apperrors.New("invalid_repository", fmt.Sprintf("lock snapshot identity mismatch for channel %s: expected %s, got %s; refusing to resolve against mismatched index bytes", channel.Name, shortIdentity(expected), shortIdentity(got)))
}

var maxSnapshotFileBytes = repositoryCacheBase64Len(maxSnowpkgIndexBytes) + (1 << 20)
