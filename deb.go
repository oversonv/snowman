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

func splitControlParagraphs(raw string) []string {
	return deb.SplitControlParagraphs(raw)
}

func debToZip(raw []byte) ([]byte, error) {
	return deb.ToZip(currentCLIContext(), raw)
}

func debToZipWithContext(ctx context.Context, raw []byte) ([]byte, error) {
	return deb.ToZip(ctx, raw)
}

func runXZDecompress(raw []byte, limit int64) ([]byte, error) {
	return deb.RunXZDecompress(currentCLIContext(), raw, limit)
}

func runXZDecompressWithContext(ctx context.Context, raw []byte, limit int64) ([]byte, error) {
	return deb.RunXZDecompress(ctx, raw, limit)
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

func decompressDebTar(raw []byte, memberName string, limit int64) ([]byte, error) {
	return deb.DecompressDebTar(currentCLIContext(), raw, memberName, limit)
}

func readDebControlTar(raw []byte) ([]byte, error) {
	return deb.ReadDebControlTar(raw)
}

func filterDebianArchitectureRestriction(raw, architecture, operatingSystem string) (string, bool, error) {
	return deb.FilterDebianArchitectureRestriction(raw, architecture, operatingSystem)
}
