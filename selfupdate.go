package snowman

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/platform"
)

const snowmanRepo = "oversonv/snowman"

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
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", appError("io_error", "latest release request failed: "+err.Error())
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
	return payload.TagName, nil
}

func downloadBytes(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, appError("io_error", err.Error())
	}
	req.Header.Set("User-Agent", "snowman-self-update")
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, appError("io_error", "download failed: "+err.Error())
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

func runSelfUpdate(checkOnly bool, dryRun bool) (selfUpdateReport, error) {
	metadata, err := loadMetadata()
	if err != nil {
		return selfUpdateReport{}, err
	}
	report := selfUpdateReport{Current: metadata.Version, CheckedOnly: checkOnly || dryRun}
	ctx := currentCLIContext()
	tag, err := fetchLatestReleaseTag(ctx)
	if err != nil {
		return report, err
	}
	report.Latest = strings.TrimPrefix(tag, "v")
	report.UpdateAvail = report.Latest != metadata.Version
	asset, err := selfUpdateAssetName()
	if err != nil {
		return report, err
	}
	report.Asset = asset
	if checkOnly || dryRun || !report.UpdateAvail {
		return report, nil
	}
	base := "https://github.com/" + snowmanRepo + "/releases/download/" + tag + "/"
	binary, err := downloadBytes(ctx, base+asset, 64<<20)
	if err != nil {
		return report, err
	}
	sums, err := downloadBytes(ctx, base+"SHA256SUMS", 1<<20)
	if err != nil {
		return report, err
	}
	want, err := expectedChecksum(sums, asset)
	if err != nil {
		return report, err
	}
	sum := sha256.Sum256(binary)
	if hex.EncodeToString(sum[:]) != want {
		return report, appError("io_error", "snowman checksum mismatch")
	}
	exe, err := os.Executable()
	if err != nil {
		return report, appError("io_error", err.Error())
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	tmp, err := os.CreateTemp(filepath.Dir(exe), ".snowman-update-*")
	if err != nil {
		return report, appError("io_error", err.Error())
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(binary); err != nil {
		tmp.Close()
		return report, appError("io_error", err.Error())
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return report, appError("io_error", err.Error())
	}
	if err := tmp.Close(); err != nil {
		return report, appError("io_error", err.Error())
	}
	if err := os.Rename(tmpName, exe); err != nil {
		return report, appError("io_error", "cannot replace "+exe+": "+err.Error())
	}
	report.InstalledPath = exe
	return report, nil
}
