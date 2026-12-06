package snowman

import (
	"context"
	"time"

	"github.com/oversonv/snowman/internal/repository/apt"
)

type aptRelease = apt.Release

func defaultAPTChannel(channel Channel) Channel {
	return apt.DefaultChannel(channel)
}

func loadAPTRepositoryIndex(channel Channel) (RepositoryIndex, error) {
	return apt.LoadAPTIndex(currentCLIContext(), channel)
}

func verifyAPTReleaseSignature(release, signature []byte, channel Channel) error {
	return apt.VerifyAPTReleaseSignature(currentCLIContext(), release, signature, channel)
}

func verifyAPTReleaseSignatureWithContext(parent context.Context, release, signature []byte, channel Channel) error {
	return apt.VerifyAPTReleaseSignature(parent, release, signature, channel)
}

func aptChannelKeyringPath(channel Channel) string {
	return apt.ChannelKeyringPath(channel)
}

func parseAPTRelease(raw string) (aptRelease, error) {
	return apt.ParseAPTRelease(raw)
}

func validateAPTReleaseFreshness(release aptRelease, now time.Time) error {
	return apt.ValidateReleaseFreshness(release, now)
}

func parseAPT_Packages(raw []byte) ([]RepositoryVersion, error) {
	return apt.ParseAPTPackages(raw)
}

func validAPTToken(value string) bool {
	return apt.ValidToken(value)
}

func validDebianArchitecture(value string) bool {
	return apt.ValidDebianArchitecture(value)
}

func validRepositoryRelativePath(value string) bool {
	return apt.ValidRelativePath(value)
}
