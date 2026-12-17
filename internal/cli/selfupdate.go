package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/version"
)

const snowmanRepo = "oversonv/snowman"

// selfUpdateAPIBaseURL is the GitHub API base for the latest-release
// lookup. SG2 resolution: a package-level var is the minimal test seam
// (httptest servers) for fetchLatestReleaseTag, which previously hardcoded
// the URL; the production default is byte-identical to the old literal.
var selfUpdateAPIBaseURL = "https://api.github.com"

// releaseTagPattern matches tags published by release.yml (vX.Y.Z with an
// optional -prerelease/+build suffix). It excludes '/', '?', '%', etc., so a
// tag_name from the network can never alter the download path.
var releaseTagPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+([-+][0-9A-Za-z.-]+)?$`)

func validateReleaseTag(tag string) error {
	if !releaseTagPattern.MatchString(tag) {
		return appError("invalid_json", "The latest release tag was not in the expected format")
	}
	return nil
}

// githubRedirectPolicy pins self-update redirects to https on GitHub hosts.
// Release asset downloads legitimately redirect github.com ->
// objects.githubusercontent.com, so an allowlist (not same-host pinning) is
// used; scheme must stay https (no downgrade) and userinfo is rejected.
func githubRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("%w: stopped after 10 redirects", errRedirectRejected)
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("%w: self-update redirect to non-https URL was rejected", errRedirectRejected)
	}
	if req.URL.User != nil {
		return fmt.Errorf("%w: self-update redirect with userinfo was rejected", errRedirectRejected)
	}
	switch strings.ToLower(req.URL.Hostname()) {
	// release-assets.githubusercontent.com: GitHub's current
	// release-asset CDN host (live stress test showed asset downloads
	// redirecting there; without it self-update always failed).
	case "github.com", "api.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return nil
	default:
		return fmt.Errorf("%w: self-update redirect to untrusted host %q was rejected", errRedirectRejected, req.URL.Host)
	}
}

func selfUpdateClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: githubRedirectPolicy}
}

// safeHTTPErrorText renders the underlying cause without the request
// URL: *url.Error embeds the full URL, and GitHub asset URLs carry a
// signed query (JWT) that must not leak into terminal output/logs.
func safeHTTPErrorText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err.Error()
	}
	return err.Error()
}

// isUpdateAvailable reports whether latest is strictly newer than current.
// INT-15 (bonus, same function): parsed comparison instead of string
// inequality, so a locally newer binary is not "updated" (downgraded) forever.
func isUpdateAvailable(latest, current string) bool {
	cmp, err := version.Compare(latest, current)
	return err == nil && cmp > 0
}

type selfUpdateReport struct {
	Current       string `json:"current"`
	Latest        string `json:"latest,omitempty"`
	UpdateAvail   bool   `json:"update_available"`
	CheckedOnly   bool   `json:"checked_only"`
	Asset         string `json:"asset,omitempty"`
	InstalledPath string `json:"installed_path,omitempty"`
}

func selfUpdateAssetName() (string, error) {
	switch {
	case platform.GOOS == "android" && platform.GOARCH == "arm64":
		return "snowman-android-arm64", nil
	case platform.GOOS == "linux" && platform.GOARCH == "amd64":
		return "snowman-linux-amd64", nil
	case platform.GOOS == "linux" && platform.GOARCH == "arm64":
		return "snowman-linux-arm64", nil
	default:
		return "", appError("unsupported_platform", fmt.Sprintf("%s/%s isn't published. Supported: linux/amd64, linux/arm64, android/arm64", platform.GOOS, platform.GOARCH))
	}
}

func fetchLatestReleaseTag(ctx context.Context) (string, error) {
	return fetchLatestReleaseTagFrom(ctx, selfUpdateAPIBaseURL)
}

// fetchLatestReleaseTagFrom is fetchLatestReleaseTag with the API base
// passed in explicitly. runSelfUpdateUI captures selfUpdateAPIBaseURL on
// its own goroutine BEFORE SpinnerCtx launches the check closure on a
// work goroutine: on ctx cancel SpinnerCtx returns while that goroutine
// may still be running (abandonment, C-7/M-1), so the abandoned work
// must never read the package-level seam var — the test that stubs it
// restores it as soon as the cancelled call returns, which raced with
// the abandoned read (CI run 49640959467). The captured value needs no
// synchronization: the caller goroutine reads it before creating the
// work goroutine (closure capture), and the caller's return is
// happens-after that read for any caller synchronizing on it.
func fetchLatestReleaseTagFrom(ctx context.Context, apiBaseURL string) (string, error) {
	latestURL := strings.TrimSuffix(apiBaseURL, "/") + "/repos/" + snowmanRepo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return "", appError("io_error", requestBuildErrorDetail(latestURL))
	}
	req.Header.Set("User-Agent", "snowman-self-update")
	client := selfUpdateClient(30 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return "", classifiedTransportError(err, requestHost(latestURL), phaseTransport)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", httpStatusErrorFromHost(resp.StatusCode, "api.github.com")
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", appError("invalid_json", "Could not read the latest-release info from api.github.com")
	}
	if strings.TrimSpace(payload.TagName) == "" {
		return "", appError("invalid_json", "Could not read the latest-release info from api.github.com")
	}
	if err := validateReleaseTag(payload.TagName); err != nil {
		return "", err
	}
	return payload.TagName, nil
}

func downloadBytes(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, appError("io_error", requestBuildErrorDetail(rawURL))
	}
	req.Header.Set("User-Agent", "snowman-self-update")
	client := selfUpdateClient(5 * time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return nil, classifiedTransportError(err, requestHost(rawURL), phaseTransport)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError(resp.StatusCode, rawURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, classifiedTransportError(err, requestHost(rawURL), phaseBodyRead)
	}
	if int64(len(data)) > limit {
		detail := hostClause("Download of %s exceeded the size limit", "Download exceeded the size limit", assetBasename(rawURL))
		return nil, appError("io_error", detail)
	}
	return data, nil
}

func expectedChecksum(sums []byte, asset string) (string, error) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == asset {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", appError("checksum_mismatch", "SHA256SUMS has no entry for "+asset)
}

// verifyBinaryChecksum is the install-step integrity gate (SG5 seam: the
// mismatch branch was previously inline in runSelfUpdateUI's closure with
// no testable surface). A missing SHA256SUMS entry surfaces from
// expectedChecksum as checksum_mismatch; a digest mismatch names only the
// asset.
func verifyBinaryChecksum(sums, binary []byte, asset string) error {
	want, err := expectedChecksum(sums, asset)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(binary)
	if hex.EncodeToString(sum[:]) != want {
		return appError("checksum_mismatch", "Checksum mismatch for "+asset)
	}
	return nil
}

func runSelfUpdate(ctx context.Context, checkOnly bool, dryRun bool) (selfUpdateReport, error) {
	return runSelfUpdateUI(ctx, checkOnly, dryRun, nil)
}

// runSelfUpdateUI is runSelfUpdate with the unified installer UI (see
// installer_ui.go; same primitives/wording as install.sh). A nil ui
// keeps the silent behavior used by tests and JSON output.
func runSelfUpdateUI(ctx context.Context, checkOnly bool, dryRun bool, ui *installerUI) (selfUpdateReport, error) {
	metadata, err := loadMetadata()
	if err != nil {
		return selfUpdateReport{}, err
	}
	report := selfUpdateReport{Current: metadata.Version, CheckedOnly: checkOnly || dryRun}
	// M-1 (PERF-E police): the check closure writes LOCAL captures
	// only; report fields are assigned on this goroutine solely after
	// the spinner/check returns nil (errCh happened-before). On any
	// error — including SpinnerCtx abandonment, where the work
	// goroutine may still be running — report keeps only the pre-work
	// snapshot (Current/CheckedOnly) and no capture is read. Dispatch
	// discards report on error (cli_dispatch.go), so nothing is lost.
	var tag, assetName, latest string
	var updateAvail bool
	// Captured here (see fetchLatestReleaseTagFrom): the check closure
	// runs on SpinnerCtx's work goroutine and may be abandoned there.
	apiBaseURL := selfUpdateAPIBaseURL
	check := func() error {
		// Platform check BEFORE any network fetch (D6): an offline
		// unsupported box must report unsupported_platform, not a DNS
		// error. (SG4: platform.GOOS/GOARCH are consts, so this order is
		// verified by code-read + selfUpdateAssetName's own test.)
		asset, err := selfUpdateAssetName()
		if err != nil {
			return err
		}
		assetName = asset
		fetchedTag, err := fetchLatestReleaseTagFrom(ctx, apiBaseURL)
		if err != nil {
			return err
		}
		if err := validateReleaseTag(fetchedTag); err != nil {
			return err
		}
		tag = fetchedTag
		latest = strings.TrimPrefix(tag, "v")
		updateAvail = isUpdateAvailable(latest, metadata.Version)
		return nil
	}
	assignCheckResults := func() {
		report.Asset = assetName
		report.Latest = latest
		report.UpdateAvail = updateAvail
	}
	if ui != nil {
		if err := ui.SpinnerCtx(ctx, "Checking your linux", "", check); err != nil {
			return report, err
		}
		assignCheckResults()
		ui.PrintVersionLine(report.Latest)
	} else if err := check(); err != nil {
		return report, err
	} else {
		assignCheckResults()
	}
	asset := report.Asset
	if checkOnly || dryRun {
		return report, nil
	}
	// A plain (non-check) run always ensures the latest release is
	// installed — downloading and installing even when current ==
	// latest — so the update flow matches install.sh/demo exactly
	// (Checking → Version → Downloading → Installing → Catalogs →
	// ready) instead of short-circuiting to "already up to date".
	// --check remains the download-free probe.
	base := "https://github.com/" + snowmanRepo + "/releases/download/" + url.PathEscape(tag) + "/"
	var binary, sums []byte
	var installedPath string
	download := func() error {
		var err error
		binary, err = downloadBytes(ctx, base+asset, 64<<20)
		if err != nil {
			return err
		}
		sums, err = downloadBytes(ctx, base+"SHA256SUMS", 1<<20)
		return err
	}
	install := func() error {
		if err := verifyBinaryChecksum(sums, binary, asset); err != nil {
			return err
		}
		var err error
		installedPath, err = writeUpdatedBinary(binary)
		return err
	}
	if ui != nil {
		// M-1: download/install closures write only locals
		// (binary/sums/installedPath); report is never written by them
		// and InstalledPath is assigned below only after the install
		// spinner succeeds — so returning report on error never reads
		// state an abandoned goroutine may still write.
		if err := ui.SpinnerCtx(ctx, "Downloading Snowman", "", download); err != nil {
			return report, err
		}
		if err := ui.ShimmerCtx(ctx, "Installing ", "Snowman", install); err != nil {
			return report, err
		}
		report.InstalledPath = installedPath
		// Demo-parity final step (main.py: "Preparation of Snowman
		// catalogs"): the single catalog mechanism also runs here on
		// update, then the freshly installed binary must actually run.
		verify := func() error {
			home, err := platform.FetchHome()
			if err != nil {
				return appError("io_error", err.Error())
			}
			if _, err := platform.EnsureCatalogs(platform.PrepareWritablePaths(platform.PathsForHome(home))); err != nil {
				return appError("io_error", err.Error())
			}
			if _, err := exec.CommandContext(ctx, installedPath, "--version").Output(); err != nil {
				return appError("io_error", "installed binary verification failed: "+safeHTTPErrorText(err))
			}
			return nil
		}
		// verify writes no shared captures (it only reads the
		// main-goroutine-assigned installedPath), so this error return
		// is likewise abandonment-safe (M-1).
		if err := ui.SpinnerCtx(ctx, "Preparation of Snowman catalogs", "Catalogs Snowman are built", verify); err != nil {
			return report, err
		}
	} else {
		if err := download(); err != nil {
			return report, err
		}
		if err := install(); err != nil {
			return report, err
		}
	}
	report.InstalledPath = installedPath
	return report, nil
}

// writeUpdatedBinary atomically replaces the running executable with
// the downloaded binary (temp file in the same directory + rename).
func writeUpdatedBinary(binary []byte) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", appError("io_error", err.Error())
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	tmp, err := os.CreateTemp(filepath.Dir(exe), ".snowman-update-*")
	if err != nil {
		return "", appError("io_error", err.Error())
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(binary); err != nil {
		tmp.Close()
		return "", appError("io_error", err.Error())
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return "", appError("io_error", err.Error())
	}
	if err := tmp.Close(); err != nil {
		return "", appError("io_error", err.Error())
	}
	if err := os.Rename(tmpName, exe); err != nil {
		return "", appError("io_error", "cannot replace "+exe+": "+err.Error())
	}
	return exe, nil
}
