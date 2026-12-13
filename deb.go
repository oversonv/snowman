package snowman

import (
	"context"

	"github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/platform"
)

const maxDebControlSize = deb.MaxDebControlSize

func runtimeDebianArchitecture() string { return platform.DebianArchitecture() }

func parseControlFieldsStrict(raw string) (map[string]string, error) {
	return deb.ParseControlFieldsStrict(raw)
}

func debToZip(raw []byte) ([]byte, error) {
	return deb.ToZip(currentCLIContext(), raw)
}

func debToZipWithContext(ctx context.Context, raw []byte) ([]byte, error) {
	return deb.ToZip(ctx, raw)
}

func parseDebDependencies(fields ...string) ([]string, error) {
	return deb.ParseDependencies(fields...)
}

func goArchitectureForDebian(arch string) string {
	return deb.GoArchitectureForDebian(arch)
}

func readDebAr(raw []byte) ([]deb.ArMember, error) {
	return deb.ReadDebAr(raw)
}

func readDebControlTar(raw []byte) ([]byte, error) {
	return deb.ReadDebControlTar(raw)
}

func filterDebianArchitectureRestriction(raw, architecture, operatingSystem string) (string, bool, error) {
	return deb.FilterDebianArchitectureRestriction(raw, architecture, operatingSystem)
}
