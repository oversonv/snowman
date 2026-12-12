package toml

import (
	"reflect"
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
