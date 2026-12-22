package apt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/debuglog"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/version"
)

const (
	MaxRepositoryPackageSize = int64(256 << 20)
	RepositoryCacheTTL       = 15 * time.Minute
)

// CacheOptions controls disk caching behavior when loading repository indexes.
type CacheOptions struct {
	CacheDir     string
	ForceRefresh bool
	DryRun       bool
}

var defaultFallbackDNSServers = []string{
	"8.8.8.8:53",
	"1.1.1.1:53",
	"8.8.4.4:53",
	"9.9.9.9:53",
}

// redirectRejectedError marks CheckRedirect rejections (BUG-10): they are
// deterministic policy failures, so the fetch layer must not retry them.
// Its message is exactly the text previously produced with fmt.Errorf.
type redirectRejectedError struct{ msg string }

func (e *redirectRejectedError) Error() string { return e.msg }

func rejectRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return &redirectRejectedError{msg: "stopped after 10 redirects"}
	}
	previous := via[len(via)-1].URL
	if !strings.EqualFold(previous.Host, req.URL.Host) {
		return &redirectRejectedError{msg: "cross-origin repository redirect was rejected"}
	}
	if previous.Scheme == "https" && req.URL.Scheme != "https" {
		return &redirectRejectedError{msg: "HTTPS downgrade redirect was rejected"}
	}
	return nil
}

var repositoryHTTPClient = &http.Client{
	Transport:     newRepositoryHTTPTransport(),
	CheckRedirect: rejectRedirect,
}

var repositoryHTTP1Client = &http.Client{
	Transport:     newRepositoryHTTP1Transport(),
	CheckRedirect: rejectRedirect,
}

func newRepositoryHTTP1Transport() *http.Transport {
	transport := newRepositoryHTTPTransport()
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	return transport
}

func newRepositoryHTTPTransport() *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Resolver:  newRepositoryDNSResolver(),
	}
	transport.DialContext = dialer.DialContext
	transport.TLSHandshakeTimeout = 30 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	// Lane A (S-7): raise idle conns per host from the default 2 to the
	// parallel-download worker count (4), so keep-alive connections are
	// actually reusable by concurrent fetches on both transports (the
	// HTTP/1.1 fallback clones this transport).
	transport.MaxIdleConnsPerHost = 4
	return transport
}

func newRepositoryDNSResolver() *net.Resolver {
	return newDNSResolverWithConfig("/etc/resolv.conf", termuxResolvConfPaths(os.Getenv("PREFIX")), runtime.GOOS)
}

// BUG-14: DNS dial budget. Before the fix, every candidate was dialed
// sequentially with its own 3s timeout and no overall bound, so a dead
// first server (and each subsequent one) stacked seconds onto every
// lookup — 15s per resolver Dial with the default candidate set, and
// the fetch layer's 4 attempts multiplied that further. Candidates are
// still tried sequentially in order (system server first; public DNS
// only when armed, preserving the privacy posture), but the whole
// chain now runs under one overall deadline with a shorter per-attempt
// timeout, so the worst case is dnsDialTotalTimeout per Dial regardless
// of candidate count.
const (
	dnsDialPerAttemptTimeout = 2 * time.Second
	dnsDialTotalTimeout      = 5 * time.Second
)

type dnsDialFunc func(ctx context.Context, network, address string) (net.Conn, error)

var defaultDNSDialFunc dnsDialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: dnsDialPerAttemptTimeout}
	return dialer.DialContext(ctx, network, address)
}

func newDNSResolverWithConfig(systemResolvConf string, candidateResolvConfs []string, goos string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			candidates := dnsDialCandidates(address, systemResolvConf, candidateResolvConfs, goos)
			return dialDNSCandidates(ctx, candidates, dnsDialTotalTimeout, dnsDialPerAttemptTimeout, defaultDNSDialFunc)
		},
	}
}

// dnsDialCandidates returns the ordered DNS server addresses to try:
// the resolver-supplied address first, plus fallbacks only when the
// system resolv.conf yields no usable nameserver. BUG-14: the trigger
// is "no usable nameserver parsed", not file readability — a readable
// but empty / nameserver-less /etc/resolv.conf previously suppressed
// the fallback entirely and made DNS fail permanently.
func dnsDialCandidates(address, systemResolvConf string, candidateResolvConfs []string, goos string) []string {
	candidates := []string{address}
	if !resolvConfHasUsableNameserver(systemResolvConf) {
		candidates = append(candidates, resolveFallbackDNSServers(candidateResolvConfs, goos)...)
	}
	return candidates
}

// dialDNSCandidates tries candidates sequentially in order under a
// single overall budget (budget <= 0 means no added deadline beyond
// ctx) and a per-attempt timeout (perAttempt <= 0 means none beyond
// the budget/ctx). Once the budget or ctx is done, no further attempts
// are started. dial is a seam for tests; production passes
// defaultDNSDialFunc.
func dialDNSCandidates(ctx context.Context, candidates []string, budget, perAttempt time.Duration, dial dnsDialFunc) (net.Conn, error) {
	if dial == nil {
		dial = defaultDNSDialFunc
	}
	if budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	seen := map[string]bool{}
	var lastErr error
	for _, target := range candidates {
		if target == "" || seen[target] {
			continue
		}
		seen[target] = true
		attemptCtx := ctx
		var cancel context.CancelFunc
		if perAttempt > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, perAttempt)
		}
		conn, err := dial(attemptCtx, "tcp", target)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no DNS server candidates to dial")
	}
	return nil, lastErr
}

func termuxResolvConfPaths(prefix string) []string {
	var paths []string
	if filepath.IsAbs(prefix) {
		paths = append(paths, filepath.Join(filepath.Clean(prefix), "etc", "resolv.conf"))
	}
	const defaultTermuxResolvConf = "/data/data/com.termux/files/usr/etc/resolv.conf"
	if len(paths) == 0 || paths[0] != defaultTermuxResolvConf {
		paths = append(paths, defaultTermuxResolvConf)
	}
	return paths
}

// resolvConfHasUsableNameserver reports whether path can be read and
// contains at least one parseable nameserver entry.
func resolvConfHasUsableNameserver(path string) bool {
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return len(parseResolvConfNameservers(string(data))) > 0
}

func resolveFallbackDNSServers(candidateResolvConfs []string, goos string) []string {
	for _, path := range candidateResolvConfs {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if servers := parseResolvConfNameservers(string(data)); len(servers) > 0 {
			return servers
		}
	}
	// BUG-14: the public defaults are a Termux/Android rescue path
	// only. The previous `len(candidateResolvConfs) > 0` disjunct was
	// always true in production (termuxResolvConfPaths unconditionally
	// appends the default Termux path), which silently armed public
	// DNS (8.8.8.8/1.1.1.1/...) on desktop Linux too whenever
	// /etc/resolv.conf was unreadable.
	if goos == "android" {
		return append([]string(nil), defaultFallbackDNSServers...)
	}
	return nil
}

func parseResolvConfNameservers(content string) []string {
	var servers []string
	seen := make(map[string]struct{})
	for _, rawLine := range strings.Split(content, "\n") {
		line := rawLine
		if idx := strings.IndexAny(line, "#;"); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil {
			continue
		}
		hostPort := net.JoinHostPort(fields[1], "53")
		if _, exists := seen[hostPort]; exists {
			continue
		}
		seen[hostPort] = struct{}{}
		servers = append(servers, hostPort)
	}
	return servers
}

// FetchBytesLimited fetches rawURL with ctx, enforcing maxBytes on the response body.
func FetchBytesLimited(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	return FetchBytesLimitedWithProgress(ctx, rawURL, maxBytes, nil)
}

// logFetchAttempt is the single debug trace for the fetch retry loops
// (QUAL-09). Without it, per-attempt failures are discarded: only the
// last error survives in exhaustedFetchError, and a download that
// recovered after a transient reset leaves no trace at all — a
// "download keeps resetting" report would be undebuggable from
// debug.log. Bounded: at most 3 retry lines plus 1 exhaustion line per
// fetch, emitted only on failure paths; a no-op when debug is off.
// The sink sanitizes rawURL (credentials/query/fragment stripped).
func logFetchAttempt(ctx context.Context, rawURL string, attempt int, err error, exhausted bool) {
	if exhausted {
		debuglog.Event(ctx, "download_retry_exhausted", "url", rawURL, "attempts", attempt+1, "err", err)
		return
	}
	debuglog.Event(ctx, "download_retry", "url", rawURL, "attempt", attempt, "err", err)
}

// FetchBytesLimitedWithProgress fetches rawURL with ctx, enforcing maxBytes on the response body
// and invoking onProgress as bytes are received. Transport-level failures
// (reset connections, HTTP/2 stream errors, TLS handshake timeouts) are
// retried with backoff; after the first failures the retry uses HTTP/1.1,
// which avoids peers that mishandle long HTTP/2 downloads.
func FetchBytesLimitedWithProgress(ctx context.Context, rawURL string, maxBytes int64, onProgress func(done, total int64)) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxBytes <= 0 {
		return nil, apperrors.New("request_error", "invalid response size limit")
	}
	origin, err := url.Parse(rawURL)
	if err != nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") {
		return nil, apperrors.New("request_error", "invalid HTTP(S) URL")
	}
	// Lane A (P1-1/S-1): one total budget for the whole metadata fetch,
	// retries included. When it expires the retry-backoff select below
	// observes ctx.Done and the fetch returns at ~indexFetchTimeout
	// instead of after 4 stacked trickle attempts.
	ctx, cancel := context.WithTimeout(ctx, indexFetchTimeout)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			if onProgress != nil {
				onProgress(0, 0)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(fetchRetryDelay(attempt)):
			}
		}
		client := repositoryHTTPClient
		if attempt >= 2 {
			client = repositoryHTTP1Client
		}
		data, fetchErr := fetchOnce(ctx, client, rawURL, maxBytes, onProgress)
		if fetchErr == nil {
			return data, nil
		}
		lastErr = fetchErr
		if !isRetryableFetchError(fetchErr) {
			return nil, fetchErr
		}
		if attempt < 3 {
			logFetchAttempt(ctx, rawURL, attempt, fetchErr, false)
		}
	}
	logFetchAttempt(ctx, rawURL, 3, lastErr, true)
	return nil, exhaustedFetchError(lastErr)
}

// FetchedFile describes a package downloaded to a temporary file by
// FetchToFileLimitedWithProgress. The caller owns Path and must remove it
// (or adopt it as an artifact temp file) when done.
type FetchedFile struct {
	Path      string
	Size      int64
	SHA256Hex string
}

// FetchToFileLimitedWithProgress streams rawURL to a temporary file with
// ctx, enforcing maxBytes on the response body and invoking onProgress as
// bytes are received. The SHA-256 of the streamed bytes is computed during
// the copy, so callers never need the whole body in memory (PERF-03).
// Retry/backoff behavior matches FetchBytesLimitedWithProgress. On any
// error the partial temp file is removed.
func FetchToFileLimitedWithProgress(ctx context.Context, rawURL string, maxBytes int64, onProgress func(done, total int64)) (FetchedFile, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxBytes <= 0 {
		return FetchedFile{}, apperrors.New("request_error", "invalid response size limit")
	}
	origin, err := url.Parse(rawURL)
	if err != nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") {
		return FetchedFile{}, apperrors.New("request_error", "invalid HTTP(S) URL")
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			if onProgress != nil {
				onProgress(0, 0)
			}
			select {
			case <-ctx.Done():
				return FetchedFile{}, ctx.Err()
			case <-time.After(fetchRetryDelay(attempt)):
			}
		}
		client := repositoryHTTPClient
		if attempt >= 2 {
			client = repositoryHTTP1Client
		}
		fetched, fetchErr := fetchOnceToFile(ctx, client, rawURL, maxBytes, onProgress)
		if fetchErr == nil {
			return fetched, nil
		}
		lastErr = fetchErr
		if !isRetryableFetchError(fetchErr) {
			return FetchedFile{}, fetchErr
		}
		if attempt < 3 {
			logFetchAttempt(ctx, rawURL, attempt, fetchErr, false)
		}
	}
	logFetchAttempt(ctx, rawURL, 3, lastErr, true)
	return FetchedFile{}, exhaustedFetchError(lastErr)
}

func fetchOnceToFile(ctx context.Context, client *http.Client, rawURL string, maxBytes int64, onProgress func(done, total int64)) (FetchedFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FetchedFile{}, apperrors.New("request_error", err.Error())
	}
	req.Header.Set("User-Agent", "Snowman/0.2 (+Debian APT repository client)")
	resp, err := client.Do(req)
	if err != nil {
		return FetchedFile{}, classifyFetchError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		drainErrorBody(resp.Body)
		return FetchedFile{}, apperrors.New("not_found", rawURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		drainErrorBody(resp.Body)
		return FetchedFile{}, fetchStatusError(resp.StatusCode, rawURL)
	}
	total := resp.ContentLength
	if onProgress != nil {
		onProgress(0, total)
	}
	tmpFile, err := os.CreateTemp("", "snowman-download-*")
	if err != nil {
		return FetchedFile{}, apperrors.New("io_error", err.Error())
	}
	removeTemp := func() {
		tmpFile.Close()
		os.Remove(tmpFile.Name())
	}
	hash := sha256.New()
	// Lane A (P1-1/S-1): idle-read deadline over the streamed body. A
	// trickling/stalled server fails after packageIdleTimeout of no
	// bytes instead of holding the download open forever; steadily
	// progressing slow downloads are unaffected.
	limited := &idleTimeoutReader{r: io.LimitReader(resp.Body, maxBytes+1), closer: resp.Body, timeout: packageIdleTimeout}
	chunk := make([]byte, 32*1024)
	var done int64
	for {
		n, readErr := limited.Read(chunk)
		if n > 0 {
			if _, writeErr := tmpFile.Write(chunk[:n]); writeErr != nil {
				removeTemp()
				return FetchedFile{}, apperrors.New("io_error", writeErr.Error())
			}
			hash.Write(chunk[:n])
			done += int64(n)
			if done > maxBytes {
				removeTemp()
				return FetchedFile{}, apperrors.New("request_error", "response exceeds size limit")
			}
			if onProgress != nil {
				onProgress(done, total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			removeTemp()
			return FetchedFile{}, classifyFetchError(readErr)
		}
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmpFile.Name())
		return FetchedFile{}, apperrors.New("io_error", err.Error())
	}
	return FetchedFile{Path: tmpFile.Name(), Size: done, SHA256Hex: hex.EncodeToString(hash.Sum(nil))}, nil
}

type retryableFetchError struct{ err error }

func (e *retryableFetchError) Error() string { return e.err.Error() }
func (e *retryableFetchError) Unwrap() error { return e.err }

// BUG-10 bounds. maxFetchPreallocBytes caps how much allocation an
// untrusted Content-Length may trigger in fetchOnce (bytes.Buffer then
// grows amortized as data actually arrives). fetchRetryDelay is the
// production backoff (1s * attempt); tests may replace it with zero.
const maxFetchPreallocBytes = int64(1 << 20)

var fetchRetryDelay = func(attempt int) time.Duration {
	return time.Duration(attempt) * time.Second
}

// Lane A (P1-1/S-1) fetch budgets. Test seams, mirroring fetchRetryDelay:
// tests replace them with short durations instead of waiting minutes.
var (
	// indexFetchTimeout bounds one whole FetchBytesLimited call (all
	// retry attempts of an index/metadata fetch share the budget):
	// the dial/TLS/header timeouts never bounded body reads, so a
	// server trickling 1 byte per 29s held a load indefinitely.
	indexFetchTimeout = 120 * time.Second
	// packageIdleTimeout bounds the gap between body reads of a
	// streamed package download (see idleTimeoutReader). It is an
	// idle deadline, not a total deadline, so slow-but-legit large
	// downloads on poor links keep progressing.
	packageIdleTimeout = 90 * time.Second
	// channelLoadTimeout bounds one channel's whole index load in
	// LoadRepositoryIndex, so a dead channel costs a bounded slice of
	// a sequential search/resolve instead of compounding per fetch.
	channelLoadTimeout = 180 * time.Second
)

// idleTimeoutReader fails a Read when no byte arrives within timeout.
// http response bodies expose no read deadline, so each Read runs on a
// short-lived goroutine joined before Read returns: the timer fires ->
// the underlying body is closed to unblock the pending read and its
// result is drained (joined) before the timeout error is returned, so
// no goroutine outlives the Read and the shared buffer is never reused
// while a read is outstanding.
type idleTimeoutReader struct {
	r       io.Reader
	closer  io.Closer
	timeout time.Duration
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	if r.timeout <= 0 {
		return r.r.Read(p)
	}
	type readResult struct {
		n   int
		err error
	}
	done := make(chan readResult, 1)
	go func() {
		n, err := r.r.Read(p)
		done <- readResult{n: n, err: err}
	}()
	timer := time.NewTimer(r.timeout)
	defer timer.Stop()
	select {
	case res := <-done:
		return res.n, res.err
	case <-timer.C:
		if r.closer != nil {
			_ = r.closer.Close()
		}
		<-done // join the reader goroutine; the close unblocks it
		return 0, fmt.Errorf("download idle timeout: no data received within %s", r.timeout)
	}
}

// drainErrorBody best-effort drains a non-2xx response body (bounded)
// before close so the connection can return to the keep-alive pool
// instead of being torn down (Lane A / S-7: 404 by-hash probes and
// transient 5xx retries otherwise pay a fresh handshake each time).
func drainErrorBody(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 64<<10))
}

// isPermanentFetchError reports deterministic failures that retrying
// cannot fix (BUG-10). Retrying only delays the real error by the
// 1s+2s+3s backoff and multiplies e.g. DNS stalls per URL.
func isPermanentFetchError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	var rejected *redirectRejectedError
	if errors.As(err, &rejected) {
		return true
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return true
	}
	var certInvalid x509.CertificateInvalidError
	if errors.As(err, &certInvalid) {
		return true
	}
	var hostnameErr x509.HostnameError
	if errors.As(err, &hostnameErr) {
		return true
	}
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &recordHeader) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return true
	}
	return strings.Contains(err.Error(), "unsupported protocol scheme")
}

// classifyFetchError turns a transport/body error into the fetch-layer
// error taxonomy: context.Canceled stays context.Canceled; permanent
// failures become an immediate request_error (the same code and detail
// the old retry-exhausted path produced, just without the retries);
// everything else (timeouts, resets, unexpected EOF, DNS SERVFAIL,
// connection refused, HTTP/2 stream errors) is retryable.
func classifyFetchError(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if isPermanentFetchError(err) {
		return apperrors.New("request_error", err.Error())
	}
	return &retryableFetchError{err: err}
}

// fetchStatusError maps a non-2xx status (404 handled by callers) to its
// error. Transient statuses (408, 429, 5xx) are retryable; the wrapped
// http_error AppError is what exhaustedFetchError returns after the last
// attempt, preserving the pre-BUG-10 final code/message for 5xx/429.
func fetchStatusError(status int, rawURL string) error {
	err := apperrors.New("http_error", fmt.Sprintf("HTTP %d for %s", status, rawURL))
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500 {
		return &retryableFetchError{err: err}
	}
	return err
}

// exhaustedFetchError is the final error after all attempts. A retryable
// wrapper around an AppError (transient HTTP status) surfaces that
// AppError unchanged; other retryable transport errors keep the historic
// request_error code with the underlying message as detail.
func exhaustedFetchError(lastErr error) error {
	if lastErr == nil {
		return apperrors.New("request_error", "")
	}
	if errors.Is(lastErr, context.Canceled) {
		return context.Canceled
	}
	var retryable *retryableFetchError
	if errors.As(lastErr, &retryable) {
		if appErr, ok := apperrors.As(retryable.err); ok {
			return appErr
		}
	}
	return apperrors.New("request_error", lastErr.Error())
}

func isRetryableFetchError(err error) bool {
	if isPermanentFetchError(err) {
		return false
	}
	var retryable *retryableFetchError
	if errors.As(err, &retryable) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func fetchOnce(ctx context.Context, client *http.Client, rawURL string, maxBytes int64, onProgress func(done, total int64)) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, apperrors.New("request_error", err.Error())
	}
	req.Header.Set("User-Agent", "Snowman/0.2 (+Debian APT repository client)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, classifyFetchError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		drainErrorBody(resp.Body)
		return nil, apperrors.New("not_found", rawURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		drainErrorBody(resp.Body)
		return nil, fetchStatusError(resp.StatusCode, rawURL)
	}
	total := resp.ContentLength
	if onProgress != nil {
		onProgress(0, total)
	}
	var buf bytes.Buffer
	if total > 0 && total <= maxBytes {
		// BUG-10: Content-Length is untrusted; cap the capacity hint so a
		// lying server advertising the full size limit (up to 128 MiB for
		// Packages indexes) on a stalled/tiny body cannot force a
		// limit-sized allocation before any data arrives. Honest bodies
		// simply grow the buffer amortized.
		grow := total
		if grow > maxFetchPreallocBytes {
			grow = maxFetchPreallocBytes
		}
		buf.Grow(int(grow))
	}
	limited := io.LimitReader(resp.Body, maxBytes+1)
	chunk := make([]byte, 32*1024)
	var done int64
	for {
		n, readErr := limited.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
			done += int64(n)
			if int64(buf.Len()) > maxBytes {
				return nil, apperrors.New("request_error", "response exceeds size limit")
			}
			if onProgress != nil {
				onProgress(done, total)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, classifyFetchError(readErr)
		}
	}
	return buf.Bytes(), nil
}

// cachedIndexFile is one compressed Packages index exactly as fetched from
// the repository, so a cache hit can hash-check it against the signed
// Release SHA256 entry for Path before parsing it.
type cachedIndexFile struct {
	Path         string `json:"path"`
	Kind         string `json:"kind"`
	Architecture string `json:"architecture,omitempty"`
	Data         []byte `json:"data"`
}

type cachedRepositoryIndex struct {
	ChannelURL string    `json:"channel_url"`
	Keyring    string    `json:"keyring,omitempty"`
	FetchedAt  time.Time `json:"fetched_at"`
	Debian     bool      `json:"debian"`
	// Packages is the legacy (pre-SEC-02) parsed index. PERF-05: verified
	// hits never decode it (verifyCachedIndex re-parses IndexFiles), so it
	// is kept only as raw JSON for cache files written by the legacy
	// SaveRepositoryIndexToDiskCache path, and omitted from verified saves.
	// A json.RawMessage is not decoded into the nested Packages map on
	// read, avoiding a full-index allocation that was then discarded.
	Packages json.RawMessage `json:"packages,omitempty"`
	// Verification material (SEC-02): the signed Release and the exact
	// Packages bytes it covers. Absent in legacy caches, which are misses.
	ReleaseKind      string            `json:"release_kind,omitempty"`
	SignedRelease    []byte            `json:"signed_release,omitempty"`
	ReleaseSignature []byte            `json:"release_signature,omitempty"`
	IndexFiles       []cachedIndexFile `json:"index_files,omitempty"`
}

// parseProvidesToken splits one comma-separated Provides token into the
// virtual package name and its provided version. Debian syntax is
// "foo (1.0)"; packages in the wild also use "foo (= 1.0)". The version is empty for
// an unversioned token ("foo").
func parseProvidesToken(token string) (name, providedVersion string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ""
	}
	if open := strings.Index(token, "("); open >= 0 {
		name = strings.TrimSpace(token[:open])
		rest := token[open+1:]
		if closeIdx := strings.Index(rest, ")"); closeIdx >= 0 {
			rest = rest[:closeIdx]
		}
		providedVersion = strings.TrimSpace(rest)
		providedVersion = strings.TrimSpace(strings.TrimPrefix(providedVersion, "="))
		providedVersion = strings.TrimSpace(strings.TrimPrefix(providedVersion, "="))
		return version.NormalizeDebianPackageName(name), providedVersion
	}
	if idx := strings.IndexAny(token, " \t"); idx >= 0 {
		token = token[:idx]
	}
	return version.NormalizeDebianPackageName(token), ""
}

// providedVersionFor returns the version entry declares for virtualKey in
// its Provides field. found is false when entry does not provide the name;
// an empty providedVersion then means an unversioned Provides entry.
func providedVersionFor(entry domain.RepositoryVersion, virtualKey string) (providedVersion string, found bool) {
	for _, raw := range strings.Split(entry.Provides, ",") {
		name, ver := parseProvidesToken(raw)
		if name != "" && name == virtualKey {
			return ver, true
		}
	}
	return "", false
}

// BuildProvidesIndex populates the Provides lookup map on index.
func BuildProvidesIndex(index *domain.RepositoryIndex) {
	if index == nil {
		return
	}
	provides := map[string][]string{}
	providesVersions := map[string][]domain.ProvidedPackage{}
	seen := map[string]map[string]bool{}
	seenVersioned := map[string]map[domain.ProvidedPackage]bool{}
	for pkgKey, versions := range index.Packages {
		for _, entry := range versions {
			if strings.TrimSpace(entry.Provides) == "" {
				continue
			}
			for _, raw := range strings.Split(entry.Provides, ",") {
				vKey, providedVersion := parseProvidesToken(raw)
				if vKey == "" || vKey == pkgKey {
					continue
				}
				if seen[vKey] == nil {
					seen[vKey] = map[string]bool{}
				}
				if !seen[vKey][pkgKey] {
					seen[vKey][pkgKey] = true
					provides[vKey] = append(provides[vKey], pkgKey)
				}
				if seenVersioned[vKey] == nil {
					seenVersioned[vKey] = map[domain.ProvidedPackage]bool{}
				}
				provided := domain.ProvidedPackage{Package: pkgKey, Version: providedVersion}
				if !seenVersioned[vKey][provided] {
					seenVersioned[vKey][provided] = true
					providesVersions[vKey] = append(providesVersions[vKey], provided)
				}
			}
		}
	}
	for vKey := range provides {
		sort.Strings(provides[vKey])
	}
	for vKey := range providesVersions {
		sort.Slice(providesVersions[vKey], func(i, j int) bool {
			if providesVersions[vKey][i].Package != providesVersions[vKey][j].Package {
				return providesVersions[vKey][i].Package < providesVersions[vKey][j].Package
			}
			return providesVersions[vKey][i].Version < providesVersions[vKey][j].Version
		})
	}
	index.Provides = provides
	index.ProvidesVersions = providesVersions
}

func repositoryDiskCachePath(cacheDir string, channel domain.Channel) string {
	sum := sha256.Sum256([]byte(RepositoryIndexCacheKey(channel)))
	return filepath.Join(cacheDir, hex.EncodeToString(sum[:16])+".json")
}

// repositoryCacheBase64Len is the JSON wire length of a []byte field.
func repositoryCacheBase64Len(n int64) int64 { return (n + 2) / 3 * 4 }

// maxRepositoryCacheFileBytes bounds the APT disk-cache file read in
// LoadRepositoryIndexFromDiskCache. Math (worst legitimate verified
// save): verifyCachedIndex admits at most 4 IndexFiles, each Data at
// most maxAPTIndexCompressed (128 MiB) as fetched -> 4 * 128 MiB
// binary, base64-inflated in JSON to 4 * base64Len(128 MiB). Plus
// SignedRelease (fetch cap 8 MiB -> base64Len(8 MiB)) and its detached
// signature (fetch cap 1 MiB -> base64Len(1 MiB)), plus 4 MiB slack
// for JSON keys, paths, and per-file metadata. Decompressed sizes do
// not enter the file (Data is stored compressed). Production saves
// write only 1-2 index files, far below this bound; the cap exists to
// stop a tampered file from forcing a disk-sized allocation.
// A var (like the timeout vars) so tests can shrink it.
var maxRepositoryCacheFileBytes = 4*repositoryCacheBase64Len(maxAPTIndexCompressed) +
	repositoryCacheBase64Len(8<<20) + repositoryCacheBase64Len(1<<20) + (4 << 20)

// readCappedCacheFile reads path with io.LimitReader capped at maxBytes+1
// and reports an io_error when the file exceeds maxBytes. The returned
// allocation is bounded by the actual file size (≤ maxBytes), so this
// replaces the old unbounded stream-decode without holding more than
// the file itself.
func readCappedCacheFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, apperrors.New("io_error", err.Error())
	}
	defer f.Close()
	payload, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, apperrors.New("io_error", err.Error())
	}
	if int64(len(payload)) > maxBytes {
		return nil, apperrors.New("io_error", "repository cache file exceeds size limit")
	}
	return payload, nil
}

// LoadRepositoryIndexFromDiskCache loads a cached index if present and fresh.
// SEC-02: the cached JSON Packages entries are never trusted on their own.
// A hit requires the verification material stored at fetch time: the cached
// signed Release is re-verified with gpgv, its freshness is re-checked, each
// cached Packages file is hash/size-checked against the signed Release
// SHA256 entry, and the index is re-parsed from those bytes. Legacy caches
// without verification material, and any tampered cache, are misses (the
// caller refetches and re-verifies over the network).
func LoadRepositoryIndexFromDiskCache(cacheDir string, channel domain.Channel) (domain.RepositoryIndex, bool) {
	index, _, ok := loadRepositoryIndexFromDiskCache(cacheDir, channel)
	return index, ok
}

// loadRepositoryIndexFromDiskCache is LoadRepositoryIndexFromDiskCache
// plus the per-arch decompressed Packages (identity feed order) for
// the LOCK-P1 snapshot store.
func loadRepositoryIndexFromDiskCache(cacheDir string, channel domain.Channel) (domain.RepositoryIndex, []snapshotArchFile, bool) {
	if cacheDir == "" {
		return domain.RepositoryIndex{}, nil, false
	}
	// Lane A (P1-4): the cache file is read through a hard size cap
	// BEFORE decode (maxRepositoryCacheFileBytes). A bloated/tampered
	// cache file previously decoded unbounded — size checks ran only
	// after full allocation. Over-cap ⇒ miss (a clean io_error from
	// readCappedCacheFile), never silent truncation.
	payload, err := readCappedCacheFile(repositoryDiskCachePath(cacheDir, channel), maxRepositoryCacheFileBytes)
	if err != nil {
		return domain.RepositoryIndex{}, nil, false
	}
	var cached cachedRepositoryIndex
	if err := json.Unmarshal(payload, &cached); err != nil {
		return domain.RepositoryIndex{}, nil, false
	}
	now := time.Now()
	if cached.ChannelURL != channel.URL || cached.Keyring != ChannelKeyringPath(channel) || cached.FetchedAt.IsZero() || cached.FetchedAt.After(now.Add(10*time.Minute)) || now.Sub(cached.FetchedAt) > RepositoryCacheTTL {
		return domain.RepositoryIndex{}, nil, false
	}
	index, decoded, ok := verifyCachedIndex(channel, cached, now)
	if !ok {
		return domain.RepositoryIndex{}, nil, false
	}
	return index, decoded, true
}

// verifyCachedIndex re-verifies cached verification material against the
// channel keyring and rebuilds the index from the hash-checked Packages
// bytes. cached.Packages is deliberately ignored (and, PERF-05, never
// decoded from the cache JSON in the first place).
func verifyCachedIndex(channel domain.Channel, cached cachedRepositoryIndex, now time.Time) (domain.RepositoryIndex, []snapshotArchFile, bool) {
	channel = domain.DefaultChannel(channel)
	if !validAPTToken(channel.Distribution) || !validAPTToken(channel.Component) || !domain.ValidDebianArchitecture(channel.Architecture) {
		return domain.RepositoryIndex{}, nil, false
	}
	if len(cached.SignedRelease) == 0 || len(cached.SignedRelease) > 8<<20 || len(cached.IndexFiles) == 0 || len(cached.IndexFiles) > 4 {
		return domain.RepositoryIndex{}, nil, false
	}
	ctx := context.Background()
	var releaseRaw []byte
	switch cached.ReleaseKind {
	case "inrelease":
		if err := VerifyAPTInReleaseSignature(ctx, cached.SignedRelease, channel); err != nil {
			return domain.RepositoryIndex{}, nil, false
		}
		extracted, err := extractClearsignedPayload(cached.SignedRelease)
		if err != nil {
			return domain.RepositoryIndex{}, nil, false
		}
		releaseRaw = extracted
	case "release":
		if len(cached.ReleaseSignature) == 0 || len(cached.ReleaseSignature) > 1<<20 {
			return domain.RepositoryIndex{}, nil, false
		}
		if err := VerifyAPTReleaseSignature(ctx, cached.SignedRelease, cached.ReleaseSignature, channel); err != nil {
			return domain.RepositoryIndex{}, nil, false
		}
		releaseRaw = cached.SignedRelease
	default:
		return domain.RepositoryIndex{}, nil, false
	}
	release, err := ParseAPTRelease(string(releaseRaw))
	if err != nil || ValidateReleaseFreshness(release, now) != nil {
		return domain.RepositoryIndex{}, nil, false
	}
	if len(release.Components) > 0 && !containsString(release.Components, channel.Component) {
		return domain.RepositoryIndex{}, nil, false
	}
	if len(release.Architectures) > 0 && !containsString(release.Architectures, channel.Architecture) {
		return domain.RepositoryIndex{}, nil, false
	}
	if validateReleaseSuite(release, channel.Distribution) != nil {
		return domain.RepositoryIndex{}, nil, false
	}
	result := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{}, Debian: true}
	identityHash := indexIdentityHasher()
	var decodedFiles []snapshotArchFile
	loadedNative := false
	seenArch := map[string]bool{}
	for _, file := range cached.IndexFiles {
		if file.Architecture == "" || !domain.ValidDebianArchitecture(file.Architecture) || seenArch[file.Architecture] {
			return domain.RepositoryIndex{}, nil, false
		}
		seenArch[file.Architecture] = true
		algo, digest, listed := release.releaseDigestFor(file.Path)
		if !listed || int64(len(file.Data)) != digest.Size || int64(len(file.Data)) > maxAPTIndexCompressed {
			return domain.RepositoryIndex{}, nil, false
		}
		if digestHex(algo, file.Data) != digestValue(algo, digest) {
			return domain.RepositoryIndex{}, nil, false
		}
		switch file.Kind {
		case "gz", "bz2", "plain", "xz", "zst":
		default:
			return domain.RepositoryIndex{}, nil, false
		}
		decoded, err := decompressAPTIndex(ctx, file.Data, file.Kind)
		if err != nil {
			return domain.RepositoryIndex{}, nil, false
		}
		indexIdentityAdd(identityHash, file.Architecture, decoded)
		decodedFiles = append(decodedFiles, snapshotArchFile{Arch: file.Architecture, Data: decoded})
		entries, err := ParseAPTPackages(decoded)
		if err != nil {
			return domain.RepositoryIndex{}, nil, false
		}
		if err := mergeAPTEntries(&result, entries, channel.Architecture); err != nil {
			return domain.RepositoryIndex{}, nil, false
		}
		if file.Architecture == channel.Architecture {
			loadedNative = true
		}
	}
	if !loadedNative {
		return domain.RepositoryIndex{}, nil, false
	}
	result.IndexIdentity = indexIdentitySum(identityHash)
	BuildProvidesIndex(&result)
	return result, decodedFiles, true
}

// SaveRepositoryIndexToDiskCache persists a repository index to disk.
// Note: this writes no verification material, so LoadRepositoryIndexFromDiskCache
// treats such an entry as a miss and refetches (SEC-02). Verified fetches go
// through saveVerifiedRepositoryIndexToDiskCache from LoadRepositoryIndex.
func SaveRepositoryIndexToDiskCache(cacheDir string, channel domain.Channel, index domain.RepositoryIndex) {
	// Legacy writer: kept only so callers/tests can seed a pre-SEC-02 style
	// cache entry. Such entries are always misses on load (no verification
	// material); the verified path below omits Packages entirely (PERF-05).
	packages, _ := json.Marshal(index.Packages)
	// Best-effort seeding helper (tests/legacy callers only): the
	// production LoadRepositoryIndex path surfaces save failures as a
	// warning; this legacy writer deliberately stays void.
	_ = saveCachedRepositoryIndex(cacheDir, channel, cachedRepositoryIndex{
		ChannelURL: channel.URL,
		Keyring:    ChannelKeyringPath(channel),
		FetchedAt:  time.Now().UTC(),
		Debian:     index.Debian,
		Packages:   packages,
	})
}

func saveVerifiedRepositoryIndexToDiskCache(cacheDir string, channel domain.Channel, index domain.RepositoryIndex, material *verifiedIndexMaterial) error {
	if material == nil {
		return nil
	}
	// PERF-05: Packages is deliberately omitted. Verified hits re-parse
	// IndexFiles after re-verification, so writing the parsed map as JSON
	// only added a full extra marshal copy and a much larger cache file
	// that every subsequent load used to unmarshal and discard. Readers
	// that understand the SEC-02 verification material ignore Packages
	// anyway, so both old (SEC-02) and new binaries read this cache via
	// IndexFiles; only pre-SEC-02 binaries (which trusted Packages and
	// cannot verify v2 material) would see an empty index on downgrade,
	// within the 15-minute TTL of a disposable cache.
	return saveCachedRepositoryIndex(cacheDir, channel, cachedRepositoryIndex{
		ChannelURL:       channel.URL,
		Keyring:          ChannelKeyringPath(channel),
		FetchedAt:        time.Now().UTC(),
		Debian:           index.Debian,
		ReleaseKind:      material.Kind,
		SignedRelease:    material.SignedRelease,
		ReleaseSignature: material.ReleaseSignature,
		IndexFiles:       material.Files,
	})
}

// saveCachedRepositoryIndex persists cached to the disk cache and reports
// every failure to its caller (QUAL-11: previously the Chmod and the
// AtomicWriteFile errors were discarded with `_ =`, so a cache that
// could never be written failed invisibly on every fetch). Callers in
// the fetch path treat the cache as best-effort — a disposable,
// TTL-bound optimization over an already-successful fetch — so they
// warn instead of failing the operation.
func saveCachedRepositoryIndex(cacheDir string, channel domain.Channel, cached cachedRepositoryIndex) error {
	if cacheDir == "" {
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	// Tighten a pre-existing cache dir (legacy caches were created 0755).
	if err := os.Chmod(cacheDir, 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(cached)
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(repositoryDiskCachePath(cacheDir, channel), payload, 0o600)
}

// LoadRepositoryIndex loads a repository index, consulting and updating the disk cache per opts.
func LoadRepositoryIndex(ctx context.Context, channel domain.Channel, opts CacheOptions) (domain.RepositoryIndex, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Lane A (P1-1): per-channel budget. ctx was not previously wrapped
	// at this layer, but it is plumbed through every fetch below, so
	// one dead channel now costs at most channelLoadTimeout of a
	// sequential search/resolve instead of stacking per-fetch stalls.
	ctx, cancel := context.WithTimeout(ctx, channelLoadTimeout)
	defer cancel()
	// Snowpkg channels use the short-TTL signed disk cache when opts
	// carries a cache dir; see LoadSnowpkgIndexWithOptions.
	if IsSnowpkgChannel(channel) {
		return LoadSnowpkgIndexWithOptions(ctx, channel, opts)
	}
	if opts.CacheDir != "" && !opts.ForceRefresh {
		if index, decoded, ok := loadRepositoryIndexFromDiskCache(opts.CacheDir, channel); ok {
			// LOCK-P1: persist the index snapshot on cache hits too
			// (gated like cache writes), so a disk-cached index still
			// lands in the content-addressed snapshot store.
			if !opts.DryRun {
				if err := persistAPTIndexSnapshot(opts.CacheDir, index, decoded); err != nil {
					console.RenderWarningTree(os.Stderr, fmt.Sprintf("could not save index snapshot for %s: %v", channel.Name, err), "", "", console.ColorsEnabled(os.Stderr))
				}
			}
			return index, nil
		}
	}
	index, material, err := loadAPTIndexVerified(ctx, channel)
	if err != nil {
		return domain.RepositoryIndex{}, err
	}
	if opts.CacheDir != "" && !opts.DryRun {
		// Best-effort cache (QUAL-11): the fetch already succeeded, so
		// a cache-write failure warns on stderr but never fails the
		// operation or changes its result.
		// Scope note (QUAL-11 police V3): this bare stderr write is
		// intentionally local to the apt layer -- it bypasses NO_COLOR
		// and --json conventions like the pre-existing stanza warning
		// in apt.go. The config-layer warning sink cannot be reused
		// here without inverting layering (repository -> config);
		// apt must not import cli (cycle). The "single renderer"
		// claim in internal/config applies to the config layer only.
		if err := saveVerifiedRepositoryIndexToDiskCache(opts.CacheDir, channel, index, material); err != nil {
			console.RenderWarningTree(os.Stderr, fmt.Sprintf("could not save repository cache for %s: %v", channel.Name, err), "", "", console.ColorsEnabled(os.Stderr))
		}
		// LOCK-P1: persist the content-addressed index snapshot at
		// load time (same gating), so every consulted index is
		// available for locked resolution by identity.
		if material != nil {
			if err := persistAPTIndexSnapshot(opts.CacheDir, index, material.Decoded); err != nil {
				console.RenderWarningTree(os.Stderr, fmt.Sprintf("could not save index snapshot for %s: %v", channel.Name, err), "", "", console.ColorsEnabled(os.Stderr))
			}
		}
	}
	return index, nil
}

// ResolveRepositoryFile safely resolves a repository-relative package file path against baseURL.
// INT-09(5): percent-encoded Filename segments (e.g. %20, non-ASCII) are
// accepted. Decoding happens segment-wise on the raw string before
// joining (see decodeRelativePathSegments), so %2F never becomes a path
// separator and encoded "." / ".." are rejected; the resolved URL is
// re-encoded with url.PathEscape per segment. The previous check
// (strings.Contains(ref.Path, "%")) operated on url.Parse's already-
// decoded Path, so it both rejected literal '%' and silently let %2F
// through as '/'.
func ResolveRepositoryFile(baseURL, file string) (string, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return "", apperrors.New("invalid_repository", "invalid repository base URL")
	}
	trimmed := strings.TrimSpace(file)
	// Reject absolute URLs, scheme-relative refs, and query/fragment
	// smuggling on the raw string before segment decoding.
	if err := func() error {
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			return fmt.Errorf("unsafe")
		}
		parsed, parseErr := url.Parse(trimmed)
		if parseErr != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Scheme != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
			return fmt.Errorf("unsafe")
		}
		return nil
	}(); err != nil {
		return "", apperrors.New("invalid_repository", "package filename must be a safe repository-relative path")
	}
	segments, segErr := decodeRelativePathSegments(trimmed)
	if segErr != nil {
		return "", apperrors.New("invalid_repository", "package filename must be a safe repository-relative path")
	}
	escaped := make([]string, len(segments))
	for i, seg := range segments {
		escaped[i] = url.PathEscape(seg)
	}
	ref := &url.URL{Path: strings.Join(segments, "/"), RawPath: strings.Join(escaped, "/")}
	resolved := base.ResolveReference(ref)
	if !strings.EqualFold(resolved.Host, base.Host) || resolved.Scheme != base.Scheme || !strings.HasPrefix(resolved.Path, base.Path) {
		return "", apperrors.New("invalid_repository", "package URL must remain inside the repository origin and path")
	}
	return resolved.String(), nil
}

// RepositoryChannel finds a named channel in settings.
func RepositoryChannel(settings domain.Settings, name string) (domain.Channel, bool) {
	for _, ch := range settings.Channels {
		if ch.Name == name {
			return ch, true
		}
	}
	return domain.Channel{}, false
}

// RepositoryIndexCacheKey computes a stable cache key for a channel.
func RepositoryIndexCacheKey(channel domain.Channel) string {
	channel = domain.DefaultChannel(channel)
	return strings.Join([]string{channel.Name, channel.URL, channel.Distribution, channel.Component, channel.Architecture, ChannelKeyringPath(channel), channel.Format}, "\x00")
}

// LoadRepositoryIndexCached loads a repository index using an in-memory cache and disk cache options.
func LoadRepositoryIndexCached(ctx context.Context, channel domain.Channel, opts CacheOptions, cache map[string]domain.RepositoryIndex) (domain.RepositoryIndex, error) {
	if cache != nil {
		key := RepositoryIndexCacheKey(channel)
		if index, exists := cache[key]; exists {
			return index, nil
		}
		index, err := LoadRepositoryIndex(ctx, channel, opts)
		if err != nil {
			return domain.RepositoryIndex{}, err
		}
		cache[key] = index
		return index, nil
	}
	return LoadRepositoryIndex(ctx, channel, opts)
}

// OrderedChannels returns settings.Channels with preferred (if present) first.
func OrderedChannels(settings domain.Settings, preferred string) []domain.Channel {
	ordered := make([]domain.Channel, 0, len(settings.Channels))
	if preferred != "" {
		if ch, ok := RepositoryChannel(settings, preferred); ok {
			ordered = append(ordered, ch)
		}
	}
	for _, ch := range settings.Channels {
		if ch.Name != preferred {
			ordered = append(ordered, ch)
		}
	}
	return ordered
}

// LookupRepositoryVersion finds an exact or version-equivalent entry in versions.
func LookupRepositoryVersion(versions map[string]domain.RepositoryVersion, wanted string) (domain.RepositoryVersion, string, bool) {
	if entry, ok := versions[wanted]; ok {
		return entry, wanted, true
	}
	candidates := make([]string, 0, len(versions))
	for candidate := range versions {
		candidates = append(candidates, candidate)
	}
	sort.Strings(candidates)
	for _, candidate := range candidates {
		if version.Equal(candidate, wanted) {
			return versions[candidate], candidate, true
		}
	}
	return domain.RepositoryVersion{}, "", false
}

// LatestRepositoryVersion returns the highest-versioned entry in versions.
func LatestRepositoryVersion(versions map[string]domain.RepositoryVersion) (domain.RepositoryVersion, string, bool) {
	if len(versions) == 0 {
		return domain.RepositoryVersion{}, "", false
	}
	versionNames := make([]string, 0, len(versions))
	for ver := range versions {
		versionNames = append(versionNames, ver)
	}
	best := versionNames[0]
	for _, candidate := range versionNames[1:] {
		var cmp int
		var err error
		if versions[candidate].Debian || versions[best].Debian {
			cmp, err = version.CompareDebian(candidate, best)
		} else {
			cmp, err = version.Compare(candidate, best)
		}
		if err == nil && cmp > 0 {
			best = candidate
		}
	}
	return versions[best], best, true
}

// FindRepositoryVersionCached finds a specific version or "latest" across ordered channels.
func FindRepositoryVersionCached(ctx context.Context, settings domain.Settings, requestedName, wantedVersion, preferred string, opts CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	ordered := OrderedChannels(settings, preferred)
	if preferred != "" {
		channel, ok := RepositoryChannel(settings, preferred)
		if !ok {
			return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("channel_not_found", preferred)
		}
		// An explicit repository is a constraint, not merely a preference.
		ordered = []domain.Channel{channel}
	}
	var lastErr error
	sawValidIndex := false
	sawPackage := false
	availableVersions := []string{}
	for _, ch := range ordered {
		index, err := LoadRepositoryIndexCached(ctx, ch, opts, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawValidIndex = true
		versions := index.Packages[version.NormalizeDebianPackageName(requestedName)]
		if len(versions) > 0 {
			sawPackage = true
		}
		for ver := range versions {
			availableVersions = append(availableVersions, ver)
		}
		var entry domain.RepositoryVersion
		var candidate string
		var ok bool
		if strings.EqualFold(wantedVersion, "latest") {
			entry, candidate, ok = LatestRepositoryVersion(versions)
		} else {
			entry, candidate, ok = LookupRepositoryVersion(versions, wantedVersion)
		}
		if ok {
			return ch.Name, ch, candidate, entry, nil
		}
	}
	if lastErr != nil && !sawValidIndex {
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, lastErr
	}
	detail := requestedName + " " + wantedVersion
	if !sawPackage {
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("package_not_found", requestedName)
	}
	if len(availableVersions) > 0 {
		sort.Strings(availableVersions)
		if len(availableVersions) > 5 {
			availableVersions = availableVersions[len(availableVersions)-5:]
		}
		detail += "; available: " + strings.Join(availableVersions, ", ")
	} else {
		detail += "; package not found in configured channels"
	}
	return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("version_not_found", detail)
}

// SelectRepositoryVersionCached selects the highest version satisfying constraint across ordered channels.
func SelectRepositoryVersionCached(ctx context.Context, settings domain.Settings, name, constraint, preferred string, opts CacheOptions, cache map[string]domain.RepositoryIndex) (string, domain.Channel, string, domain.RepositoryVersion, error) {
	type candidate struct {
		repo    string
		channel domain.Channel
		version string
		entry   domain.RepositoryVersion
	}
	var stable, prerelease []candidate
	var lastErr error
	sawValidIndex := false
	for _, ch := range OrderedChannels(settings, preferred) {
		index, err := LoadRepositoryIndexCached(ctx, ch, opts, cache)
		if err != nil {
			lastErr = err
			continue
		}
		sawValidIndex = true
		key := version.NormalizeDebianPackageName(name)
		versions := index.Packages[key]
		virtual := len(versions) == 0
		type versionedEntry struct {
			ver     string
			entry   domain.RepositoryVersion
			checked string // version tested against constraint
		}
		var entries []versionedEntry
		if !virtual {
			for ver, entry := range versions {
				entries = append(entries, versionedEntry{ver: ver, entry: entry, checked: ver})
			}
		} else {
			// Virtual package: a constraint is tested against the version
			// a provider declares in Provides for this name (Debian
			// policy), never against the provider's own version. An
			// unversioned Provides satisfies only an unversioned
			// constraint. Consider every provider, not just the first.
			providerSet := map[string]bool{}
			for _, provider := range index.Provides[key] {
				providerSet[provider] = true
			}
			for pkgKey, pkgVersions := range index.Packages {
				if providerSet[pkgKey] {
					continue
				}
				for _, entry := range pkgVersions {
					if _, found := providedVersionFor(entry, key); found {
						providerSet[pkgKey] = true
						break
					}
				}
			}
			providers := make([]string, 0, len(providerSet))
			for provider := range providerSet {
				providers = append(providers, provider)
			}
			sort.Strings(providers)
			for _, provider := range providers {
				for ver, entry := range index.Packages[provider] {
					provided, found := providedVersionFor(entry, key)
					if !found {
						continue
					}
					if strings.TrimSpace(constraint) != "" && provided == "" {
						continue
					}
					entries = append(entries, versionedEntry{ver: ver, entry: entry, checked: provided})
				}
			}
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].ver < entries[j].ver })
		for _, cand := range entries {
			ver := cand.ver
			ok, err := version.Satisfies(cand.checked, constraint)
			if err != nil || !ok {
				continue
			}
			item := candidate{repo: ch.Name, channel: ch, version: ver, entry: cand.entry}
			if !item.entry.Debian && version.IsPEP440Prerelease(ver) {
				prerelease = append(prerelease, item)
			} else {
				stable = append(stable, item)
			}
		}
	}
	candidates := stable
	if version.SpecifierRequestsPrerelease(constraint) {
		candidates = append(append([]candidate{}, stable...), prerelease...)
	} else if len(candidates) == 0 {
		candidates = prerelease
	}
	if len(candidates) == 0 {
		if lastErr != nil && !sawValidIndex {
			return "", domain.Channel{}, "", domain.RepositoryVersion{}, lastErr
		}
		return "", domain.Channel{}, "", domain.RepositoryVersion{}, apperrors.New("dependency_not_found", name+constraint)
	}
	selected := candidates[0]
	for _, item := range candidates[1:] {
		var cmp int
		var err error
		if item.entry.Debian || selected.entry.Debian {
			cmp, err = version.CompareDebian(item.version, selected.version)
		} else {
			cmp, err = version.Compare(item.version, selected.version)
		}
		if err == nil && cmp > 0 {
			selected = item
		}
	}
	return selected.repo, selected.channel, selected.version, selected.entry, nil
}
