package spkg

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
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

func loadOpenPGPKeyring(paths []string) (openpgp.EntityList, error) {
	var keyring openpgp.EntityList
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("repository keyring %q is unavailable: %w", p, err)
		}
		var entities openpgp.EntityList
		if bytes.Contains(raw, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
			entities, err = openpgp.ReadArmoredKeyRing(bytes.NewReader(raw))
		} else {
			entities, err = openpgp.ReadKeyRing(bytes.NewReader(raw))
		}
		if err != nil {
			return nil, fmt.Errorf("invalid repository keyring %q: %w", p, err)
		}
		keyring = append(keyring, entities...)
	}
	return keyring, nil
}

func VerifyIndexSignature(parent context.Context, release, signature []byte, channel domain.Channel) error {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return err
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
	entityList, err := loadOpenPGPKeyring(keyrings)
	if err != nil {
		return err
	}
	if len(entityList) == 0 {
		return fmt.Errorf("repository keyring contains no usable OpenPGP keys")
	}
	var signer *openpgp.Entity
	if bytes.Contains(signature, []byte("-----BEGIN PGP SIGNATURE-----")) {
		signer, err = openpgp.CheckArmoredDetachedSignature(entityList, bytes.NewReader(release), bytes.NewReader(signature), nil)
	} else {
		signer, err = openpgp.CheckDetachedSignature(entityList, bytes.NewReader(release), bytes.NewReader(signature), nil)
	}
	if err != nil {
		return fmt.Errorf("SPKG index signature verification failed: %w", err)
	}
	if signer == nil {
		return fmt.Errorf("SPKG index signature verification failed: no matching signer")
	}
	return nil
}
