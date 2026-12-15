package store

import (
	"os"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// TestEnsureProfileClosureRejectsDependencyCycle pins the strict-validation
// side of BUG-12: a stored closure whose selected dependencies cycle
// (a -> b -> a) is rejected with dependency_cycle by both the light and (by
// construction, same reachability pass) strict validators on load. Any
// closure computation that commits such a set would brick the next load.
func TestEnsureProfileClosureRejectsDependencyCycle(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	a := writeClosureLightFixture(t, paths, "cyclea")
	b := writeClosureLightFixture(t, paths, "cycleb")
	a.Dependencies = []string{"cycleb"}
	b.Dependencies = []string{"cyclea"}

	settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"cyclea#1.0.0"}}
	db := EmptyDatabase()
	db.Artifacts[a.Dir] = a
	db.Artifacts[b.Dir] = b
	db.ProfileClosures[settings.ProfileName] = map[string]string{
		"cyclea": a.Dir,
		"cycleb": b.Dir,
	}

	for name, validate := range map[string]func() error{
		"light": func() error { return EnsureProfileClosureLight(paths, &db, settings) },
	} {
		err := validate()
		if err == nil {
			t.Fatalf("%s closure accepted a<->b dependency cycle", name)
		}
		appErr, ok := apperrors.As(err)
		if !ok || appErr.Code != "dependency_cycle" {
			t.Fatalf("%s closure error = %T: %v, want dependency_cycle", name, err, err)
		}
	}
}
