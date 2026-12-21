package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/platform"
)

const (
	spkgKeyURL         = "https://oversonv.github.io/snowpkg/snowpkg.gpg"
	spkgKeyFingerprint = "BCBFDF00E192073D0B5E640076A4DEFDF813BE35"
	spkgKeyMaxBytes    = 1024 * 1024
)

func spkgKeyringPath(home, prefix, goos string) (string, error) {
	if goos == "android" {
		if !filepath.IsAbs(prefix) {
			return "", fmt.Errorf("PREFIX must be an absolute Bionic prefix on Android")
		}
		return filepath.Join(prefix, "share", "snowman", "snowpkg.gpg"), nil
	}
	return filepath.Join(home, ".local", "share", "snowman", "snowpkg.gpg"), nil
}

func runSpkgKeyCommand(ctx context.Context, path string) int {
	gpg, err := resolveGPGBinary()
	if err != nil {
		return reportError(ctx, appError("io_error", err.Error()))
	}
	valid, err := spkgKeyringValid(ctx, path, gpg)
	if err != nil {
		return reportError(ctx, appError("io_error", err.Error()))
	}

	ui := newInstallerUI(os.Stdout)
	ui.Begin()
	defer ui.End()
	if valid {
		err = ui.SpinnerCtx(ctx, "Checking Snowpkg keyring", "Snowpkg keyring is valid", func() error {
			return nil
		})
	} else {
		err = ui.SpinnerCtx(ctx, "Restoring Snowpkg keyring", "Snowpkg keyring restored", func() error {
			return restoreSpkgKeyring(ctx, path, gpg)
		})
	}
	if err != nil {
		return reportError(ctx, appError("io_error", err.Error()))
	}
	return 0
}

func restoreSpkgKeyring(ctx context.Context, path, gpg string) error {
	data, err := downloadSpkgKeyring(ctx)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp("", "snowman-spkg-key-")
	if err != nil {
		return fmt.Errorf("create keyring validation file: %w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write keyring validation file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close keyring validation file: %w", err)
	}
	valid, err := spkgKeyringValid(ctx, tempPath, gpg)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("downloaded Snowpkg keyring does not match the trusted fingerprint")
	}
	if err := platform.AtomicWriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("install Snowpkg keyring: %w", err)
	}
	return nil
}

func downloadSpkgKeyring(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spkgKeyURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create Snowpkg keyring request: %w", err)
	}
	req.Header.Set("User-Agent", "Snowman")
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download Snowpkg keyring: %w", err)
	}
	defer response.Body.Close()
	if response.Request == nil || response.Request.URL.Scheme != "https" {
		return nil, fmt.Errorf("Snowpkg keyring download did not use HTTPS")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("download Snowpkg keyring: HTTP %s", response.Status)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, spkgKeyMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read Snowpkg keyring: %w", err)
	}
	if len(data) == 0 || len(data) > spkgKeyMaxBytes {
		return nil, fmt.Errorf("downloaded Snowpkg keyring is empty or too large")
	}
	return data, nil
}

func spkgKeyringValid(ctx context.Context, path, gpg string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect Snowpkg keyring: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > spkgKeyMaxBytes {
		return false, nil
	}
	home, err := os.MkdirTemp("", "snowman-gpg-")
	if err != nil {
		return false, fmt.Errorf("create GPG validation home: %w", err)
	}
	defer os.RemoveAll(home)

	var output bytes.Buffer
	verifyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(verifyCtx, gpg, "--batch", "--no-options", "--homedir", home, "--with-colons", "--show-keys", "--fingerprint", path)
	command.Stdout = &output
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		if verifyCtx.Err() != nil {
			return false, fmt.Errorf("GPG keyring verification: %w", verifyCtx.Err())
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return false, nil
		}
		return false, fmt.Errorf("run GPG to verify Snowpkg keyring: %w", err)
	}
	return hasPinnedPrimaryFingerprint(output.Bytes()), nil
}

func hasPinnedPrimaryFingerprint(output []byte) bool {
	primaryFingerprints := []string{}
	awaitingPrimaryFingerprint := false
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Split(line, ":")
		switch {
		case len(fields) > 0 && fields[0] == "pub":
			awaitingPrimaryFingerprint = true
		case len(fields) > 9 && fields[0] == "fpr" && awaitingPrimaryFingerprint:
			primaryFingerprints = append(primaryFingerprints, strings.ToUpper(fields[9]))
			awaitingPrimaryFingerprint = false
		}
	}
	return len(primaryFingerprints) == 1 && primaryFingerprints[0] == spkgKeyFingerprint
}

func resolveGPGBinary() (string, error) {
	candidates := []string{}
	if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
		candidates = append(candidates, filepath.Join(prefix, "bin", "gpg"))
	}
	candidates = append(candidates, "/usr/bin/gpg", "/bin/gpg")
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		return "", fmt.Errorf("gpg is required to verify the Snowpkg key fingerprint")
	}
	return gpg, nil
}

func spkgKeyringPathForHome(home string) (string, error) {
	return spkgKeyringPath(home, os.Getenv("PREFIX"), platform.GOOS)
}
