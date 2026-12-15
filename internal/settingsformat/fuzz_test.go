package settingsformat

import (
	"reflect"
	"strings"
	"testing"
)

// QUAL-12: keep the existing settings target name (no corpus on disk to
// orphan) and upgrade it beyond no-panic. EncodeSettingsTOML exists, and
// ParseSettingsTOML->EncodeSettingsTOML->ParseSettingsTOML stability is
// provable at this layer: Parse does not normalize (no dedup, no legacy
// spec migration, no env/tilde expansion — that is NormalizeSettings at
// load/commit time), unknown keys are dropped by the encoder so the
// reparse is a fixed point, and the missing-channels default inserted by
// Parse is written explicitly by the encoder and reparsed identically.
// Only relevant fields are compared (the struct's non-file fields are
// zero on both parses). Profile gets the same treatment below.
func FuzzParseSettingsTOMLNoPanic(f *testing.F) {
	f.Add("channels = []\nenabled = []\n")
	f.Add("[[channels]]\nname = \"termux\"\nurl = \"https://example.invalid/repo\"\n")
	f.Add("enabled = true")
	f.Add("# Termux main APT repository.\n" +
		"channels = [\n" +
		"  { name = \"termux\", url = \"https://packages-cf.termux.dev/apt/termux-main\", distribution = \"stable\", component = \"main\" },\n" +
		"]\n\n" +
		"enabled = []\n")
	f.Add("channels = [{ name = \"m\", url = \"https://example.invalid/r\", distribution = 123 }]\n")
	f.Add("channels = []\n[telemetry]\nendpoint = \"https://example.invalid\"\n")
	f.Add("enabled = [\"demo#1.0\", \"demo==1.0\"]\n")
	f.Add("x = " + strings.Repeat("[", 101) + strings.Repeat("]", 101) + "\n")
	f.Add("garbage")

	f.Fuzz(func(t *testing.T, raw string) {
		settings, err := ParseSettingsTOML(raw)
		if err != nil {
			return
		}
		reparsed, err := ParseSettingsTOML(EncodeSettingsTOML(settings))
		if err != nil {
			t.Fatalf("encoded settings do not reparse: %v\ninput: %q\nencoded: %q", err, raw, EncodeSettingsTOML(settings))
		}
		if !reflect.DeepEqual(reparsed.Channels, settings.Channels) || !reflect.DeepEqual(reparsed.Enabled, settings.Enabled) {
			t.Fatalf("settings round-trip mismatch\ninput:    %q\nfirst:    %#v\nreparsed: %#v", raw, settings, reparsed)
		}
	})
}

// FuzzParseProfileTOMLNoPanic (QUAL-12): profile files are user-supplied
// like settings; the same encode->reparse fixed-point invariant holds
// (unknown keys dropped by EncodeProfileTOML, no normalization in Parse).
func FuzzParseProfileTOMLNoPanic(f *testing.F) {
	f.Add("[profile]\nenabled = []\n")
	f.Add("[profile]\nenabled = [\"demo#1.0\"]\n")
	f.Add("profile.enabled = [\"demo#1.0\"]\n")
	f.Add("[profile]\nenabled = \"demo\"\n")
	f.Add("future = 1\n[profile]\nenabled = []\n")
	f.Add("[profile\n")
	f.Add("garbage")

	f.Fuzz(func(t *testing.T, raw string) {
		enabled, err := ParseProfileTOML(raw)
		if err != nil {
			return
		}
		reparsed, err := ParseProfileTOML(EncodeProfileTOML(enabled))
		if err != nil {
			t.Fatalf("encoded profile does not reparse: %v\ninput: %q", err, raw)
		}
		if !reflect.DeepEqual(reparsed, enabled) {
			t.Fatalf("profile round-trip mismatch\ninput: %q\nfirst: %#v\nreparsed: %#v", raw, enabled, reparsed)
		}
	})
}
