package toml

import (
	"reflect"
	"strings"
	"testing"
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
