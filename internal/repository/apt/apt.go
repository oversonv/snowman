package apt

import (
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/version"
)

const (
	maxAPTIndexCompressed   = int64(128 << 20)
	maxAPTIndexDecompressed = int64(128 << 20)
	maxAPTReleaseAge        = 180 * 24 * time.Hour
)

// Release holds parsed APT Release metadata.
type Release struct {
	Architectures []string
	Components    []string
	Suite         string
	Codename      string
	Date          time.Time
	ValidUntil    time.Time
	SHA256        map[string]IndexDigest
	SHA512        map[string]IndexDigest
	// AcquireByHash reports the signed Release's Acquire-By-Hash field:
	// the repository publishes index (and pool) objects under
	// by-hash/<algo>/<hash> paths. The by-hash fetch fallback in
	// fetchAPTIndexAt is attempted on a plain-path 404 regardless, since
	// any object fetched that way is still verified against the signed
	// Release SHA256/Size entry before use; this field records what the
	// signed metadata advertised.
	AcquireByHash bool
}

// IndexDigest holds a digest and size from an APT Release file. Exactly
// one of SHA256/SHA512 is set, matching the map it was parsed from.
type IndexDigest struct {
	SHA256 string
	SHA512 string
	Size   int64
}

// releaseDigestFor returns the strongest accepted digest listed for path:
// SHA256 when present, otherwise SHA512 (INT-09). MD5/SHA1 are never
// accepted, even as a fallback: both are collision-broken, so a Release
// offering only MD5Sum/SHA1 must fail rather than weaken integrity below
// the signed-metadata guarantee. SHA512 (128 hex) is strictly stronger
// than SHA256, so accepting it when no SHA256 entry exists is pure
// interop gain with no security loss; Debian and Termux servers always
// publish SHA256, so this path only serves SHA512-only small mirrors.
func (r Release) releaseDigestFor(path string) (algo string, digest IndexDigest, ok bool) {
	if d, listed := r.SHA256[path]; listed {
		return "SHA256", d, true
	}
	if d, listed := r.SHA512[path]; listed {
		return "SHA512", d, true
	}
	return "", IndexDigest{}, false
}

func digestHex(algo string, raw []byte) string {
	if algo == "SHA512" {
		sum := sha512.Sum512(raw)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func digestValue(algo string, d IndexDigest) string {
	if algo == "SHA512" {
		return d.SHA512
	}
	return d.SHA256
}

// validAPTToken is ValidToken plus rejection of "." and ".." (INT-09(6)):
// domain.ValidToken allows all-dot tokens, and "dists/" + ".." + "/..."
// resolves upward out of dists/ when the URL is normalised.
func validAPTToken(value string) bool {
	return domain.ValidToken(value) && value != "." && value != ".."
}

// validateReleaseSuite rejects a signed Release whose Suite and Codename
// both fail to match the requested distribution (INT-09(2)). The fetch
// URL is built from the requested distribution, so without this check a
// mirror serving another suite's signed Release at that path (e.g. a
// stale bind-mount of dists/sid onto dists/stable) would be accepted and
// its Packages trusted. Either field may match: Debian repos publish
// e.g. Suite: stable with Codename: bookworm and are legitimately
// requested by either name; Termux publishes Suite=Codename=stable.
// When both fields are absent the check is skipped for back-compat with
// minimal mirrors that omit them.
func validateReleaseSuite(release Release, distribution string) error {
	if release.Suite == "" && release.Codename == "" {
		return nil
	}
	if distribution == release.Suite || distribution == release.Codename {
		return nil
	}
	return fmt.Errorf("APT Release Suite/Codename (%q/%q) does not match requested distribution %q", release.Suite, release.Codename, distribution)
}

// indexIdentityHasher accumulates a RepositoryIndex.IndexIdentity
// (PROFILE-P2): SHA-256 over each architecture's decompressed
// Packages bytes, in load order, each entry bound to its
// architecture label so concatenation boundaries are unambiguous.
// Fresh-load and disk-cache paths feed identical bytes in identical
// order, yielding identical identity for the same index content.
func indexIdentityHasher() hash.Hash { return sha256.New() }

func indexIdentityAdd(h hash.Hash, arch string, decompressed []byte) {
	_, _ = h.Write([]byte(arch))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(decompressed)
	_, _ = h.Write([]byte{0})
}

func indexIdentitySum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// verifiedIndexMaterial carries the signed Release material and the exact
// Packages index bytes whose SHA256/Size entries appear in that signed
// Release. It lets the disk cache re-verify a cached index (gpgv over the
// cached signed Release, then hash-check of the cached index bytes)
// instead of trusting the cached JSON entries.
type verifiedIndexMaterial struct {
	// Kind is "inrelease" (clearsigned) or "release" (detached signature).
	Kind string
	// SignedRelease is the raw InRelease bytes, or the raw Release bytes
	// when Kind is "release".
	SignedRelease []byte
	// ReleaseSignature is the detached Release.gpg bytes (Kind "release" only).
	ReleaseSignature []byte
	// Files are the compressed Packages index bytes as fetched, keyed by
	// their Release-relative path.
	Files []cachedIndexFile
	// Decoded are the per-arch decompressed Packages bytes in identity
	// feed order, for the LOCK-P1 snapshot store.
	Decoded []snapshotArchFile
}

// LoadAPTIndex fetches, verifies, and parses an APT repository index.
func LoadAPTIndex(ctx context.Context, channel domain.Channel) (domain.RepositoryIndex, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Lane A (P1-1): same per-channel budget as LoadRepositoryIndex for
	// direct callers (FetchChannelStatus).
	ctx, cancel := context.WithTimeout(ctx, channelLoadTimeout)
	defer cancel()
	if IsSnowpkgChannel(channel) {
		return LoadSnowpkgIndex(ctx, channel)
	}
	index, _, err := loadAPTIndexVerified(ctx, channel)
	return index, err
}

// loadAPTIndexVerified is LoadAPTIndex plus the verification material needed
// to re-verify the result offline from the disk cache.
func loadAPTIndexVerified(ctx context.Context, channel domain.Channel) (domain.RepositoryIndex, *verifiedIndexMaterial, error) {
	channel = domain.DefaultChannel(channel)
	if channel.URL == "" || !validAPTToken(channel.Distribution) || !validAPTToken(channel.Component) || !domain.ValidDebianArchitecture(channel.Architecture) {
		return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", "APT channel has an invalid URL, distribution, component, or architecture")
	}
	base, err := url.Parse(strings.TrimRight(channel.URL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", "invalid APT repository URL")
	}

	material := &verifiedIndexMaterial{}
	var releaseRaw []byte
	inReleasePath := "dists/" + channel.Distribution + "/InRelease"
	inReleaseURL := base.ResolveReference(&url.URL{Path: inReleasePath}).String()
	inReleaseRaw, inRelErr := FetchBytesLimited(ctx, inReleaseURL, 8<<20)
	if inRelErr == nil {
		if err := VerifyAPTInReleaseSignature(ctx, inReleaseRaw, channel); err != nil {
			return domain.RepositoryIndex{}, nil, apperrors.New("repository_signature", err.Error())
		}
		extracted, extractErr := extractClearsignedPayload(inReleaseRaw)
		if extractErr != nil {
			return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", "invalid InRelease metadata: "+extractErr.Error())
		}
		releaseRaw = extracted
		material.Kind = "inrelease"
		material.SignedRelease = inReleaseRaw
	} else if isApplicationError(inRelErr, "not_found") {
		releasePath := "dists/" + channel.Distribution + "/Release"
		releaseURL := base.ResolveReference(&url.URL{Path: releasePath}).String()
		releaseRaw, err = FetchBytesLimited(ctx, releaseURL, 8<<20)
		if err != nil {
			return domain.RepositoryIndex{}, nil, err
		}
		signatureURL := releaseURL + ".gpg"
		signatureRaw, err := FetchBytesLimited(ctx, signatureURL, 1<<20)
		if err != nil && isApplicationError(err, "not_found") {
			// INT-09(3): some mirrors publish only an armored detached
			// signature (Release.asc) instead of Release.gpg. gpgv
			// verifies armored detached signatures natively and the
			// SEC-04 VALIDSIG check is identical, so this adds no new
			// trust path: same channel keyring, same verification.
			signatureURL = releaseURL + ".asc"
			signatureRaw, err = FetchBytesLimited(ctx, signatureURL, 1<<20)
		}
		if err != nil {
			return domain.RepositoryIndex{}, nil, apperrors.New("repository_signature", "cannot fetch detached Release signature: "+err.Error())
		}
		if err := VerifyAPTReleaseSignature(ctx, releaseRaw, signatureRaw, channel); err != nil {
			return domain.RepositoryIndex{}, nil, apperrors.New("repository_signature", err.Error())
		}
		material.Kind = "release"
		material.SignedRelease = releaseRaw
		material.ReleaseSignature = signatureRaw
	} else {
		return domain.RepositoryIndex{}, nil, inRelErr
	}
	release, err := ParseAPTRelease(string(releaseRaw))
	if err != nil {
		return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", "invalid Release metadata: "+err.Error())
	}
	if err := ValidateReleaseFreshness(release, time.Now()); err != nil {
		return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", err.Error())
	}
	if err := validateReleaseSuite(release, channel.Distribution); err != nil {
		return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", err.Error())
	}
	if !containsString(release.Components, channel.Component) && len(release.Components) > 0 {
		return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", "component "+channel.Component+" is not published by this distribution")
	}
	if len(release.Architectures) > 0 && !containsString(release.Architectures, channel.Architecture) {
		return domain.RepositoryIndex{}, nil, apperrors.New("unsupported_architecture", channel.Architecture)
	}

	architectures := []string{channel.Architecture}
	if channel.Architecture != "all" {
		architectures = append(architectures, "all")
	}
	result := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{}, Debian: true}
	identityHash := indexIdentityHasher()
	loadedAny := false
	loadedNative := false
	for _, arch := range architectures {
		prefix := channel.Component + "/binary-" + arch + "/Packages"
		fetched, indexRaw, err := fetchAPTIndexAt(ctx, base, channel.Distribution, prefix, release)
		if err != nil {
			if isApplicationError(err, "not_found") && arch == "all" {
				continue
			}
			if isApplicationError(err, "not_found") && arch == channel.Architecture {
				return domain.RepositoryIndex{}, nil, apperrors.New("not_found", "APT Packages index for architecture "+arch)
			}
			return domain.RepositoryIndex{}, nil, err
		}
		fetched.Architecture = arch
		material.Files = append(material.Files, fetched)
		indexIdentityAdd(identityHash, arch, indexRaw)
		material.Decoded = append(material.Decoded, snapshotArchFile{Arch: arch, Data: indexRaw})
		loadedAny = true
		if arch == channel.Architecture {
			loadedNative = true
		}
		entries, skipped, err := ParseAPTPackagesWithSkipped(indexRaw)
		if err != nil {
			return domain.RepositoryIndex{}, nil, apperrors.New("invalid_repository", "invalid Packages index: "+err.Error())
		}
		for _, stanza := range skipped {
			console.RenderWarningTree(os.Stderr, fmt.Sprintf("Skipping APT Packages stanza with invalid Package or Version %s", stanza), "", "", console.ColorsEnabled(os.Stderr))
		}
		if err := mergeAPTEntries(&result, entries, channel.Architecture); err != nil {
			return domain.RepositoryIndex{}, nil, err
		}
	}
	if !loadedAny || !loadedNative {
		return domain.RepositoryIndex{}, nil, apperrors.New("not_found", "APT Packages indexes for "+channel.Architecture)
	}
	result.IndexIdentity = indexIdentitySum(identityHash)
	BuildProvidesIndex(&result)
	return result, material, nil
}

// mergeAPTEntries inserts parsed Packages entries for arch into result,
// rejecting conflicting duplicates, exactly as the fresh-fetch path did.
func mergeAPTEntries(result *domain.RepositoryIndex, entries []domain.RepositoryVersion, channelArch string) error {
	for _, item := range entries {
		if item.Architecture != "all" && item.Architecture != channelArch {
			continue
		}
		key := version.NormalizeDebianPackageName(item.Package)
		if result.Packages[key] == nil {
			result.Packages[key] = map[string]domain.RepositoryVersion{}
		}
		if previous, exists := result.Packages[key][item.Version]; exists {
			if previous.File != item.File || previous.SHA256 != item.SHA256 {
				return apperrors.New("invalid_repository", "conflicting duplicate package entry: "+item.Package+"#"+item.Version)
			}
			continue
		}
		result.Packages[key][item.Version] = item
	}
	return nil
}

// VerifyAPTInReleaseSignature verifies an inline clearsigned InRelease file using gpgv.
func VerifyAPTInReleaseSignature(parent context.Context, inRelease []byte, channel domain.Channel) error {
	if parent == nil {
		parent = context.Background()
	}
	if len(inRelease) == 0 {
		return fmt.Errorf("InRelease metadata is empty")
	}
	keyrings, err := aptTrustedKeyringsForChannel(channel)
	if err != nil {
		return err
	}
	if len(keyrings) == 0 {
		return fmt.Errorf("no keyring is configured for this repository; use channel install --keyring PATH or set SNOWMAN_KEYRING_<CHANNEL>")
	}
	tempDir, err := os.MkdirTemp("", "snowman-apt-verify-")
	if err != nil {
		return fmt.Errorf("cannot create signature verification workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	inReleasePath := filepath.Join(tempDir, "InRelease")
	if err := os.WriteFile(inReleasePath, inRelease, 0o600); err != nil {
		return err
	}
	output, err := runGPGVVerify(parent, tempDir, keyrings, []string{inReleasePath})
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("APT InRelease signature verification failed: %s", message)
	}
	if !gpgvHasValidSignature(output) {
		return fmt.Errorf("APT InRelease signature verification failed: gpgv reported no valid signature (missing VALIDSIG)")
	}
	return nil
}

// extractClearsignedPayload extracts the payload of a clearsigned message
// (RFC 4880 §7.1) using the same transformations gpg applies when it
// canonicalises the signed text for hashing, so the parsed bytes are the
// verified bytes rather than a re-parse of a differently normalised copy
// (INT-03):
//
//   - the BEGIN PGP SIGNED MESSAGE armor line must be at offset 0 (gpgv
//     tolerates leading garbage, but a strict structure removes any
//     first-header/second-header ambiguity);
//   - the header section ends at the first blank line, where a line
//     containing only spaces/tabs also counts as blank because gpg strips
//     trailing whitespace before hashing (searching for a literal "\n\n"
//     instead let a whitespace-only separator line shift the payload start
//     to a later blank line in the payload);
//   - payload lines have at most one leading "- " dash-escape removed and
//     trailing spaces/tabs removed, matching gpg canonicalisation;
//   - the signature block must be terminated by an END PGP SIGNATURE line
//     and only whitespace may follow it (gpgv reports VALIDSIG for files
//     with trailing garbage or a missing END line).
//
// Callers always run gpgv verification (with VALIDSIG required, SEC-04)
// over the exact raw bytes before calling this, on both the fetch and the
// disk-cache paths.
func extractClearsignedPayload(raw []byte) ([]byte, error) {
	const (
		beginMessage   = "-----BEGIN PGP SIGNED MESSAGE-----"
		beginSignature = "-----BEGIN PGP SIGNATURE-----"
		endSignature   = "-----END PGP SIGNATURE-----"
	)
	trimTrailingWS := func(line string) string { return strings.TrimRight(line, " \t") }
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || trimTrailingWS(lines[0]) != beginMessage {
		return nil, fmt.Errorf("missing PGP signed message header at offset 0")
	}
	// Header section: "Key: value" lines up to the blank separator line.
	i := 1
	seenHash := false
	foundSeparator := false
	for ; i < len(lines); i++ {
		line := lines[i]
		if trimTrailingWS(line) == "" {
			foundSeparator = true
			i++
			break
		}
		key, _, ok := strings.Cut(line, ":")
		if !ok || key == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			return nil, fmt.Errorf("malformed PGP signed message header %q", line)
		}
		for _, ch := range key {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return nil, fmt.Errorf("malformed PGP signed message header %q", line)
			}
		}
		if strings.EqualFold(key, "Hash") {
			if seenHash {
				return nil, fmt.Errorf("duplicate Hash header in PGP signed message")
			}
			seenHash = true
		}
	}
	if !foundSeparator {
		return nil, fmt.Errorf("missing PGP signed message header separator")
	}
	// Payload: lines up to the BEGIN PGP SIGNATURE armor line. A payload
	// line such as "-----BEGIN PGP SIGNATURE-----" is dash-escaped in the
	// encoding ("- -----BEGIN ...") and so does not terminate the payload.
	var payload []string
	foundSignature := false
	for ; i < len(lines); i++ {
		if trimTrailingWS(lines[i]) == beginSignature {
			foundSignature = true
			i++
			break
		}
		line := lines[i]
		line = strings.TrimPrefix(line, "- ")
		payload = append(payload, trimTrailingWS(line))
	}
	if !foundSignature {
		return nil, fmt.Errorf("missing PGP signature block")
	}
	// Signature armor: header lines, a blank separator line, then base64
	// data up to the END line. gpgv has already verified this block; here
	// we only pin its structure so nothing after the payload can be
	// silently reinterpreted.
	foundSigSeparator := false
	foundEnd := false
	for ; i < len(lines); i++ {
		line := trimTrailingWS(lines[i])
		if line == endSignature {
			foundEnd = true
			i++
			break
		}
		if line == "" {
			foundSigSeparator = true
		}
	}
	if !foundEnd {
		return nil, fmt.Errorf("missing PGP signature end line")
	}
	if !foundSigSeparator {
		return nil, fmt.Errorf("missing PGP signature separator")
	}
	for ; i < len(lines); i++ {
		if trimTrailingWS(lines[i]) != "" {
			return nil, fmt.Errorf("trailing data after PGP signature")
		}
	}
	if len(payload) == 0 {
		return []byte{}, nil
	}
	return []byte(strings.Join(payload, "\n") + "\n"), nil
}

// VerifyAPTReleaseSignature verifies the detached Release.gpg signature using gpgv.
func VerifyAPTReleaseSignature(parent context.Context, release, signature []byte, channel domain.Channel) error {
	if parent == nil {
		parent = context.Background()
	}
	if len(release) == 0 || len(signature) == 0 {
		return fmt.Errorf("Release metadata or detached signature is empty")
	}
	keyrings, err := aptTrustedKeyringsForChannel(channel)
	if err != nil {
		return err
	}
	if len(keyrings) == 0 {
		return fmt.Errorf("no keyring is configured for this repository; use channel install --keyring PATH or set SNOWMAN_KEYRING_<CHANNEL>")
	}
	tempDir, err := os.MkdirTemp("", "snowman-apt-verify-")
	if err != nil {
		return fmt.Errorf("cannot create signature verification workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	releasePath := filepath.Join(tempDir, "Release")
	signaturePath := filepath.Join(tempDir, "Release.gpg")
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
		return fmt.Errorf("APT Release signature verification failed: %s", message)
	}
	if !gpgvHasValidSignature(output) {
		return fmt.Errorf("APT Release signature verification failed: gpgv reported no valid signature (missing VALIDSIG)")
	}
	return nil
}

// resolveGPGV finds gpgv, preferring trusted system locations over the
// inherited PATH so a PATH shim cannot silently become the trust anchor.
// Falls back to PATH lookup when no trusted location exists (portability
// for nonstandard installs).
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
		return nil, fmt.Errorf("gpgv is required to verify APT repository metadata")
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
// the channel-configured keyring(s) remains trusted, as with APT.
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

// ChannelKeyringPath returns the configured or environment-overridden keyring path for channel.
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

func aptTrustedKeyringsForChannel(channel domain.Channel) ([]string, error) {
	path := ChannelKeyringPath(channel)
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("repository keyring path must be absolute: %s", path)
	}
	return collectAPTKeyrings([]string{path})
}

func collectAPTKeyrings(patterns []string) ([]string, error) {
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

func fetchAPTIndexAt(ctx context.Context, base *url.URL, distribution, prefix string, release Release) (cachedIndexFile, []byte, error) {
	candidates := []struct {
		suffix string
		kind   string
	}{
		{".gz", "gz"},
		{".bz2", "bz2"},
		{"", "plain"},
		{".xz", "xz"},
		{".zst", "zst"},
	}
	var lastErr error
	for _, candidate := range candidates {
		relative := prefix + candidate.suffix
		algo, digest, listed := release.releaseDigestFor(relative)
		if !listed {
			continue
		}
		wantDigest := digestValue(algo, digest)
		indexURL := base.ResolveReference(&url.URL{Path: "dists/" + distribution + "/" + relative}).String()
		raw, err := FetchBytesLimited(ctx, indexURL, maxAPTIndexCompressed)
		if isApplicationError(err, "not_found") {
			// Acquire-By-Hash fallback (INT-04): the plain path is gone
			// (stale Release, partial mirror) but the object may still
			// exist under its content hash. Try the by-hash location
			// beside the index file first (the layout APT servers
			// publish, e.g. main/binary-amd64/by-hash/SHA256/<hash>),
			// then the distribution-root by-hash location. Fetched
			// bytes are verified against the signed Release entry
			// below exactly like a plain-path fetch.
			dir := relative[:strings.LastIndex(relative, "/")]
			for _, byHashRelative := range []string{
				dir + "/by-hash/" + algo + "/" + wantDigest,
				"by-hash/" + algo + "/" + wantDigest,
			} {
				byHashURL := base.ResolveReference(&url.URL{Path: "dists/" + distribution + "/" + byHashRelative}).String()
				byHashRaw, byHashErr := FetchBytesLimited(ctx, byHashURL, maxAPTIndexCompressed)
				if byHashErr == nil {
					raw, err = byHashRaw, nil
					break
				}
				if !isApplicationError(byHashErr, "not_found") {
					return cachedIndexFile{}, nil, byHashErr
				}
				lastErr = byHashErr
			}
		}
		if err != nil {
			lastErr = err
			if isApplicationError(err, "not_found") {
				continue
			}
			return cachedIndexFile{}, nil, err
		}
		if int64(len(raw)) != digest.Size {
			return cachedIndexFile{}, nil, apperrors.New("invalid_repository", "Packages index size does not match Release metadata: "+relative)
		}
		if digestHex(algo, raw) != wantDigest {
			return cachedIndexFile{}, nil, apperrors.New("checksum_mismatch", "APT index "+relative)
		}
		decoded, err := decompressAPTIndex(ctx, raw, candidate.kind)
		if err != nil {
			return cachedIndexFile{}, nil, apperrors.New("invalid_repository", "cannot decompress "+relative+": "+err.Error())
		}
		return cachedIndexFile{Path: relative, Kind: candidate.kind, Data: raw}, decoded, nil
	}
	if lastErr != nil {
		return cachedIndexFile{}, nil, lastErr
	}
	return cachedIndexFile{}, nil, apperrors.New("not_found", "APT Packages index "+prefix)
}

func decompressAPTIndex(ctx context.Context, raw []byte, kind string) ([]byte, error) {
	if kind == "plain" {
		// PERF-05: alias instead of io.ReadAll copy. Both callers only
		// read the result (ParseAPTPackages copies to string internally
		// and never mutates its input), and fetchAPTIndexAt must retain
		// raw for the verified cache material in any case.
		if int64(len(raw)) > maxAPTIndexDecompressed {
			return nil, fmt.Errorf("decompressed Packages index exceeds size limit")
		}
		return raw, nil
	}
	var reader io.Reader
	switch kind {
	case "plain":
		reader = bytes.NewReader(raw)
	case "gz":
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		reader = gz
	case "bz2":
		reader = bzip2.NewReader(bytes.NewReader(raw))
	case "xz":
		return deb.RunXZDecompress(ctx, raw, maxAPTIndexDecompressed)
	case "zst":
		return deb.RunZstdDecompress(ctx, raw, maxAPTIndexDecompressed)
	default:
		return nil, fmt.Errorf("unsupported compression %q", kind)
	}
	output, err := io.ReadAll(io.LimitReader(reader, maxAPTIndexDecompressed+1))
	if err != nil {
		return nil, err
	}
	if int64(len(output)) > maxAPTIndexDecompressed {
		return nil, fmt.Errorf("decompressed Packages index exceeds size limit")
	}
	return output, nil
}

func parseAPTDate(value string) (time.Time, error) {
	for _, layout := range []string{
		time.RFC1123,
		time.RFC1123Z,
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 2 Jan 2006 15:04:05 -0700",
	} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format")
}

// ParseAPTRelease parses an APT Release file into structured metadata.
func ParseAPTRelease(raw string) (Release, error) {
	fields, err := deb.ParseControlFieldsStrict(raw)
	if err != nil {
		return Release{}, err
	}
	result := Release{
		Architectures: strings.Fields(fields["architectures"]),
		Components:    strings.Fields(fields["components"]),
		Suite:         strings.TrimSpace(fields["suite"]),
		Codename:      strings.TrimSpace(fields["codename"]),
		SHA256:        map[string]IndexDigest{},
		SHA512:        map[string]IndexDigest{},
	}
	switch strings.ToLower(strings.TrimSpace(fields["acquire-by-hash"])) {
	case "yes", "true":
		result.AcquireByHash = true
	}
	for fieldName, destination := range map[string]*time.Time{"date": &result.Date, "valid-until": &result.ValidUntil} {
		value := strings.TrimSpace(fields[fieldName])
		if value == "" {
			continue
		}
		parsed, parseErr := parseAPTDate(value)
		if parseErr != nil {
			return Release{}, fmt.Errorf("invalid %s timestamp: %w", fieldName, parseErr)
		}
		*destination = parsed
	}
	if !result.Date.IsZero() && !result.ValidUntil.IsZero() && result.ValidUntil.Before(result.Date) {
		return Release{}, fmt.Errorf("Valid-Until precedes Date")
	}
	if len(result.Architectures) == 0 || len(result.Components) == 0 {
		return Release{}, fmt.Errorf("Release metadata must declare Architectures and Components")
	}
	for _, arch := range result.Architectures {
		if !domain.ValidDebianArchitecture(arch) {
			return Release{}, fmt.Errorf("invalid architecture in Release metadata: %q", arch)
		}
	}
	for _, component := range result.Components {
		if !validAPTToken(component) {
			return Release{}, fmt.Errorf("invalid component in Release metadata: %q", component)
		}
	}
	parseHashBlock := func(field string, hexLen int, dest map[string]IndexDigest, set func(*IndexDigest, string)) error {
		raw := fields[field]
		if raw == "" {
			return nil
		}
		for _, line := range strings.Split(raw, "\n") {
			parts := strings.Fields(line)
			if len(parts) == 0 {
				continue
			}
			if len(parts) != 3 {
				return fmt.Errorf("invalid %s entry", field)
			}
			size, parseErr := strconv.ParseInt(parts[1], 10, 64)
			if parseErr != nil || size < 0 || len(parts[0]) != hexLen || !ValidRelativePath(parts[2]) {
				return fmt.Errorf("invalid %s entry", field)
			}
			if _, decodeErr := hex.DecodeString(parts[0]); decodeErr != nil {
				return fmt.Errorf("invalid %s digest", field)
			}
			if _, duplicate := dest[parts[2]]; duplicate {
				return fmt.Errorf("duplicate %s path %q", field, parts[2])
			}
			entry := IndexDigest{Size: size}
			set(&entry, strings.ToLower(parts[0]))
			dest[parts[2]] = entry
		}
		return nil
	}
	if err := parseHashBlock("sha256", 64, result.SHA256, func(e *IndexDigest, v string) { e.SHA256 = v }); err != nil {
		return Release{}, err
	}
	// INT-09(1): SHA512 accepted as fallback only (see releaseDigestFor).
	// MD5Sum/SHA1 blocks are deliberately not parsed: they are never sole
	// integrity, and ignoring them here keeps weak-hash-only Releases on
	// the hard-fail path below.
	if err := parseHashBlock("sha512", 128, result.SHA512, func(e *IndexDigest, v string) { e.SHA512 = v }); err != nil {
		return Release{}, err
	}
	if len(result.SHA256) == 0 && len(result.SHA512) == 0 {
		return Release{}, fmt.Errorf("Release metadata has no SHA256 or SHA512 index hashes")
	}
	return result, nil
}

// ValidateReleaseFreshness checks Release Date and Valid-Until against now.
func ValidateReleaseFreshness(release Release, now time.Time) error {
	if release.Date.IsZero() {
		return fmt.Errorf("APT Release metadata is missing its signed Date")
	}
	if release.Date.After(now.Add(10 * time.Minute)) {
		return fmt.Errorf("APT Release metadata Date is too far in the future")
	}
	if now.Sub(release.Date) > maxAPTReleaseAge {
		return fmt.Errorf("APT Release metadata is older than the maximum age of %s", maxAPTReleaseAge)
	}
	if !release.ValidUntil.IsZero() && !now.Before(release.ValidUntil) {
		return fmt.Errorf("APT Release metadata has expired")
	}
	return nil
}

// ParseAPTPackages parses an APT Packages index into RepositoryVersion entries.
// Stanzas whose Package/Version fields are invalid are skipped (see
// ParseAPTPackagesWithSkipped) instead of failing the whole index (INT-11).
func ParseAPTPackages(raw []byte) ([]domain.RepositoryVersion, error) {
	entries, _, err := ParseAPTPackagesWithSkipped(raw)
	return entries, err
}

// ParseAPTPackagesWithSkipped is ParseAPTPackages plus the "package version"
// labels of stanzas skipped for an invalid Package or Version field
// (INT-11), so callers can warn about each skipped stanza. INT-09(4):
// stanzas with invalid Architecture, Filename, Size, or SHA256 are likewise
// skipped (APT ignores bad entries) instead of failing the whole index —
// one malformed stanza must not DoS the channel. A skipped stanza is
// simply not installable, exactly as with INT-11's Package/Version skips.
// Structurally unparseable control fields (ParseControlFieldsStrict)
// remain fatal.
func ParseAPTPackagesWithSkipped(raw []byte) ([]domain.RepositoryVersion, []string, error) {
	// Capacity hint: one stanza per blank-line separator on average
	// (bytes.Count over the input is a cheap scan with no allocation;
	// the result slice still grows amortized for pathological inputs).
	result := make([]domain.RepositoryVersion, 0, bytes.Count(raw, []byte("\n\n"))+1)
	var skipped []string
	var fields = aptStanzaFields{current: aptFieldNone}
	emit := func() error {
		if !fields.hasLines {
			return nil
		}
		defer fields.reset()
		name := fields.name
		ver := fields.ver
		architecture := fields.architecture
		filename := fields.filename
		sha := strings.ToLower(strings.TrimSpace(fields.sha256))
		if name == "" && ver == "" && filename == "" {
			return nil
		}
		if !version.IsValidPackageName(name) || !version.ParseDebian(ver).Valid {
			// INT-11: one bad Package/Version stanza must not kill the
			// whole index; skip it (APT ignores bad entries too) and
			// let the caller warn. Other fields stay fatal (INT-09).
			skipped = append(skipped, fmt.Sprintf("%q %q", name, ver))
			return nil
		}
		skip := func() {
			skipped = append(skipped, fmt.Sprintf("%q %q", name, ver))
		}
		if architecture == "" || !domain.ValidDebianArchitecture(architecture) {
			skip()
			return nil
		}
		if !ValidPackagesFilename(filename) {
			skip()
			return nil
		}
		size, sizeErr := strconv.ParseInt(strings.TrimSpace(fields.size), 10, 64)
		if sizeErr != nil || size <= 0 {
			skip()
			return nil
		}
		if len(sha) != 64 {
			skip()
			return nil
		}
		if _, err := hex.DecodeString(sha); err != nil {
			skip()
			return nil
		}
		result = append(result, domain.RepositoryVersion{
			File: filename, SHA256: sha, Size: size,
			Architecture: architecture, Dependencies: combineDependencyFields(fields.preDepends, fields.depends),
			Conflicts:   combineDependencyFields(fields.conflicts, fields.breaks),
			Description: strings.TrimSpace(fields.description), Provides: strings.TrimSpace(fields.provides),
			Debian: true, Format: "apt",
			// Package names are held in the map key; keep them alongside
			// this record until the caller adds the entry.
			Package: name, Version: ver,
		})
		return nil
	}
	rest := raw
	for len(rest) > 0 {
		line := rest
		if idx := bytes.IndexByte(rest, '\n'); idx >= 0 {
			line = rest[:idx]
			rest = rest[idx+1:]
			// Emulate the old SplitControlParagraphs CRLF
			// normalisation: a CR immediately before the LF is dropped.
			line = bytes.TrimSuffix(line, []byte("\r"))
		} else {
			rest = nil
		}
		if len(bytes.TrimSpace(line)) == 0 {
			if err := emit(); err != nil {
				return nil, nil, err
			}
			continue
		}
		if err := fields.parseLine(line); err != nil {
			return nil, nil, err
		}
	}
	if err := emit(); err != nil {
		return nil, nil, err
	}
	return result, skipped, nil
}

// aptFieldID identifies the stanza fields the Packages parser consumes.
// Unknown fields are tracked only for duplicate detection and orphan
// continuation checks, exactly as ParseControlFieldsStrict did for them.
type aptFieldID int

const (
	aptFieldUnknown aptFieldID = -1
	aptFieldNone    aptFieldID = -2
	aptFieldPackage aptFieldID = iota
	aptFieldVersion
	aptFieldArchitecture
	aptFieldFilename
	aptFieldSHA256
	aptFieldSize
	aptFieldPreDepends
	aptFieldDepends
	aptFieldConflicts
	aptFieldBreaks
	aptFieldDescription
	aptFieldProvides
)

// aptStanzaFields is the reused per-stanza field accumulator for the
// single-pass parser. Known-field duplicates are tracked with a bitmask
// (no allocation); unknown-field duplicates with a reused slice.
type aptStanzaFields struct {
	name, ver, architecture, filename      string
	sha256, size                           string
	preDepends, depends, conflicts, breaks string
	description, provides                  string

	seenKnown   uint32
	seenUnknown []string
	current     aptFieldID
	hasLines    bool
	lineNo      int // 0-based within the stanza, matching deb paragraph numbering
}

func (f *aptStanzaFields) reset() {
	*f = aptStanzaFields{seenUnknown: f.seenUnknown[:0], current: aptFieldNone}
}

func equalFoldASCII(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c, d := b[i], s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if d >= 'A' && d <= 'Z' {
			d += 'a' - 'A'
		}
		if c != d {
			return false
		}
	}
	return true
}

func aptKnownFieldID(key []byte) aptFieldID {
	switch {
	case equalFoldASCII(key, "package"):
		return aptFieldPackage
	case equalFoldASCII(key, "version"):
		return aptFieldVersion
	case equalFoldASCII(key, "architecture"):
		return aptFieldArchitecture
	case equalFoldASCII(key, "filename"):
		return aptFieldFilename
	case equalFoldASCII(key, "sha256"):
		return aptFieldSHA256
	case equalFoldASCII(key, "size"):
		return aptFieldSize
	case equalFoldASCII(key, "pre-depends"):
		return aptFieldPreDepends
	case equalFoldASCII(key, "depends"):
		return aptFieldDepends
	case equalFoldASCII(key, "conflicts"):
		return aptFieldConflicts
	case equalFoldASCII(key, "breaks"):
		return aptFieldBreaks
	case equalFoldASCII(key, "description"):
		return aptFieldDescription
	case equalFoldASCII(key, "provides"):
		return aptFieldProvides
	}
	return aptFieldUnknown
}

func validControlFieldNameBytes(value []byte) bool {
	if len(value) == 0 {
		return false
	}
	for _, ch := range value {
		if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
			return false
		}
	}
	return true
}

// setValue stores value for a known field ID (initial line, trimmed like
// ParseControlFieldsStrict).
func (f *aptStanzaFields) setValue(id aptFieldID, value string) {
	switch id {
	case aptFieldPackage:
		f.name = value
	case aptFieldVersion:
		f.ver = value
	case aptFieldArchitecture:
		f.architecture = value
	case aptFieldFilename:
		f.filename = value
	case aptFieldSHA256:
		f.sha256 = value
	case aptFieldSize:
		f.size = value
	case aptFieldPreDepends:
		f.preDepends = value
	case aptFieldDepends:
		f.depends = value
	case aptFieldConflicts:
		f.conflicts = value
	case aptFieldBreaks:
		f.breaks = value
	case aptFieldDescription:
		f.description = value
	case aptFieldProvides:
		f.provides = value
	}
}

// appendContinuation mirrors ParseControlFieldsStrict: "\n" plus the
// continuation line with leading spaces/tabs stripped.
func (f *aptStanzaFields) appendContinuation(id aptFieldID, cont []byte) {
	suffix := "\n" + string(cont)
	switch id {
	case aptFieldPackage:
		f.name += suffix
	case aptFieldVersion:
		f.ver += suffix
	case aptFieldArchitecture:
		f.architecture += suffix
	case aptFieldFilename:
		f.filename += suffix
	case aptFieldSHA256:
		f.sha256 += suffix
	case aptFieldSize:
		f.size += suffix
	case aptFieldPreDepends:
		f.preDepends += suffix
	case aptFieldDepends:
		f.depends += suffix
	case aptFieldConflicts:
		f.conflicts += suffix
	case aptFieldBreaks:
		f.breaks += suffix
	case aptFieldDescription:
		f.description += suffix
	case aptFieldProvides:
		f.provides += suffix
	}
}

// parseLine consumes one non-blank stanza line with the same acceptance
// and error text as deb.ParseControlFieldsStrict, but over []byte with
// no per-stanza map, line slice, or paragraph join.
func (f *aptStanzaFields) parseLine(line []byte) error {
	lineNo := f.lineNo
	f.lineNo++
	f.hasLines = true
	if line[0] == ' ' || line[0] == '\t' {
		if f.current == aptFieldNone {
			return fmt.Errorf("orphan continuation on line %d", lineNo+1)
		}
		if f.current != aptFieldUnknown {
			f.appendContinuation(f.current, bytes.TrimLeft(line, " \t"))
		}
		return nil
	}
	idx := bytes.IndexByte(line, ':')
	if idx < 0 || !validControlFieldNameBytes(line[:idx]) {
		return fmt.Errorf("invalid control field on line %d", lineNo+1)
	}
	key := line[:idx]
	id := aptKnownFieldID(key)
	if id == aptFieldUnknown {
		lower := strings.ToLower(string(key))
		for _, seen := range f.seenUnknown {
			if seen == lower {
				return fmt.Errorf("duplicate control field %q", string(key))
			}
		}
		f.seenUnknown = append(f.seenUnknown, lower)
		f.current = aptFieldUnknown
		return nil
	}
	bit := uint32(1) << uint(id)
	if f.seenKnown&bit != 0 {
		return fmt.Errorf("duplicate control field %q", string(key))
	}
	f.seenKnown |= bit
	f.current = id
	f.setValue(id, string(bytes.TrimSpace(line[idx+1:])))
	return nil
}

func combineDependencyFields(preDepends, depends string) string {
	values := []string{}
	if strings.TrimSpace(preDepends) != "" {
		values = append(values, preDepends)
	}
	if strings.TrimSpace(depends) != "" {
		values = append(values, depends)
	}
	return strings.Join(values, ", ")
}

// decodeRelativePathSegments percent-decodes value segment-wise and
// validates the decoded result (INT-09(5)). Decoding is per-segment
// after splitting on '/', so an encoded separator (%2F) or backslash
// (%5C) becomes a decoded-segment check failure rather than a new path
// separator. Invalid escapes, empty segments, "." / ".." segments
// (raw or encoded, e.g. %2e%2e), and control characters are rejected.
// '+' is literal in a path segment (PathUnescape, not QueryUnescape),
// and non-ASCII segments pass through unchanged.
func decodeRelativePathSegments(value string) ([]string, error) {
	if value == "" || strings.Contains(value, "\\") || strings.HasPrefix(value, "/") {
		return nil, fmt.Errorf("unsafe relative path")
	}
	rawSegments := strings.Split(value, "/")
	segments := make([]string, 0, len(rawSegments))
	for _, raw := range rawSegments {
		seg, err := url.PathUnescape(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid percent-encoding in path segment %q", raw)
		}
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "/\\") {
			return nil, fmt.Errorf("unsafe path segment %q", raw)
		}
		for _, r := range seg {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("control character in path segment %q", raw)
			}
		}
		segments = append(segments, seg)
	}
	return segments, nil
}

// ValidPackagesFilename reports whether a Packages Filename field is a
// safe repository-relative path, allowing percent-encoded segments
// (e.g. %20 for a space) subject to decodeRelativePathSegments.
// Allocation-light byte scan (Lane A): segments and percent-escapes are
// validated in place without splitting or unescaping copies; semantics
// match decodeRelativePathSegments exactly (empty/"." /".." segments,
// decoded '/' or '\\', decoded control bytes, and malformed escapes are
// all rejected).
func ValidPackagesFilename(value string) bool {
	if value == "" || value[0] == '/' || strings.IndexByte(value, '\\') >= 0 {
		return false
	}
	for start := 0; ; {
		end := strings.IndexByte(value[start:], '/')
		var seg string
		last := end < 0
		if last {
			seg = value[start:]
		} else {
			seg = value[start : start+end]
		}
		if !validPackagesFilenameSegment(seg) {
			return false
		}
		if last {
			return true
		}
		start += end + 1
	}
}

func validPackagesFilenameSegment(seg string) bool {
	decodedLen := 0
	var first, second byte
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if c == '%' {
			if i+2 >= len(seg) {
				return false
			}
			hi, ok1 := hexVal(seg[i+1])
			lo, ok2 := hexVal(seg[i+2])
			if !ok1 || !ok2 {
				return false
			}
			c = hi<<4 | lo
			i += 2
		}
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
		if decodedLen == 0 {
			first = c
		} else if decodedLen == 1 {
			second = c
		}
		decodedLen++
	}
	if decodedLen == 0 {
		return false
	}
	if decodedLen == 1 && first == '.' {
		return false
	}
	if decodedLen == 2 && first == '.' && second == '.' {
		return false
	}
	return true
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// ValidRelativePath reports whether value is a safe repository-relative path.
func ValidRelativePath(value string) bool {
	if value == "" || strings.Contains(value, "\\") || strings.HasPrefix(value, "/") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func isApplicationError(err error, code string) bool {
	typed, ok := apperrors.As(err)
	return ok && typed.Code == code
}
