package cli

import (
	"reflect"
	"testing"
)

// PERF-11: with no profile named, environmentSettings must return the
// Bootstrap-loaded active settings unchanged and must not touch disk
// (a load against zero paths would not return this exact value).
func TestEnvironmentSettingsReusesBootstrapWhenUnnamed(t *testing.T) {
	active := Settings{
		ProfileName:  "default.toml",
		ProfilePath:  "/nonexistent/default.toml",
		Channels:     []Channel{{Name: "main", URL: "https://example.invalid"}},
		Enabled:      []string{"demo#1.0.0"},
		GenerationID: "gen-1",
	}
	got, err := environmentSettings(AppPaths{}, "", active, true)
	if err != nil {
		t.Fatalf("environmentSettings(unnamed) error = %v, want nil (no load)", err)
	}
	if !reflect.DeepEqual(got, active) {
		t.Fatalf("environmentSettings(unnamed) = %+v, want Bootstrap active unchanged %+v", got, active)
	}
}
