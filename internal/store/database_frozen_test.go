package store

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func TestFrozenUnionGlobalAndPerProfile(t *testing.T) {
	db := domain.Database{
		FrozenPackages: map[string]string{"glob": "1.0.0", "shared": "2.0.0"},
		ProfileFrozen: map[string]map[string]string{
			"default.toml": {"prof": "3.0.0", "shared": "2.0.0"},
			"work.toml":    {"other": "4.0.0"},
		},
	}
	lines := FrozenPackages(db, "default.toml")
	want := []string{"glob#1.0.0", "other#4.0.0", "prof#3.0.0", "shared#2.0.0"}
	if len(lines) != len(want) {
		t.Fatalf("FrozenPackages = %#v, want %#v", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("FrozenPackages = %#v, want %#v", lines, want)
		}
	}
	if !IsPackageFrozen(db, "work.toml", "glob", "1.0.0") {
		t.Fatal("global pin must apply in every profile")
	}
	// empty profile: only global counts; "prof" is per-profile only
	if IsPackageFrozen(db, "", "prof", "") {
		t.Fatal("per-profile pin leaked into global check")
	}
	if !IsPackageFrozen(db, "default.toml", "prof", "") {
		t.Fatal("unspecified version must match any per-profile pin")
	}
	if IsPackageFrozen(db, "default.toml", "glob", "9.9.9") {
		t.Fatal("global pin for a different version must not match")
	}
}
