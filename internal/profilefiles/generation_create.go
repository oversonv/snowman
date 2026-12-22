package profilefiles

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// NewGenerationWithSnapshot is NewGeneration plus the PROFILE-P2
// channel lock snapshot (per-channel index identity used during
// this resolution). A nil/empty snapshot keeps the pre-P2 shape.
func NewGenerationWithSnapshot(enabled []string, closure, frozen map[string]string, profile string, channels []domain.ChannelSnapshot) (domain.ProfileGeneration, error) {
	generation, err := NewGeneration(enabled, closure, frozen, profile)
	if err != nil {
		return generation, err
	}
	if len(channels) > 0 {
		generation.Channels = append([]domain.ChannelSnapshot(nil), channels...)
		generation, err = resealContentDigest(generation)
		if err != nil {
			return domain.ProfileGeneration{}, err
		}
	}
	return generation, nil
}

// WithFrozenGlobal seals the store-wide freeze registry snapshot
// into generation (DERIVED-DB M-1) and re-digests. The registry is
// copied; a nil registry seals an explicitly empty snapshot (total
// unfreeze), which derivation must distinguish from legacy manifests
// that carry no snapshot at all.
func WithFrozenGlobal(generation domain.ProfileGeneration, frozenGlobal map[string]string) (domain.ProfileGeneration, error) {
	snapshot := map[string]string{}
	for name, version := range frozenGlobal {
		snapshot[name] = version
	}
	generation.FrozenGlobal = &snapshot
	return resealContentDigest(generation)
}

// resealContentDigest recomputes the content digest (B9) and stamps it
// as both ID and Digest: generation identity is content-derived, so
// identical contents reseal to the identical ID (A→B→A chains repeat
// IDs; Seq, assigned separately at seal time, carries ordering).
func resealContentDigest(generation domain.ProfileGeneration) (domain.ProfileGeneration, error) {
	digest, err := ContentDigest(generation)
	if err != nil {
		return domain.ProfileGeneration{}, err
	}
	generation.ID = digest
	generation.Digest = digest
	return generation, nil
}

// NewGeneration builds a frozen profile generation snapshot for profile
// (a profile filename such as "default.toml"), copying enabled, closure
// and frozen.
func NewGeneration(enabled []string, closure, frozen map[string]string, profile string) (domain.ProfileGeneration, error) {
	name := strings.TrimSuffix(profile, ".toml")
	filename, err := Filename(name)
	if err != nil {
		return domain.ProfileGeneration{}, err
	}
	if filename != profile {
		return domain.ProfileGeneration{}, apperrors.New("invalid_config", "profile generation owner does not match its settings")
	}
	now := time.Now().UTC()
	closureCopy := map[string]string{}
	for name, artifactID := range closure {
		closureCopy[name] = artifactID
	}
	frozenCopy := map[string]string{}
	for name, version := range frozen {
		frozenCopy[name] = version
	}
	generation := domain.ProfileGeneration{
		SchemaVersion: SchemaVersion,
		Profile:       profile,
		CreatedAt:     now,
		Enabled:       append([]string{}, enabled...),
		Closure:       closureCopy,
		Frozen:        frozenCopy,
	}
	return resealContentDigest(generation)
}

// LauncherPath returns the path of a profile launcher script inside
// profilesDir for profile (a profile filename), generation ID and command.
func LauncherPath(profilesDir, profile, generation, command string) (string, error) {
	if _, err := Filename(strings.TrimSuffix(profile, ".toml")); err != nil || !strings.HasSuffix(profile, ".toml") {
		return "", apperrors.New("invalid_config", "invalid launcher profile")
	}
	if !ValidID(generation) || command == "" || filepath.Base(command) != command || strings.ContainsAny(command, `/\`) || command == "." || command == ".." {
		return "", apperrors.New("invalid_config", "invalid profile launcher path")
	}
	dir := filepath.Join(profilesDir, strings.TrimSuffix(profile, ".toml"), "launchers", generation)
	if !platform.PathWithin(profilesDir, filepath.Join(dir, command)) {
		return "", apperrors.New("invalid_config", "profile launcher is outside profiles")
	}
	return filepath.Join(dir, command), nil
}
