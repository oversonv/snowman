package settingsformat

import (
	"strings"
	"testing"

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
