package snowman

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/profilefiles"
)

func generationDirectory(paths AppPaths, profile string) (string, error) {
	return profilefiles.Directory(paths.Profiles, profile)
}

func generationPath(paths AppPaths, profile, id string) (string, error) {
	return profilefiles.ManifestPath(paths.Profiles, profile, id)
}

func generationPointerPath(paths AppPaths, profile string) (string, error) {
	return profilefiles.PointerPath(paths.Profiles, profile)
}

func readCurrentGeneration(paths AppPaths, profile string) (string, error) {
	return profilefiles.ReadCurrent(paths.Profiles, profile)
}

func newProfileGeneration(profile string, settings Settings, db Database) (ProfileGeneration, error) {
	name := strings.TrimSuffix(profile, ".toml")
	filename, err := profileFilename(name)
	if err != nil {
		return ProfileGeneration{}, err
	}
	if filename != profile || settings.ProfileName != profile {
		return ProfileGeneration{}, appError("invalid_config", "profile generation owner does not match its settings")
	}
	now := time.Now().UTC()
	closure := map[string]string{}
	for name, artifactID := range db.ProfileClosures[profile] {
		closure[name] = artifactID
	}
	frozen := map[string]string{}
	for name, version := range db.ProfileFrozen[profile] {
		frozen[name] = version
	}
	generation := ProfileGeneration{
		SchemaVersion: profilefiles.SchemaVersion,
		ID:            fmt.Sprintf("%x", now.UnixNano()),
		Profile:       profile,
		CreatedAt:     now,
		Enabled:       append([]string{}, settings.Enabled...),
		Closure:       closure,
		Frozen:        frozen,
	}
	digest, err := profilefiles.Digest(generation)
	if err != nil {
		return ProfileGeneration{}, err
	}
	generation.Digest = digest
	return generation, nil
}

func generationPointerChange(paths AppPaths, profile, id string) (transactionFileChange, error) {
	path, err := generationPointerPath(paths, profile)
	if err != nil {
		return transactionFileChange{}, err
	}
	if !profilefiles.ValidID(id) {
		return transactionFileChange{}, appError("invalid_config", "invalid profile generation ID")
	}
	return captureTransactionFileChange(path, []byte(id+"\n"), 0o600, false)
}

func generationManifestChange(paths AppPaths, generation ProfileGeneration) (transactionFileChange, error) {
	path, err := generationPath(paths, generation.Profile, generation.ID)
	if err != nil {
		return transactionFileChange{}, err
	}
	if _, err := os.Lstat(path); err == nil {
		return transactionFileChange{}, appError("invalid_database", "profile generation ID already exists")
	} else if !os.IsNotExist(err) {
		return transactionFileChange{}, wrapAppError("io_error", "check profile generation path", err)
	}
	content, err := profilefiles.Encode(generation)
	if err != nil {
		return transactionFileChange{}, err
	}
	return captureTransactionFileChange(path, content, 0o644, false)
}
