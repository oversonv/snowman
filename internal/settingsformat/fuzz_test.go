package settingsformat

import "testing"

func FuzzParseSettingsTOMLNoPanic(f *testing.F) {
	f.Add("channels = []\nenabled = []\n")
	f.Add("[[channels]]\nname = \"termux\"\nurl = \"https://example.invalid/repo\"\n")
	f.Add("enabled = true")
	f.Fuzz(func(t *testing.T, raw string) {
		_, _ = ParseSettingsTOML(raw)
	})
}
