package spkg

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

func ChannelKeyringPath(channel domain.Channel) string {
	envSuffix := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 32
		}
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, channel.Name)
	path := strings.TrimSpace(os.Getenv("SNOWMAN_KEYRING_" + envSuffix))
	if path == "" && strings.EqualFold(strings.TrimSpace(channel.Name), "spkg") {
		// Legacy env name: users who set SNOWMAN_KEYRING_SNOWPKG for the
		// old default channel keep it working for the renamed "spkg"
		// channel (SNOWMAN_KEYRING_SPKG, when set, wins).
		path = strings.TrimSpace(os.Getenv("SNOWMAN_KEYRING_SNOWPKG"))
	}
	if path == "" {
		path = strings.TrimSpace(channel.Keyring)
	}
	path = os.ExpandEnv(path)
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	return path
}

func trustedKeyringsForChannel(channel domain.Channel) ([]string, error) {
	path := ChannelKeyringPath(channel)
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("repository keyring path must be absolute: %s", path)
	}
	return collectTrustedKeyrings([]string{path})
}

func collectTrustedKeyrings(patterns []string) ([]string, error) {
	keyrings := []string{}
	seen := map[string]bool{}
	for _, candidate := range patterns {
		matches := []string{}
		info, statErr := os.Stat(candidate)
		if statErr == nil && info.IsDir() {
			var globErr error
			matches, globErr = filepath.Glob(filepath.Join(candidate, "*.gpg"))
			if globErr != nil {
				return nil, fmt.Errorf("invalid keyring directory %q: %w", candidate, globErr)
			}
		} else if statErr == nil && info.Mode().IsRegular() {
			matches = []string{candidate}
		} else if statErr != nil {
			return nil, fmt.Errorf("repository keyring %q is unavailable: %w", candidate, statErr)
		}
		for _, match := range matches {
			resolved, err := filepath.Abs(match)
			if err != nil || seen[resolved] {
				continue
			}
			fileInfo, err := os.Stat(match)
			if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Size() == 0 {
				continue
			}
			seen[resolved] = true
			keyrings = append(keyrings, match)
		}
	}
	return keyrings, nil
}

func VerifyIndexSignature(parent context.Context, release, signature []byte, channel domain.Channel) error {
	if parent == nil {
		parent = context.Background()
	}
	if len(release) == 0 || len(signature) == 0 {
		return fmt.Errorf("index metadata or detached signature is empty")
	}
	keyrings, err := trustedKeyringsForChannel(channel)
	if err != nil {
		return err
	}
	if len(keyrings) == 0 {
		return fmt.Errorf("no keyring is configured for this repository; use channel install --keyring PATH or set SNOWMAN_KEYRING_<CHANNEL>")
	}
	tempDir, err := os.MkdirTemp("", "snowman-spkg-verify-")
	if err != nil {
		return fmt.Errorf("cannot create signature verification workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	releasePath := filepath.Join(tempDir, "index.json")
	signaturePath := filepath.Join(tempDir, "index.json.sig")
	if err := os.WriteFile(releasePath, release, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(signaturePath, signature, 0o600); err != nil {
		return err
	}
	output, err := runGPGVVerify(parent, tempDir, keyrings, []string{signaturePath, releasePath})
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("SPKG index signature verification failed: %s", message)
	}
	if !gpgvHasValidSignature(output) {
		return fmt.Errorf("SPKG index signature verification failed: gpgv reported no valid signature (missing VALIDSIG)")
	}
	return nil
}

func resolveGPGV() (string, error) {
	candidates := []string{}
	if prefix := os.Getenv("PREFIX"); strings.TrimSpace(prefix) != "" {
		candidates = append(candidates, filepath.Join(prefix, "bin", "gpgv"))
	}
	candidates = append(candidates, "/usr/bin/gpgv", "/bin/gpgv")
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return exec.LookPath("gpgv")
}

// runGPGVVerify runs gpgv in an isolated, empty homedir inside tempDir with
// GNUPGHOME pinned to it, so user-level ~/.gnupg state (keys, config) and
// the inherited GNUPGHOME cannot influence verification. Keyrings are
// passed explicitly (--keyring); callers must not call this with an empty
// keyring list (gpgv would fall back to its default homedir keyring).
// Note: gpgv has no --batch/--no-options/--trust-model options (those are
// gpg(1) options; gpgv rejects them), and it does not read options files
// from the homedir, but homedir isolation is kept as defense in depth and
// to pin GNUPGHOME regardless of inherited environment.
func runGPGVVerify(parent context.Context, tempDir string, keyrings, operands []string) ([]byte, error) {
	gpgv, err := resolveGPGV()
	if err != nil {
		return nil, fmt.Errorf("gpgv is required to verify signed SPKG channel metadata")
	}
	gnupgHome := filepath.Join(tempDir, "gnupg-home")
	if err := os.Mkdir(gnupgHome, 0o700); err != nil {
		return nil, fmt.Errorf("cannot create signature verification workspace: %w", err)
	}
	args := []string{"--status-fd=1", "--homedir", gnupgHome}
	for _, keyring := range keyrings {
		args = append(args, "--keyring", keyring)
	}
	args = append(args, operands...)
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gpgv, args...)
	cmd.Env = gpgvEnv(gnupgHome)
	return cmd.CombinedOutput()
}

// gpgvEnv returns the inherited environment with GNUPGHOME pinned to the
// isolated homedir and dynamic-linker preload hooks removed. Other
// variables (PATH, LD_LIBRARY_PATH, LANG, ...) are preserved: gpgv may
// legitimately need them to run, and they do not select trust anchors.
func gpgvEnv(gnupgHome string) []string {
	env := []string{"GNUPGHOME=" + gnupgHome}
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "GNUPGHOME", "LD_PRELOAD", "LD_AUDIT", "DYLD_INSERT_LIBRARIES", "DYLD_FORCE_FLAT_NAMESPACE":
			continue
		}
		env = append(env, kv)
	}
	return env
}

// gpgvHasValidSignature reports whether the --status-fd stream contained a
// VALIDSIG line and no EXPKEYSIG/REVKEYSIG status. SEC-04: exit code alone
// is not accepted. Fingerprint allowlisting per channel would need a
// settings-schema decision and is intentionally not done here; any key in
// the channel-configured keyring(s) remains trusted, for this channel.
func gpgvHasValidSignature(output []byte) bool {
	valid := false
	for _, line := range strings.Split(string(output), "\n") {
		switch {
		case strings.Contains(line, "[GNUPG:] EXPKEYSIG "), strings.Contains(line, "[GNUPG:] REVKEYSIG "):
			return false
		case strings.HasPrefix(strings.TrimSpace(line), "[GNUPG:] VALIDSIG "):
			if fields := strings.Fields(line); len(fields) >= 3 {
				valid = true
			}
		}
	}
	return valid
}
