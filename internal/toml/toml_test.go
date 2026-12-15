package toml

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseSnowmanTOMLForms(t *testing.T) {
	input := `# settings using an array of inline tables
channels = [
  { name = "main", url = "https://example.invalid/repo", keyring = "keys/#repo" },
]
enabled = ["demo#1.0.0", "tool#2.0.0"]

[profile]
ignored = true
`
	doc, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	channels, ok := doc["channels"].([]any)
	if !ok || len(channels) != 1 {
		t.Fatalf("channels = %#v", doc["channels"])
	}
	channel, ok := channels[0].(map[string]any)
	if !ok || channel["name"] != "main" || channel["keyring"] != "keys/#repo" {
		t.Fatalf("channel = %#v", channels[0])
	}
	if got := doc["enabled"]; !reflect.DeepEqual(got, []any{"demo#1.0.0", "tool#2.0.0"}) {
		t.Fatalf("enabled = %#v", got)
	}
	if profile, ok := doc["profile"].(map[string]any); !ok || profile["ignored"] != true {
		t.Fatalf("profile table = %#v", doc["profile"])
	}
}

func TestParseArrayOfTablesAndLegacyRootSettings(t *testing.T) {
	input := `[[channels]]
name = "termux"
url = "https://packages.example/repo"
distribution = "stable"
component = "main"
keyring = "/usr/share/keyring"

enabled = []
`
	doc, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	channels, ok := doc["channels"].([]any)
	if !ok || len(channels) != 1 {
		t.Fatalf("channels = %#v", doc["channels"])
	}
	channel := channels[0].(map[string]any)
	if channel["name"] != "termux" || channel["keyring"] != "/usr/share/keyring" {
		t.Fatalf("channel = %#v", channel)
	}
	if got := doc["enabled"]; !reflect.DeepEqual(got, []any{}) {
		t.Fatalf("enabled = %#v", got)
	}
}

func TestParseBasicStringEscapesAndMultilineArrays(t *testing.T) {
	doc, err := Parse("[package]\nname = \"snow\\u006dan\"\ndependencies = [\n  \"first\", # comment\n  'second',\n]\n")
	if err != nil {
		t.Fatal(err)
	}
	packageDoc := doc["package"].(map[string]any)
	if packageDoc["name"] != "snowman" {
		t.Fatalf("name = %#v", packageDoc["name"])
	}
	if got := packageDoc["dependencies"]; !reflect.DeepEqual(got, []any{"first", "second"}) {
		t.Fatalf("dependencies = %#v", got)
	}
}

func TestQuoteArrayRoundTrip(t *testing.T) {
	want := []string{"plain", "quote\"slash\\", "line\nbreak", "tab\tvalue", "snowman ☃"}
	got, err := parseValue(QuoteArray(want))
	if err != nil {
		t.Fatal(err)
	}
	values := make([]string, 0, len(want))
	for _, value := range got.([]any) {
		values = append(values, value.(string))
	}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("round trip = %#v, want %#v", values, want)
	}
}

func nestedArrayValue(depth int) string {
	return "x = " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + "\n"
}

func nestedInlineTableValue(depth int) string {
	return "x = " + strings.Repeat("{a=", depth) + "1" + strings.Repeat("}", depth) + "\n"
}

func nestedMixedValue(depth int) string {
	// Each repetition nests one array and one inline table (depth +2).
	return "x = " + strings.Repeat("[{a=", depth) + "1" + strings.Repeat("}]", depth) + "\n"
}

// Regression test for SEC-03: deeply nested values must return a parse
// error instead of recursing until Go's fatal stack-overflow throw.
func TestParseRejectsExcessivelyNestedValues(t *testing.T) {
	cases := map[string]string{
		"array":        nestedArrayValue(maxNestingDepth + 50),
		"inline table": nestedInlineTableValue(maxNestingDepth + 50),
		"mixed":        nestedMixedValue(maxNestingDepth), // 2*maxNestingDepth levels
	}
	for name, input := range cases {
		if _, err := Parse(input); err == nil || !strings.Contains(err.Error(), "nesting exceeds") {
			t.Errorf("%s: Parse() error = %v, want nesting-depth error", name, err)
		}
	}
}

func TestParseAcceptsValuesAtNestingLimit(t *testing.T) {
	for name, input := range map[string]string{
		"array":        nestedArrayValue(maxNestingDepth),
		"inline table": nestedInlineTableValue(maxNestingDepth),
		"mixed":        nestedMixedValue(maxNestingDepth / 2),
	} {
		if _, err := Parse(input); err != nil {
			t.Errorf("%s at limit: Parse() unexpected error: %v", name, err)
		}
	}
}

func TestParseAcceptsLargeFlatArray(t *testing.T) {
	const count = 10000
	doc, err := Parse("x = [" + strings.Repeat("1,", count-1) + "1]\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := doc["x"].([]any); len(got) != count {
		t.Fatalf("flat array len = %d, want %d", len(got), count)
	}
}

func TestParseRejectsDuplicateAndInvalidFields(t *testing.T) {
	cases := []string{
		"enabled = []\nenabled = []\n",
		"[package]\nname = \"demo\"\nname = \"again\"\n",
		"channels = []\n[[channels]]\nname = \"repo\"\nurl = \"https://example.invalid\"\n",
		"[package]\nname = \"demo\\x41\"\n",
		"values = [\"unterminated\n",
	}
	for _, input := range cases {
		if _, err := Parse(input); err == nil {
			t.Errorf("Parse(%q) unexpectedly succeeded", input)
		}
	}
}

func TestParseDottedKeysAndNestedHeaders(t *testing.T) {
	doc, err := Parse("profile.enabled = [\"demo#1.0\"]\ninline = { c.d = 2 }\n[a.b]\nx = 1\n")
	if err != nil {
		t.Fatal(err)
	}
	profile, ok := doc["profile"].(map[string]any)
	if !ok || !reflect.DeepEqual(profile["enabled"], []any{"demo#1.0"}) {
		t.Fatalf("dotted profile = %#v", doc["profile"])
	}
	b, ok := doc["a"].(map[string]any)["b"].(map[string]any)
	if !ok || b["x"] != int64(1) {
		t.Fatalf("[a.b] table = %#v", doc["a"])
	}
	inline := doc["inline"].(map[string]any)
	if got, ok := inline["c"].(map[string]any)["d"]; !ok || got != int64(2) {
		t.Fatalf("dotted inline key = %#v", inline)
	}
}

func TestParseSubtableOfArrayOfTables(t *testing.T) {
	doc, err := Parse("[[arr]]\nname = \"one\"\n[arr.meta]\nrank = 1\n[[arr]]\nname = \"two\"\n")
	if err != nil {
		t.Fatal(err)
	}
	entries := doc["arr"].([]any)
	first := entries[0].(map[string]any)
	meta, ok := first["meta"].(map[string]any)
	if !ok || meta["rank"] != int64(1) {
		t.Fatalf("subtable of first array element = %#v", first)
	}
	if second := entries[1].(map[string]any); second["name"] != "two" {
		t.Fatalf("second array element = %#v", second)
	}
}

func TestParseRejectsDottedKeyConflicts(t *testing.T) {
	for _, input := range []string{
		"a = 1\na.b = 2\n",
		"a.b = 1\na.b = 2\n",
		"x = { a = 1, a.b = 2 }\n",
	} {
		if _, err := Parse(input); err == nil {
			t.Errorf("Parse(%q) unexpectedly succeeded", input)
		}
	}
}

func TestParseDatetimeBareValues(t *testing.T) {
	doc, err := Parse("stamp = 1979-05-27T07:32:00Z\nday = 1979-05-27\n")
	if err != nil {
		t.Fatal(err)
	}
	stamp, ok := doc["stamp"].(time.Time)
	if !ok || stamp.Year() != 1979 || stamp.Month() != time.May || stamp.Day() != 27 {
		t.Fatalf("datetime = %#v (%T)", doc["stamp"], doc["stamp"])
	}
	if _, ok := doc["day"].(time.Time); !ok {
		t.Fatalf("date = %#v (%T)", doc["day"], doc["day"])
	}
}

// Documented subset limitations (INT-13): quoted keys and multiline
// strings are rejected with an error naming the construct.
func TestParseRejectsDocumentedLimitations(t *testing.T) {
	if _, err := Parse("\"a b\" = 1\n"); err == nil || !strings.Contains(err.Error(), "unsupported quoted TOML key") {
		t.Errorf("quoted key error = %v, want unsupported-quoted-key error", err)
	}
	if _, err := Parse("x = \"\"\"hi\nthere\"\"\"\n"); err == nil {
		t.Error("multiline string unexpectedly succeeded")
	}
}
