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

// releaseTagPattern matches tags published by release.yml (vX.Y.Z with an
// optional -prerelease/+build suffix). It excludes '/', '?', '%', etc., so a
// tag_name from the network can never alter the download path.
var releaseTagPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+([-+][0-9A-Za-z.-]+)?$`)

func validateReleaseTag(tag string) error {
	if !releaseTagPattern.MatchString(tag) {
		return appError("io_error", "latest release has unexpected tag format: "+tag)
	}
	return nil
}

// githubRedirectPolicy pins self-update redirects to https on GitHub hosts.
// Release asset downloads legitimately redirect github.com ->
// objects.githubusercontent.com, so an allowlist (not same-host pinning) is
// used; scheme must stay https (no downgrade) and userinfo is rejected.
func githubRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("self-update redirect to non-https URL was rejected")
	}
	if req.URL.User != nil {
		return fmt.Errorf("self-update redirect with userinfo was rejected")
	}
	switch strings.ToLower(req.URL.Hostname()) {
	// release-assets.githubusercontent.com: GitHub's current
	// release-asset CDN host (live stress test showed asset downloads
	// redirecting there; without it self-update always failed).
	case "github.com", "api.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return nil
	default:
		return fmt.Errorf("self-update redirect to untrusted host %q was rejected", req.URL.Host)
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
		return "", appError("unsupported_platform", fmt.Sprintf("no snowman release asset for %s/%s", platform.GOOS, platform.GOARCH))
	}
}

func fetchLatestReleaseTag(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+snowmanRepo+"/releases/latest", nil)
	if err != nil {
		return "", appError("io_error", err.Error())
	}
	req.Header.Set("User-Agent", "snowman-self-update")
	client := selfUpdateClient(30 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return "", appError("io_error", "latest release request failed: "+safeHTTPErrorText(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", appError("io_error", fmt.Sprintf("latest release request failed with status %s", resp.Status))
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", appError("io_error", "cannot parse latest release response: "+err.Error())
	}
	if strings.TrimSpace(payload.TagName) == "" {
		return "", appError("io_error", "latest release response has no tag_name")
	}
	if err := validateReleaseTag(payload.TagName); err != nil {
		return "", err
	}
	return payload.TagName, nil
}

func downloadBytes(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, appError("io_error", err.Error())
	}
	req.Header.Set("User-Agent", "snowman-self-update")
	client := selfUpdateClient(5 * time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return nil, appError("io_error", "download failed: "+safeHTTPErrorText(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, appError("io_error", fmt.Sprintf("download failed with status %s", resp.Status))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, appError("io_error", err.Error())
	}
	if int64(len(data)) > limit {
		return nil, appError("io_error", "download exceeds size limit")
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
	return "", appError("io_error", "SHA256SUMS has no entry for "+asset)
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
	var tag string
	check := func() error {
		var err error
		tag, err = fetchLatestReleaseTag(ctx)
		if err != nil {
			return err
		}
		if err := validateReleaseTag(tag); err != nil {
			return err
		}
		report.Latest = strings.TrimPrefix(tag, "v")
		report.UpdateAvail = isUpdateAvailable(report.Latest, metadata.Version)
		asset, err := selfUpdateAssetName()
		if err != nil {
			return err
		}
		report.Asset = asset
		return nil
	}
	if ui != nil {
		if err := ui.Spinner("Checking your linux", "", check); err != nil {
			return report, err
		}
		ui.PrintVersionLine(report.Latest)
	} else if err := check(); err != nil {
		return report, err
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
		want, err := expectedChecksum(sums, asset)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(binary)
		if hex.EncodeToString(sum[:]) != want {
			return appError("io_error", "snowman checksum mismatch")
		}
		installedPath, err = writeUpdatedBinary(binary)
		return err
	}
	if ui != nil {
		if err := ui.Spinner("Downloading Snowman", "", download); err != nil {
			return report, err
		}
		if err := ui.Shimmer("Installing ", "Snowman", install); err != nil {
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
		if err := ui.Spinner("Preparation of Snowman catalogs", "Catalogs Snowman are built", verify); err != nil {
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
