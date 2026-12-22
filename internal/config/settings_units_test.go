package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// Own-package unit pins for the small pure/validation units in config that
// previously were only reachable through the CLI suite ( DeriveChannelName,
// Clone/Set/RemoveEnabledPackage, SaveSettings, parseChannelsJSON, the
// pre-load argument checks of ChannelInstallMany/ChannelRemoveMany, and
// ReadProfileLock).

func assertAppErrorCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != wantCode {
		t.Fatalf("err = %v (%#v), want AppError code %q", err, appErr, wantCode)
	}
}

func TestDeriveChannelName(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "pypi.org host", url: "https://pypi.org/simple/demo/", want: "pypi"},
		{name: "pypi subdomain", url: "https://files.pypi.org/packages/demo/", want: "pypi"},
		{name: "pypi case-insensitive host", url: "https://FILES.PYPI.ORG/x/", want: "pypi"},
		{name: "last path segment", url: "https://example.com/repository/stable", want: "stable"},
		{name: "trailing slash", url: "https://example.com/repository/stable/", want: "stable"},
		{name: "git suffix stripped", url: "https://example.com/team/repo.git", want: "repo"},
		{name: "git suffix with trailing slash", url: "https://example.com/team/repo.git/", want: "repo"},
		{name: "dot truncation", url: "https://example.com/foo.bar", want: "foo"},
		{name: "colon truncation", url: "https://example.com/foo:bar", want: "foo"},
		{name: "host fallback first label", url: "https://repo.example.org/", want: "repo"},
		{name: "host fallback no path", url: "https://example.com", want: "example"},
		{name: "dot-git segment falls back to host", url: "https://example.com/.git", want: "example"},
		{name: "empty", url: "", want: "channel"},
		{name: "blank", url: "   ", want: "channel"},
		{name: "surrounding space trimmed", url: "  https://example.com/repository/stable  ", want: "stable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeriveChannelName(tc.url); got != tc.want {
				t.Fatalf("DeriveChannelName(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}
}

func TestCloneSettingsCopiesSlices(t *testing.T) {
	orig := domain.Settings{
		Channels:                  []domain.Channel{{Name: "main", URL: "https://example.org/repo"}},
		Enabled:                   []string{"demo#1.0"},
		ProfileName:               "default.toml",
		ProfilePath:               "/profiles/default.toml",
		GenerationID:              "gen7",
		EnabledNeedsNormalization: true,
	}
	clone := CloneSettings(orig)
	if clone.ProfileName != orig.ProfileName || clone.ProfilePath != orig.ProfilePath ||
		clone.GenerationID != orig.GenerationID ||
		clone.EnabledNeedsNormalization != orig.EnabledNeedsNormalization {
		t.Fatalf("scalar metadata not copied: %#v", clone)
	}
	clone.Channels[0].Name = "changed"
	clone.Enabled[0] = "changed#9.9"
	clone.Enabled = append(clone.Enabled, "extra#1.0")
	if orig.Channels[0].Name != "main" || len(orig.Enabled) != 1 || orig.Enabled[0] != "demo#1.0" {
		t.Fatalf("clone aliases original slices: orig=%#v", orig)
	}
	empty := CloneSettings(domain.Settings{})
	if empty.Channels != nil || empty.Enabled != nil {
		t.Fatalf("CloneSettings(empty) = %#v, want nil slices preserved", empty)
	}
}

func TestSetEnabledPackage(t *testing.T) {
	t.Run("nil settings", func(t *testing.T) {
		assertAppErrorCode(t, SetEnabledPackage(nil, "demo", "1.0"), "invalid_config")
	})
	t.Run("invalid name", func(t *testing.T) {
		s := domain.Settings{}
		assertAppErrorCode(t, SetEnabledPackage(&s, "bad/name", "1.0"), "invalid_package_name")
	})
	t.Run("invalid version", func(t *testing.T) {
		s := domain.Settings{}
		assertAppErrorCode(t, SetEnabledPackage(&s, "demo", "bad version!"), "invalid_version")
	})
	t.Run("malformed existing entry", func(t *testing.T) {
		s := domain.Settings{Enabled: []string{"garbage"}}
		err := SetEnabledPackage(&s, "demo", "1.0")
		assertAppErrorCode(t, err, "invalid_config")
		if appErr, _ := apperrors.As(err); !strings.Contains(appErr.Detail, "garbage") {
			t.Fatalf("detail should name the malformed entry: %q", appErr.Detail)
		}
	})
	t.Run("append and replace by normalized name", func(t *testing.T) {
		s := domain.Settings{Enabled: []string{"my-pkg#1.0", "demo#1.0"}}
		if err := SetEnabledPackage(&s, "zeta", "2.0"); err != nil {
			t.Fatalf("append: %v", err)
		}
		// NormalizeSettings sorts by normalized key.
		want := []string{"demo#1.0", "my-pkg#1.0", "zeta#2.0"}
		if strings.Join(s.Enabled, ",") != strings.Join(want, ",") {
			t.Fatalf("after append Enabled = %v, want %v", s.Enabled, want)
		}
		// Same package under a differently-spelled raw name replaces the
		// entry instead of adding a duplicate.
		if err := SetEnabledPackage(&s, "My_Pkg", "1.5"); err != nil {
			t.Fatalf("replace: %v", err)
		}
		if len(s.Enabled) != 3 {
			t.Fatalf("replace duplicated entry: %v", s.Enabled)
		}
		found := false
		for _, spec := range s.Enabled {
			if strings.HasSuffix(spec, "#1.5") && strings.Contains(strings.ToLower(spec), "my_pkg") {
				found = true
			}
			if spec == "my-pkg#1.0" {
				t.Fatalf("stale version survived replace: %v", s.Enabled)
			}
		}
		if !found {
			t.Fatalf("replaced entry missing: %v", s.Enabled)
		}
	})
}

func TestRemoveEnabledPackage(t *testing.T) {
	t.Run("nil settings is a no-op", func(t *testing.T) {
		if err := RemoveEnabledPackage(nil, "demo", ""); err != nil {
			t.Fatalf("RemoveEnabledPackage(nil) = %v, want nil", err)
		}
	})
	t.Run("removes only the normalized match", func(t *testing.T) {
		s := domain.Settings{Enabled: []string{"demo#1.0", "my-pkg#2.0", "zeta#1.0"}}
		if err := RemoveEnabledPackage(&s, "My_Pkg", "ignored"); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if strings.Join(s.Enabled, ",") != "demo#1.0,zeta#1.0" {
			t.Fatalf("Enabled = %v, want [demo#1.0 zeta#1.0]", s.Enabled)
		}
	})
	t.Run("unknown name leaves list unchanged", func(t *testing.T) {
		s := domain.Settings{Enabled: []string{"demo#1.0"}}
		if err := RemoveEnabledPackage(&s, "ghost", ""); err != nil {
			t.Fatalf("remove unknown: %v", err)
		}
		if len(s.Enabled) != 1 || s.Enabled[0] != "demo#1.0" {
			t.Fatalf("Enabled = %v", s.Enabled)
		}
	})
}

func TestSaveSettings(t *testing.T) {
	t.Run("round trip", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.toml")
		in := domain.Settings{
			Channels: []domain.Channel{{
				Name: "main", URL: "https://example.org/repo",
			}},
			Enabled: []string{"demo#1.0"},
		}
		if err := SaveSettings(path, in); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out, err := settingsformat.ParseSettingsTOML(string(raw))
		if err != nil {
			t.Fatalf("re-parse saved settings: %v (%s)", err, raw)
		}
		if len(out.Channels) != 1 || out.Channels[0].Name != "main" ||
			len(out.Enabled) != 1 || out.Enabled[0] != "demo#1.0" {
			t.Fatalf("round trip mismatch: %#v", out)
		}
	})
	t.Run("invalid settings writes nothing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.toml")
		bad := domain.Settings{
			Channels: []domain.Channel{{Name: "main", URL: "ftp://example.org/repo"}},
		}
		assertAppErrorCode(t, SaveSettings(path, bad), "invalid_config")
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("SaveSettings created %s despite validation error (stat err=%v)", path, err)
		}
	})
}

func TestParseChannelsJSONForms(t *testing.T) {
	t.Run("wrapper object", func(t *testing.T) {
		got, err := parseChannelsJSON([]byte(`{"channels":[{"name":"main","url":"https://example.org/repo"}]}`))
		if err != nil || len(got) != 1 || got[0].Name != "main" {
			t.Fatalf("wrapper: %#v, %v", got, err)
		}
	})
	t.Run("legacy bare array", func(t *testing.T) {
		got, err := parseChannelsJSON([]byte(`[{"name":"legacy","url":"https://example.org/old"}]`))
		if err != nil || len(got) != 1 || got[0].Name != "legacy" {
			t.Fatalf("bare array: %#v, %v", got, err)
		}
	})
	t.Run("invalid JSON is invalid_config", func(t *testing.T) {
		_, err := parseChannelsJSON([]byte(`{"channels":[`))
		assertAppErrorCode(t, err, "invalid_config")
	})
	t.Run("non-array garbage is invalid_config", func(t *testing.T) {
		_, err := parseChannelsJSON([]byte(`"just a string"`))
		assertAppErrorCode(t, err, "invalid_config")
	})
	t.Run("removed APT fields are rejected", func(t *testing.T) {
		_, err := parseChannelsJSON([]byte(`{"channels":[{"name":"termux","url":"https://example.invalid/repository","format":"apt","distribution":"stable"}]}`))
		assertAppErrorCode(t, err, "invalid_config")
	})
}

func TestReadChannelsMissingAndInvalid(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "channels.json")
	channels, exists, err := ReadChannels(missing)
	if err != nil || exists || channels != nil {
		t.Fatalf("ReadChannels(missing) = %#v,%v,%v; want nil,false,nil", channels, exists, err)
	}
	bad := filepath.Join(t.TempDir(), "channels.json")
	if err := os.WriteFile(bad, []byte(`{nope`), 0o644); err != nil {
		t.Fatal(err)
	}
	channels, exists, err = ReadChannels(bad)
	assertAppErrorCode(t, err, "invalid_config")
	if !exists || channels != nil {
		t.Fatalf("ReadChannels(invalid) = %#v,%v; want nil,true", channels, exists)
	}
}

// The argument pre-checks run before any settings load, so a zero AppPaths
// is safe here and pinning them costs no fixture setup.
func TestChannelArgPrechecks(t *testing.T) {
	paths := duplicateTestPaths(t)
	tests := []struct {
		name string
		call func() error
		code string
	}{
		{name: "install no URLs", code: "missing_args",
			call: func() error { return ChannelInstallMany(paths, nil) }},
		{name: "install name with many URLs", code: "invalid_args",
			call: func() error {
				return ChannelInstallManyWithOptions(paths, []string{"https://a.example/r", "https://b.example/r"}, "", "mine")
			}},
		{name: "install invalid explicit name", code: "invalid_args",
			call: func() error {
				return ChannelInstallManyWithOptions(paths, []string{"https://a.example/r"}, "", "bad name!")
			}},
		{name: "remove no names", code: "missing_args",
			call: func() error { return ChannelRemoveMany(paths, nil) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertAppErrorCode(t, tc.call(), tc.code)
		})
	}
}

func TestReadProfileLock(t *testing.T) {
	t.Run("missing lock", func(t *testing.T) {
		paths := duplicateTestPaths(t)
		_, err := ReadProfileLock(paths)
		assertAppErrorCode(t, err, "invalid_config")
		if appErr, _ := apperrors.As(err); !strings.Contains(appErr.Detail, "missing") {
			t.Fatalf("detail = %q, want missing-lock wording", appErr.Detail)
		}
	})
	t.Run("lock referencing missing profile", func(t *testing.T) {
		paths := duplicateTestPaths(t)
		if err := os.WriteFile(paths.ProfilesLock, []byte("ghost.toml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadProfileLock(paths)
		assertAppErrorCode(t, err, "invalid_config")
		if appErr, _ := apperrors.As(err); !strings.Contains(appErr.Detail, "ghost.toml") {
			t.Fatalf("detail should name the missing profile: %q", appErr.Detail)
		}
	})
	t.Run("valid lock", func(t *testing.T) {
		paths := duplicateTestPaths(t)
		profilePath, err := ProfilePath(paths, "default.toml")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML(nil)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.ProfilesLock, []byte("default.toml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadProfileLock(paths)
		if err != nil || got != "default.toml" {
			t.Fatalf("ReadProfileLock = %q,%v", got, err)
		}
	})
}

func TestListProfilesReadOnlyEmpty(t *testing.T) {
	paths := duplicateTestPaths(t)
	filenames, def, current, err := ListProfilesWithOptions(paths, true)
	if err != nil {
		t.Fatalf("read-only list on empty profiles: %v", err)
	}
	if len(filenames) != 0 || def != "" || current != "" {
		t.Fatalf("empty list = %v default=%q current=%q", filenames, def, current)
	}
	// No profiles at all: generations for a missing profile is a typed
	// profile_not_found, not a synthesized empty list.
	_, _, err = ListProfileGenerations(paths, "ghost")
	assertAppErrorCode(t, err, "profile_not_found")
}
