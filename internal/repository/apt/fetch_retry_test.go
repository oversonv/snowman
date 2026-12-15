package apt

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

// disableFetchRetryDelay zeroes the production backoff for a test.
func disableFetchRetryDelay(t *testing.T) {
	t.Helper()
	orig := fetchRetryDelay
	fetchRetryDelay = func(int) time.Duration { return 0 }
	t.Cleanup(func() { fetchRetryDelay = orig })
}

// BUG-10: a server advertising a huge Content-Length but sending almost
// nothing must not make fetchOnce pre-allocate the advertised size.
// The handler flushes headers + 1 byte then stalls; the client context
// times out while the body read is blocked, by which time any Grow from
// Content-Length has already happened.
func TestFetchOnceHugeContentLengthDoesNotPreallocate(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(64<<20))
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write([]byte("x"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := fetchOnce(ctx, repositoryHTTPClient, server.URL+"/Packages.gz", 128<<20, nil)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("stalled fetch must fail when context times out")
	}
	delta := after.TotalAlloc - before.TotalAlloc
	if delta > 16<<20 {
		t.Fatalf("fetch allocated %d bytes before body arrived for 64MiB Content-Length; want <=16MiB (pre-allocation must be capped)", delta)
	}
}

func TestFetchRetryCountsByStatus(t *testing.T) {
	disableFetchRetryDelay(t)
	cases := []struct {
		name       string
		status     int
		wantReqs   int32
		wantErrSub string
	}{
		{"notfound", http.StatusNotFound, 1, "not found"},
		{"badrequest", http.StatusBadRequest, 1, "HTTP 400"},
		{"servererror", http.StatusInternalServerError, 4, "HTTP 500"},
		{"toomany", http.StatusTooManyRequests, 4, "HTTP 429"},
		{"ok", http.StatusOK, 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				count.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("body"))
			}))
			defer server.Close()
			data, err := FetchBytesLimited(context.Background(), server.URL+"/x", 1<<20)
			if tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("status %d: unexpected error %v", tc.status, err)
				}
				if string(data) != "body" {
					t.Fatalf("status %d: data = %q", tc.status, data)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Fatalf("status %d: err = %v, want containing %q", tc.status, err, tc.wantErrSub)
				}
			}
			if got := count.Load(); got != tc.wantReqs {
				t.Fatalf("status %d: requests = %d, want %d", tc.status, got, tc.wantReqs)
			}
		})
	}
}

type fetchTimeoutNetError struct{}

func (fetchTimeoutNetError) Error() string   { return "i/o timeout" }
func (fetchTimeoutNetError) Timeout() bool   { return true }
func (fetchTimeoutNetError) Temporary() bool { return true }

// BUG-10 retry taxonomy: permanent classes (TLS verification, redirect
// rejections, DNS NXDOMAIN, plain-HTTP-to-HTTPS) must never be retried,
// even when wrapped the way client.Do presents them; transient classes
// (timeout, temporary DNS failure, deadline) stay retryable.
func TestFetchErrorRetryClassification(t *testing.T) {
	permanent := []error{
		&url.Error{Op: "Get", URL: "https://x/", Err: x509.UnknownAuthorityError{}},
		&url.Error{Op: "Get", URL: "https://x/", Err: x509.CertificateInvalidError{Reason: x509.Expired}},
		&url.Error{Op: "Get", URL: "https://x/", Err: x509.HostnameError{Host: "x"}},
		&url.Error{Op: "Get", URL: "https://x/", Err: &net.DNSError{IsNotFound: true}},
		&url.Error{Op: "Get", URL: "https://x/", Err: tls.RecordHeaderError{}},
		&url.Error{Op: "Get", URL: "https://x/", Err: &redirectRejectedError{msg: "cross-origin repository redirect was rejected"}},
		&url.Error{Op: "Get", URL: "ftp://x/", Err: errors.New("unsupported protocol scheme \"ftp\"")},
	}
	for i, err := range permanent {
		if isRetryableFetchError(&retryableFetchError{err: err}) {
			t.Fatalf("permanent[%d] (%v) classified retryable", i, err)
		}
		classified := classifyFetchError(err)
		appErr, ok := apperrors.As(classified)
		if !ok || appErr.Code != "request_error" {
			t.Fatalf("permanent[%d] classified as %v, want request_error AppError", i, classified)
		}
		if !strings.Contains(appErr.Detail, err.Error()) && appErr.Detail != err.Error() {
			t.Fatalf("permanent[%d] detail = %q, want underlying %q", i, appErr.Detail, err.Error())
		}
	}
	transient := []error{
		&url.Error{Op: "Get", URL: "http://x/", Err: &net.OpError{Op: "dial", Err: fetchTimeoutNetError{}}},
		&url.Error{Op: "Get", URL: "http://x/", Err: &net.DNSError{IsTemporary: true}},
		context.DeadlineExceeded,
		errors.New("connection reset by peer"),
		io.ErrUnexpectedEOF,
	}
	for i, err := range transient {
		if !isRetryableFetchError(&retryableFetchError{err: err}) {
			t.Fatalf("transient[%d] (%v) classified non-retryable", i, err)
		}
	}
	if got := classifyFetchError(context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("canceled classified as %v, want context.Canceled", got)
	}
}

// fetchStatusError taxonomy + final-error preservation.
func TestFetchStatusErrorClassification(t *testing.T) {
	for _, status := range []int{408, 429, 500, 502, 503} {
		err := fetchStatusError(status, "http://x/p")
		if !isRetryableFetchError(err) {
			t.Fatalf("status %d not retryable", status)
		}
		final := exhaustedFetchError(err)
		appErr, ok := apperrors.As(final)
		if !ok || appErr.Code != "http_error" {
			t.Fatalf("status %d exhausted = %v, want http_error AppError", status, final)
		}
	}
	for _, status := range []int{400, 401, 403, 404, 410} {
		if isRetryableFetchError(fetchStatusError(status, "http://x/p")) {
			t.Fatalf("status %d classified retryable", status)
		}
	}
	// Transport exhausted form preserved: request_error + underlying detail.
	final := exhaustedFetchError(&retryableFetchError{err: errors.New("dial boom")})
	appErr, ok := apperrors.As(final)
	if !ok || appErr.Code != "request_error" || appErr.Detail != "dial boom" {
		t.Fatalf("transport exhausted = %v, want request_error(dial boom)", final)
	}
}

// BUG-10: cross-origin redirect rejection is permanent: exactly one
// request to the origin, same rejection message as before.
func TestFetchCrossOriginRedirectNotRetried(t *testing.T) {
	disableFetchRetryDelay(t)
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("unexpected"))
	}))
	defer foreign.Close()
	var count atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		http.Redirect(w, r, foreign.URL+"/Release", http.StatusFound)
	}))
	defer origin.Close()
	_, err := FetchBytesLimited(context.Background(), origin.URL+"/Release", 1024)
	if err == nil || !strings.Contains(err.Error(), "cross-origin") {
		t.Fatalf("cross-origin redirect was not rejected: %v", err)
	}
	if got := count.Load(); got != 1 {
		t.Fatalf("origin requests = %d, want 1 (no retry on redirect rejection)", got)
	}
}

type countingListener struct {
	net.Listener
	count *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.count.Add(1)
	}
	return conn, err
}

// BUG-10: TLS certificate verification failure is permanent: exactly one
// TCP/TLS handshake attempt, certificate error preserved.
func TestFetchTLSCertificateErrorNotRetried(t *testing.T) {
	disableFetchRetryDelay(t)
	var accepts atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("unexpected"))
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = countingListener{Listener: ln, count: &accepts}
	server.StartTLS()
	defer server.Close()

	_, err = FetchBytesLimited(context.Background(), server.URL+"/x", 1024)
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("TLS fetch err = %v, want certificate verification error", err)
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("TLS handshake connections = %d, want 1 (no retry on cert failure)", got)
	}
}

// BUG-10: huge Content-Length with a short body is a clean (retryable,
// then final) unexpected-EOF error, not a hang/OOM; honest bodies larger
// than the pre-allocation cap still fetch intact.
func TestFetchHugeContentLengthShortBodyCleanError(t *testing.T) {
	disableFetchRetryDelay(t)
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.Header().Set("Content-Length", fmt.Sprint(10<<20))
		_, _ = w.Write([]byte("short"))
	}))
	defer server.Close()
	_, err := FetchBytesLimited(context.Background(), server.URL+"/Packages.gz", 128<<20)
	if err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("huge-CL short-body err = %v, want unexpected EOF", err)
	}
	if got := count.Load(); got != 4 {
		t.Fatalf("requests = %d, want 4 (unexpected EOF stays retryable)", got)
	}

	big := make([]byte, 2<<20)
	for i := range big {
		big[i] = byte(i % 251)
	}
	honest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(big)
	}))
	defer honest.Close()
	got, err := FetchBytesLimited(context.Background(), honest.URL+"/Packages.gz", 128<<20)
	if err != nil {
		t.Fatalf("honest 2MiB fetch: %v", err)
	}
	if len(got) != len(big) || got[12345] != big[12345] || got[len(got)-1] != big[len(big)-1] {
		t.Fatalf("honest 2MiB fetch returned %d bytes, content mismatch", len(got))
	}
}

// BUG-10 on the PERF-03 streaming path: transient statuses retry (4
// requests, temp removed each attempt), permanent statuses do not.
func TestFetchToFileRetryCountsByStatus(t *testing.T) {
	disableFetchRetryDelay(t)
	for _, tc := range []struct {
		status   int
		wantReqs int32
	}{
		{http.StatusNotFound, 1},
		{http.StatusInternalServerError, 4},
	} {
		var count atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte("body"))
		}))
		before := downloadTempSnapshot(t)
		_, err := FetchToFileLimitedWithProgress(context.Background(), server.URL+"/pkg.deb", 1<<20, nil)
		server.Close()
		if err == nil {
			t.Fatalf("status %d: want error", tc.status)
		}
		if got := count.Load(); got != tc.wantReqs {
			t.Fatalf("status %d: requests = %d, want %d", tc.status, got, tc.wantReqs)
		}
		for path := range downloadTempSnapshot(t) {
			if !before[path] {
				t.Fatalf("status %d: leaked temp file %s", tc.status, path)
			}
		}
	}
}
