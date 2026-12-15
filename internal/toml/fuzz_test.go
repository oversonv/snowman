package toml

import (
	"reflect"
	"strings"
	"testing"
)

// FuzzTomlParse (QUAL-12): fuzz tests existed for deb/apt/settings/version
// but not for this hand-rolled parser, which is the shared choke point for
// every TOML surface: user hand-edited settings/profile files
// (settingsformat.ParseSettingsTOML/ParseProfileTOML) and store
// package.toml (store.ParsePackageTOML, fed from deb-conversion output).
// Its recursive-descent value parser is therefore the highest-risk surface
// to fuzz directly; the settingsformat layer adds type assertions on top
// and is fuzzed separately in internal/settingsformat.
//
// Oracle: no-panic is the standard parser fuzz oracle, and there is no
// generic TOML serializer here (Quote/QuoteArray cover strings only), so a
// parse->encode->parse invariant cannot be stated for raw values without
// writing a serializer. Two provable invariants are asserted instead:
// Parse is deterministic (same input -> same success and DeepEqual
// document), and success/error is consistent with a non-nil/nil document.
// In particular no depth invariant on the result is claimed: dotted keys
// and [a.b] headers build nested tables iteratively via descendTable,
// outside the SEC-03 value-nesting limit, so result depth is unbounded
// by design while value recursion is bounded (pinned at 99/100/101 below).
func FuzzTomlParse(f *testing.F) {
	// Real-fixture seeds (inline copies of shapes used by the repo tests).
	f.Add("# Termux main APT repository.\n" +
		"channels = [\n" +
		"  { name = \"termux\", url = \"https://packages-cf.termux.dev/apt/termux-main\", distribution = \"stable\", component = \"main\" },\n" +
		"]\n\n" +
		"enabled = []\n")
	f.Add("[[channels]]\nname = \"termux\"\nurl = \"https://packages-cf.termux.dev/apt/termux-main\"\ndistribution = \"stable\"\ncomponent = \"main\"\n\nenabled = []\n")
	f.Add("[profile]\nenabled = [\"demo#1.0\"]\n")
	f.Add("profile.enabled = [\"demo#1.0\"]\n")
	f.Add("[package]\nname = \"demo\"\nversion = \"1.0-1\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = [\"libc\"]\nentrypoints = [\"bin/demo\"]\n")
	// INT-13 syntax: dotted keys, nested headers, subtable of array-of-tables.
	f.Add("inline = { c.d = 2 }\n[a.b]\nx = 1\n")
	f.Add("[[arr]]\nname = \"one\"\n[arr.meta]\nrank = 1\n[[arr]]\nname = \"two\"\n")
	// INT-13 datetimes and other bare values.
	f.Add("stamp = 1979-05-27T07:32:00Z\nday = 1979-05-27\ntime = 07:32:00\n")
	f.Add("a = true\nb = 0x10\nc = 1_000\nd = 3.5\ne = 'literal\\n'\n")
	f.Add("s = \"esc\\u0041\\t\\\"\"\n")
	// SEC-03 boundary: 100 nested containers parse, 101 are rejected.
	for _, depth := range []int{99, 100, 101} {
		f.Add("x = " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + "\n")
		f.Add("x = " + strings.Repeat("{a=", depth) + "1" + strings.Repeat("}", depth) + "\n")
	}
	f.Add("x = " + strings.Repeat("[{a=", 50) + "1" + strings.Repeat("}]", 50) + "\n")
	// Malformed / truncated variants.
	f.Add("values = [\"unterminated\n")
	f.Add("x = \"\"\"hi\nthere\"\"\"\n") // documented multiline limitation: error, not panic
	f.Add("[package\n")
	f.Add("a = 1\na.b = 2\n")
	f.Add("enabled = []\nenabled = []\n")
	f.Add("garbage")
	f.Add("")

	f.Fuzz(func(t *testing.T, raw string) {
		doc, err := Parse(raw)
		if err != nil && doc != nil {
			t.Fatalf("Parse(%q) returned doc %v with error %v", raw, doc, err)
		}
		if err == nil && doc == nil {
			t.Fatalf("Parse(%q) returned nil doc with nil error", raw)
		}
		docAgain, errAgain := Parse(raw)
		if (err == nil) != (errAgain == nil) {
			t.Fatalf("Parse(%q) non-deterministic: err=%v then err=%v", raw, err, errAgain)
		}
		if err == nil && !reflect.DeepEqual(doc, docAgain) {
			t.Fatalf("Parse(%q) non-deterministic:\nfirst  %#v\nsecond %#v", raw, doc, docAgain)
		}
	})
}
