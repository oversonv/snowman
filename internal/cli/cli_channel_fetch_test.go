package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
)

func captureChannelFetch(t *testing.T, settings Settings, selector string, jsonOutput bool) (int, string, string) {
	t.Helper()
	var code int
	var stderr string
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		code, stderr = captureOutputFile(t, &os.Stderr, func() int {
			return dispatchChannelCommand(context.Background(), "channel fetch", []string{selector}, settings, AppPaths{}, "", "", "", jsonOutput)
		})
		return code
	})
	return code, stdout, stderr
}

func testFetchChannel(server *httptest.Server, name string) Channel {
	return Channel{
		Name: name, URL: server.URL + "/apt/termux-main",
		Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(),
		Keyring: aptTestKeyring,
	}
}

func TestChannelFetchContinuesAndReportsPerChannel(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	server := testAPTRepository(t, platform.DebianArchitecture(), nil)
	defer server.Close()
	var spkgRequests atomic.Int32
	spkgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		spkgRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer spkgServer.Close()
	missingKeyring := filepath.Join(t.TempDir(), "missing.gpg")
	settings := Settings{Channels: []Channel{
		testFetchChannel(server, "termux"),
		{Name: "spkg", URL: spkgServer.URL, Format: "spkg", Keyring: missingKeyring},
		testFetchChannel(server, "later"),
	}}

	code, stdout, stderr := captureChannelFetch(t, settings, "all", false)
	if code != 1 {
		t.Fatalf("fetch exit=%d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := spkgRequests.Load(); got != 0 {
		t.Fatalf("missing-keyring channel made %d network requests", got)
	}
	for _, want := range []string{
		"Channel: termux\n", "  URL: " + server.URL + "/apt/termux-main\n",
		"  Status: 200 OK\n", "  Type: application/vnd.debian.apt-repository\n",
		"  Packages: 0\n", "  Fetched in: ",
		"Channel: spkg\n", "  URL: " + spkgServer.URL + "\n",
		"Channel: later\n", "  Status: 200 OK\n",
		"Fetched: 2 succeeded, 1 failed\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("fetch stdout missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "Final URL:") == false {
		t.Errorf("fetch stdout missing final URL:\n%s", stdout)
	}
	if !strings.Contains(stderr, "Error: Repository signature verification failed.\n") ||
		!strings.Contains(stderr, "Cause: channel \"spkg\": repository keyring \""+missingKeyring+"\" is unavailable: stat ") ||
		!strings.Contains(stderr, "Correction: install the channel keyring") {
		t.Fatalf("missing-keyring error tree not channel-specific: %q", stderr)
	}
}

func TestChannelFetchJSONRetainsSuccessAndPerChannelError(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	server := testAPTRepository(t, platform.DebianArchitecture(), nil)
	defer server.Close()
	missingKeyring := filepath.Join(t.TempDir(), "missing.gpg")
	settings := Settings{Channels: []Channel{
		testFetchChannel(server, "termux"),
		{Name: "spkg", URL: "https://example.invalid/spkg", Format: "spkg", Keyring: missingKeyring},
	}}

	code, stdout, stderr := captureChannelFetch(t, settings, "all", true)
	if code != 1 {
		t.Fatalf("JSON fetch exit=%d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if stderr != "" {
		t.Fatalf("JSON fetch wrote errors to stderr: %q", stderr)
	}
	var results []struct {
		Channel Channel                `json:"channel"`
		Status  ChannelStatus          `json:"status"`
		Error   *channelFetchErrorJSON `json:"error"`
	}
	if err := json.Unmarshal([]byte(stdout), &results); err != nil {
		t.Fatalf("decode fetch JSON: %v\n%s", err, stdout)
	}
	if len(results) != 2 {
		t.Fatalf("JSON results length=%d, want 2: %#v", len(results), results)
	}
	if results[0].Channel.Name != "termux" || results[0].Error != nil || results[0].Status.Status != 200 {
		t.Fatalf("success entry lost existing fields: %+v", results[0])
	}
	errorResult := results[1].Error
	if results[1].Channel.Name != "spkg" || errorResult == nil ||
		errorResult.Code != "repository_signature" ||
		errorResult.Headline != "Repository signature verification failed." ||
		!strings.Contains(errorResult.Detail, `channel "spkg"`) ||
		!strings.Contains(errorResult.Detail, missingKeyring) {
		t.Fatalf("failed channel JSON result = %+v", results[1])
	}
}

func TestChannelFetchSingleTargetHasNoSummary(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	server := testAPTRepository(t, platform.DebianArchitecture(), nil)
	defer server.Close()
	code, stdout, stderr := captureChannelFetch(t, Settings{Channels: []Channel{testFetchChannel(server, "termux")}}, "termux", false)
	if code != 0 || stderr != "" {
		t.Fatalf("single fetch exit=%d stderr=%q", code, stderr)
	}
	if !strings.HasPrefix(stdout, "Channel: termux\n  URL: ") ||
		!strings.Contains(stdout, "\n  Status: 200 OK\n") ||
		strings.Contains(stdout, "Fetched:") {
		t.Fatalf("single fetch output format mismatch: %q", stdout)
	}
}
