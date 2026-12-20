package settingsformat

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

// PROFILE-P1: ValidateEnabledSpecs on the RAW enabled list.
func TestValidateEnabledSpecs(t *testing.T) {
	cases := []struct {
		name    string
		specs   []string
		wantErr string // substring of detail; "" means valid
	}{
		{"empty", nil, ""},
		{"single concrete", []string{"uv#1.0.0"}, ""},
		{"multiple concrete", []string{"uv#1.0.0", "git#2.0"}, ""},
		{"legacy canonicalizes", []string{"uv==1.0.0"}, ""},
		{"no separator", []string{"uv"}, "enabled entry must be name#version: uv"},
		{"empty name", []string{"#1.0.0"}, "enabled entry must be name#version: #1.0.0"},
		{"empty version", []string{"uv#"}, "enabled entry must be name#version: uv#"},
		{"latest lower", []string{"uv#latest"}, "stored profile entry uv#latest must be a concrete"},
		{"latest upper", []string{"uv#LATEST"}, "stored profile entry uv#LATEST must be a concrete"},
		{"latest legacy form", []string{"uv==latest"}, "stored profile entry uv==latest must be a concrete"},
		{"dup different versions", []string{"uv#1.0.0", "uv#2.0.0"}, "duplicate package in profile: uv#1.0.0 and uv#2.0.0"},
		{"dup identical", []string{"uv#1.0.0", "uv#1.0.0"}, "duplicate package in profile: uv#1.0.0 and uv#1.0.0"},
		{"dup legacy vs canonical", []string{"uv==1.0.0", "uv#2.0.0"}, "duplicate package in profile: uv==1.0.0 and uv#2.0.0"},
		{"dup normalized name", []string{"Uv#1.0.0", "uv#1.0.0"}, "duplicate package in profile: Uv#1.0.0 and uv#1.0.0"},
		{"second entry bad", []string{"git#2.0", "uv"}, "enabled entry must be name#version: uv"},
		{"latest after valid", []string{"git#2.0", "uv#Latest"}, "must be a concrete name#version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEnabledSpecs(tc.specs)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateEnabledSpecs(%v) = %v, want nil", tc.specs, err)
				}
				return
			}
			wantDetail := tc.wantErr
			if err == nil {
				t.Fatalf("ValidateEnabledSpecs(%v) = nil, want invalid_config %q", tc.specs, wantDetail)
			}
			appErr, ok := apperrors.As(err)
			if !ok || appErr.Code != "invalid_config" {
				t.Fatalf("ValidateEnabledSpecs(%v) = %v, want invalid_config code", tc.specs, err)
			}
			if !strings.Contains(appErr.Detail, wantDetail) {
				t.Fatalf("detail = %q, want substring %q", appErr.Detail, wantDetail)
			}
		})
	}
}

func TestValidateEnabledSpecsQualified(t *testing.T) {
	cases := []struct {
		name     string
		specs    []string
		channels map[string]bool
		wantErr  string
	}{
		{"qualified concrete", []string{"termux#uv#1.0.0"}, nil, ""},
		{"qualified+legacy distinct", []string{"termux#uv#1.0.0", "git#2.0"}, nil, ""},
		{"qualified latest", []string{"termux#uv#latest"}, nil, "must be a concrete"},
		{"mixed dup qualified+legacy", []string{"termux#uv#1.0.0", "uv#1.0.0"}, nil, "duplicate package in profile: termux#uv#1.0.0 and uv#1.0.0"},
		{"mixed dup legacy+qualified diff version", []string{"uv#2.0.0", "spkg#uv#1.0.0"}, nil, "duplicate package in profile"},
		{"nonexistent channel", []string{"nope#uv#1.0.0"}, map[string]bool{"termux": true}, `channel "nope" not found for entry nope#uv#1.0.0`},
		{"existing channel", []string{"termux#uv#1.0.0"}, map[string]bool{"termux": true}, ""},
		{"legacy skips channel check", []string{"uv#1.0.0"}, map[string]bool{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEnabledSpecsWithChannels(tc.specs, tc.channels)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestNormalizeSettingsPreservesQualification(t *testing.T) {
	settings := domain.Settings{Enabled: []string{"uv#1.0.0", "termux#git#2.0"}}
	if err := NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	want := []string{"termux#git#2.0", "uv#1.0.0"}
	if len(settings.Enabled) != len(want) {
		t.Fatalf("Enabled = %#v, want %#v", settings.Enabled, want)
	}
	for i := range want {
		if settings.Enabled[i] != want[i] {
			t.Fatalf("Enabled = %#v, want %#v", settings.Enabled, want)
		}
	}
	// Mixed dup, equal version: qualified beats legacy (documented read-path choice).
	settings = domain.Settings{Enabled: []string{"uv#1.0.0", "termux#uv#1.0.0", "git#2.0"}}
	if err := NormalizeSettings(&settings); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range settings.Enabled {
		if e == "termux#uv#1.0.0" {
			found = true
		}
		if e == "uv#1.0.0" {
			t.Fatalf("legacy dup survived normalization: %#v", settings.Enabled)
		}
	}
	if !found {
		t.Fatalf("qualified entry missing: %#v", settings.Enabled)
	}
}
