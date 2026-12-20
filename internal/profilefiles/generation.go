package profilefiles

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/version"
)

// SchemaVersion is the profile generation manifest schema version.
const SchemaVersion = 1

// IDPattern matches valid profile generation IDs.
var IDPattern = regexp.MustCompile(`^[a-z0-9]+$`)

var profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ValidID reports whether id is a valid profile generation ID.
func ValidID(id string) bool { return IDPattern.MatchString(id) }

// Filename returns the profile filename for a bare profile name.
func Filename(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !profileNamePattern.MatchString(name) {
		return "", apperrors.New("invalid_config", "profile name must contain only letters, numbers, underscores, and hyphens")
	}
	return name + ".toml", nil
}

// ProfilePath returns the validated path of a profile file inside profilesDir.
func ProfilePath(profilesDir, filename string) (string, error) {
	if filename == "profiles.lock" || filepath.Base(filename) != filename || !strings.HasSuffix(filename, ".toml") {
		return "", apperrors.New("invalid_config", "invalid profile filename")
	}
	name := strings.TrimSuffix(filename, ".toml")
	valid, err := Filename(name)
	if err != nil || valid != filename {
		return "", apperrors.New("invalid_config", "invalid profile filename")
	}
	path := filepath.Join(profilesDir, filename)
	if !platform.PathWithin(profilesDir, path) {
		return "", apperrors.New("invalid_config", "profile path is outside the profiles directory")
	}
	return path, nil
}

// Directory returns the generations directory for a profile filename.
func Directory(profilesDir, profile string) (string, error) {
	profilePath, err := ProfilePath(profilesDir, profile)
	if err != nil {
		return "", err
	}
	profileInfo, profileErr := os.Lstat(profilePath)
	if profileErr != nil && !os.IsNotExist(profileErr) {
		return "", apperrors.Wrap("io_error", "inspect profile generation owner", profileErr)
	}
	if profileErr == nil && !profileInfo.Mode().IsRegular() {
		return "", apperrors.New("invalid_config", "profile generation owner must be a regular file")
	}
	name := strings.TrimSuffix(filepath.Base(profilePath), ".toml")
	profileDir := filepath.Join(profilesDir, name)
	generationDir := filepath.Join(profileDir, "generations")
	for _, dir := range []string{profileDir, generationDir} {
		info, statErr := os.Lstat(dir)
		if os.IsNotExist(statErr) {
			continue
		}
		if statErr != nil {
			return "", apperrors.Wrap("io_error", "inspect profile generation directory", statErr)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", apperrors.New("invalid_config", "profile generation path must contain only real directories")
		}
	}
	return generationDir, nil
}

// ManifestPath returns the path of a generation manifest.
func ManifestPath(profilesDir, profile, id string) (string, error) {
	if !IDPattern.MatchString(id) {
		return "", apperrors.New("invalid_config", "invalid profile generation ID")
	}
	dir, err := Directory(profilesDir, profile)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id+".json"), nil
}

// PointerPath returns the path of the current-generation pointer file.
func PointerPath(profilesDir, profile string) (string, error) {
	dir, err := Directory(profilesDir, profile)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(dir), ".generation"), nil
}

// ReadCurrent returns the current generation ID for a profile filename, or "".
func ReadCurrent(profilesDir, profile string) (string, error) {
	path, err := PointerPath(profilesDir, profile)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		dir, dirErr := Directory(profilesDir, profile)
		if dirErr != nil {
			return "", dirErr
		}
		entries, readErr := os.ReadDir(dir)
		if os.IsNotExist(readErr) {
			return "", nil
		}
		if readErr != nil {
			return "", apperrors.Wrap("io_error", "inspect profile generations", readErr)
		}
		if len(entries) != 0 {
			return "", apperrors.New("invalid_database", "profile has generations but no current generation pointer")
		}
		return "", nil
	}
	if err != nil {
		return "", apperrors.Wrap("io_error", "read current profile generation", err)
	}
	if !info.Mode().IsRegular() {
		return "", apperrors.New("invalid_config", "profile generation pointer must be a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", apperrors.Wrap("io_error", "read current profile generation", err)
	}
	id := strings.TrimSpace(string(raw))
	if !IDPattern.MatchString(id) {
		return "", apperrors.New("invalid_config", "profile generation pointer contains an invalid ID")
	}
	path2, err := ManifestPath(profilesDir, profile, id)
	if err != nil {
		return "", err
	}
	if _, err := ReadManifest(path2, profile, id); err != nil {
		return "", apperrors.Wrap("invalid_database", "validate current profile generation", err)
	}
	return id, nil
}

// Digest computes the SHA-256 digest of a generation with its Digest cleared.
func Digest(generation domain.ProfileGeneration) (string, error) {
	generation.Digest = ""
	raw, err := json.Marshal(generation)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// validateChannelSnapshot checks the PROFILE-P2 lock snapshot shape:
// entries sorted by channel name (builder guarantees deterministic
// order), each naming a channel. Absent snapshot (pre-P2 manifests)
// is valid.
func validateChannelSnapshot(channels []domain.ChannelSnapshot) error {
	for i, ch := range channels {
		if ch.Name == "" {
			return apperrors.New("invalid_database", "profile generation channel snapshot entry is missing a channel name")
		}
		if i > 0 && (channels[i-1].Name > ch.Name || (channels[i-1].Name == ch.Name && channels[i-1].URL >= ch.URL)) {
			return apperrors.New("invalid_database", "profile generation channel snapshot is not sorted by channel name")
		}
	}
	return nil
}

// validateFrozenGlobal checks the sealed global freeze registry
// snapshot shape (DERIVED-DB M-1). Absent (nil, pre-change manifests)
// is valid. Entries are NOT checked against this profile's closure:
// global pins legitimately name packages absent from the sealing
// profile.
func validateFrozenGlobal(frozenGlobal *map[string]string) error {
	if frozenGlobal == nil {
		return nil
	}
	for name, pinned := range *frozenGlobal {
		if name == "" || !version.IsValid(pinned) {
			return apperrors.New("invalid_database", "profile generation contains an invalid global frozen package")
		}
	}
	return nil
}

// Encode validates and encodes a generation manifest.
func Encode(generation domain.ProfileGeneration) ([]byte, error) {
	if generation.SchemaVersion != SchemaVersion || !IDPattern.MatchString(generation.ID) || generation.Profile == "" || generation.CreatedAt.IsZero() {
		return nil, apperrors.New("invalid_database", "profile generation metadata is incomplete")
	}
	if err := validateChannelSnapshot(generation.Channels); err != nil {
		return nil, err
	}
	if err := validateFrozenGlobal(generation.FrozenGlobal); err != nil {
		return nil, err
	}
	digest, err := Digest(generation)
	if err != nil {
		return nil, err
	}
	if generation.Digest != digest {
		return nil, apperrors.New("invalid_database", "profile generation digest does not match its contents")
	}
	return platform.MarshalPythonJSON(generation)
}

// ValidatePayload validates a raw generation manifest for profile/id.
func ValidatePayload(raw []byte, profile, id string) error {
	var generation domain.ProfileGeneration
	if err := json.Unmarshal(raw, &generation); err != nil {
		return apperrors.Wrap("invalid_database", "parse profile generation", err)
	}
	if generation.ID != id || generation.Profile != profile || generation.SchemaVersion != SchemaVersion || generation.CreatedAt.IsZero() || generation.Closure == nil {
		return apperrors.New("invalid_database", "profile generation identity or schema is invalid")
	}
	if err := validateChannelSnapshot(generation.Channels); err != nil {
		return err
	}
	if err := validateFrozenGlobal(generation.FrozenGlobal); err != nil {
		return err
	}
	digest, err := Digest(generation)
	if err != nil {
		return err
	}
	if generation.Digest != digest {
		return apperrors.New("invalid_database", "profile generation digest does not match its contents")
	}
	return nil
}

// ReadManifest reads and validates the generation manifest at path.
func ReadManifest(path, profile, id string) (domain.ProfileGeneration, error) {
	if !IDPattern.MatchString(id) {
		return domain.ProfileGeneration{}, apperrors.New("invalid_config", "invalid profile generation ID")
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return domain.ProfileGeneration{}, apperrors.New("profile_not_found", "generation "+id)
		}
		return domain.ProfileGeneration{}, apperrors.Wrap("io_error", "read profile generation", err)
	}
	if !info.Mode().IsRegular() {
		return domain.ProfileGeneration{}, apperrors.New("invalid_database", "profile generation manifest must be a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return domain.ProfileGeneration{}, apperrors.Wrap("io_error", "read profile generation", err)
	}
	if err := ValidatePayload(raw, profile, id); err != nil {
		return domain.ProfileGeneration{}, err
	}
	var generation domain.ProfileGeneration
	if err := json.Unmarshal(raw, &generation); err != nil {
		return domain.ProfileGeneration{}, apperrors.Wrap("invalid_database", "parse profile generation", err)
	}
	return generation, nil
}

// Validate checks schema, ID, digest and frozen entries against artifacts
// (keyed by artifact dir). Owner and closure-reachability checks that need
// the full database remain with the caller.
func Validate(generation domain.ProfileGeneration, artifacts map[string]domain.InstalledPackage) error {
	if generation.SchemaVersion != SchemaVersion || !IDPattern.MatchString(generation.ID) {
		return apperrors.New("invalid_database", "profile generation schema or ID is invalid")
	}
	if err := validateChannelSnapshot(generation.Channels); err != nil {
		return err
	}
	if err := validateFrozenGlobal(generation.FrozenGlobal); err != nil {
		return err
	}
	digest, err := Digest(generation)
	if err != nil {
		return err
	}
	if generation.Digest != digest {
		return apperrors.New("invalid_database", "profile generation digest does not match its contents")
	}
	for name, frozenVersion := range generation.Frozen {
		artifactID, exists := generation.Closure[version.NormalizePackageName(name)]
		pkg, artifactExists := artifacts[artifactID]
		if !exists || !artifactExists || !version.Equal(pkg.Version, frozenVersion) {
			return apperrors.New("invalid_database", "profile generation contains an invalid frozen package")
		}
	}
	return nil
}

// List reads all generation manifests for a bare profile name.
func List(profilesDir, name string) ([]domain.ProfileGeneration, string, error) {
	filename, err := Filename(name)
	if err != nil {
		return nil, "", err
	}
	profileFile, err := ProfilePath(profilesDir, filename)
	if err != nil {
		return nil, "", err
	}
	profileInfo, err := os.Lstat(profileFile)
	if os.IsNotExist(err) {
		return nil, "", apperrors.New("profile_not_found", name)
	}
	if err != nil {
		return nil, "", apperrors.Wrap("io_error", "inspect profile", err)
	}
	if !profileInfo.Mode().IsRegular() {
		return nil, "", apperrors.New("invalid_config", "profile must be a regular file")
	}
	dir, err := Directory(profilesDir, filename)
	if err != nil {
		return nil, "", err
	}
	current, err := ReadCurrent(profilesDir, filename)
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []domain.ProfileGeneration{}, current, nil
	}
	if err != nil {
		return nil, "", apperrors.Wrap("io_error", "list profile generations", err)
	}
	generations := make([]domain.ProfileGeneration, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			return nil, "", apperrors.New("invalid_database", "generation directory contains an unsupported entry")
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil, "", apperrors.New("invalid_database", "generation directory contains a non-regular manifest")
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		generation, err := ReadManifest(filepath.Join(dir, entry.Name()), filename, id)
		if err != nil {
			return nil, "", err
		}
		generations = append(generations, generation)
	}
	if current != "" {
		found := false
		for _, generation := range generations {
			if generation.ID == current {
				found = true
				break
			}
		}
		if !found {
			return nil, "", apperrors.New("invalid_database", "current generation pointer references a missing manifest")
		}
	}
	sort.Slice(generations, func(i, j int) bool {
		if generations[i].CreatedAt.Equal(generations[j].CreatedAt) {
			return generations[i].ID < generations[j].ID
		}
		return generations[i].CreatedAt.Before(generations[j].CreatedAt)
	})
	return generations, current, nil
}

func listProfileFilenames(profilesDir string) ([]string, error) {
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return nil, err
	}
	filenames := []string{}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".toml") {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			if _, err := ProfilePath(profilesDir, entry.Name()); err == nil {
				filenames = append(filenames, entry.Name())
			}
		}
	}
	sort.Strings(filenames)
	return filenames, nil
}

// ListAll returns every profile's retained generations keyed by profile
// filename ("name.toml"), plus each profile's current generation ID
// ("" when the profile has no generations). A missing profiles
// directory yields empty maps (fresh install). Profiles are visited in
// sorted filename order (map insertion is irrelevant to callers, but
// error precedence is deterministic). Any broken profile surfaces as
// an error, matching List.
func ListAll(profilesDir string) (map[string][]domain.ProfileGeneration, map[string]string, error) {
	generationsByProfile := map[string][]domain.ProfileGeneration{}
	currentByProfile := map[string]string{}
	profiles, err := listProfileFilenames(profilesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return generationsByProfile, currentByProfile, nil
		}
		return nil, nil, apperrors.Wrap("io_error", "list profiles", err)
	}
	for _, profile := range profiles {
		name := strings.TrimSuffix(profile, ".toml")
		generations, current, err := List(profilesDir, name)
		if err != nil {
			return nil, nil, err
		}
		generationsByProfile[profile] = generations
		currentByProfile[profile] = current
	}
	return generationsByProfile, currentByProfile, nil
}

// ReferencedArtifactIDs returns the set of artifact IDs referenced by the
// closure of any retained generation under profilesDir, including
// generations that are not currently active. It lists each profile's
// generations exactly once, regardless of how many IDs the caller then
// checks. Any broken or invalid generation manifest surfaces as an error,
// matching List and the single-pass collection in CollectStoreGC.
func ReferencedArtifactIDs(profilesDir string) (map[string]bool, error) {
	profiles, err := listProfileFilenames(profilesDir)
	if err != nil {
		return nil, apperrors.Wrap("io_error", "list profiles while checking generation references", err)
	}
	referenced := map[string]bool{}
	for _, profile := range profiles {
		name := strings.TrimSuffix(profile, ".toml")
		generations, _, err := List(profilesDir, name)
		if err != nil {
			return nil, err
		}
		for _, generation := range generations {
			for _, artifactID := range generation.Closure {
				referenced[artifactID] = true
			}
		}
	}
	return referenced, nil
}

// ArtifactReferencedByGenerations reports whether any retained generation
// under profilesDir needs artifactID, including generations that are not
// currently active. Retained for compatibility; callers checking many IDs
// should use ReferencedArtifactIDs to avoid re-listing every generation
// per ID.
func ArtifactReferencedByGenerations(profilesDir, artifactID string) (bool, error) {
	profiles, err := listProfileFilenames(profilesDir)
	if err != nil {
		return false, apperrors.Wrap("io_error", "list profiles while checking generation references", err)
	}
	for _, profile := range profiles {
		name := strings.TrimSuffix(profile, ".toml")
		generations, _, err := List(profilesDir, name)
		if err != nil {
			return false, err
		}
		for _, generation := range generations {
			for _, referenced := range generation.Closure {
				if referenced == artifactID {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
