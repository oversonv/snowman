package spkg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/debuglog"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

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
	req.Header.Set("User-Agent", "Snowman SPKG repository client")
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
	req.Header.Set("User-Agent", "Snowman SPKG repository client")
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
