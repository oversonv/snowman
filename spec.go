package snowman

import "github.com/oversonv/snowman/internal/version"

func isValidPackageName(name string) bool { return version.IsValidPackageName(name) }
func validatePackageName(name string) error {
	return version.ValidatePackageName(name)
}
func validateVersion(v string) error { return version.ValidateVersion(v) }
func normalizePackageName(name string) string {
	return version.NormalizePackageName(name)
}
func parseRepoPackageSpec(spec string) (string, string, string, error) {
	return version.ParseRepoPackageSpec(spec)
}
func parseEnvUpdateSpec(spec string) (string, string, error) {
	return version.ParseEnvUpdateSpec(spec)
}
func parsePackageVersion(spec string) (string, string, error) {
	return version.ParsePackageVersion(spec)
}
func parsePackageVersionWithLatest(spec string, allowLatest bool) (string, string, error) {
	return version.ParsePackageVersionWithLatest(spec, allowLatest)
}
func parseStoredPackageVersion(spec string) (string, string, error) {
	return version.ParseStoredPackageVersion(spec)
}
func formatPackageVersion(name, ver string) string {
	return version.FormatPackageVersion(name, ver)
}
func formatRepoPackageSpec(repo, name, ver string) string {
	return version.FormatRepoPackageSpec(repo, name, ver)
}
func parseInstallSpec(spec string) (string, string, string, error) {
	return version.ParseInstallSpec(spec)
}
func parseInstallSpecWithChannels(spec string, isChannel func(string) bool) (string, string, string, error) {
	return version.ParseInstallSpecWithChannels(spec, isChannel)
}
func parseRemoveSpec(spec string) (string, string, error) {
	return version.ParseRemoveSpec(spec)
}
func parseFreezeSpec(spec string) (string, string, error) {
	return version.ParseFreezeSpec(spec)
}
func parseUpdateSpec(spec string) (string, string, error) {
	return version.ParseUpdateSpec(spec)
}
func parseUpdateSpecWithChannels(spec string, isChannel func(string) bool) (string, string, error) {
	return version.ParseUpdateSpecWithChannels(spec, isChannel)
}
