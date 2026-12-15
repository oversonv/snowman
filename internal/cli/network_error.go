package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"
	"syscall"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

// errRedirectRejected marks every githubRedirectPolicy rejection branch so
// transport failures caused by the redirect policy classify as
// redirect_rejected instead of a generic network error. The wrapped text
// (which may name the untrusted host) is for the debug log only; the
// user-facing detail is a fixed template that never echoes it.
var errRedirectRejected = errors.New("self-update redirect rejected")

// classifyPhase values for classifyNetworkErrorPhase. The empty phase is a
// connect/header transport error; phaseBodyRead is used for errors returned
// while reading a response body (SG1: the body-read "interrupted" template
// is reachable only via this phase, since a plain (err, host) signature
// cannot distinguish it from a connect failure).
const (
	phaseTransport = ""
	phaseBodyRead  = "body-read"
)

var validHostPattern = regexp.MustCompile(`^[a-z0-9.-]+$`)

// requestHost extracts the hostname from a URL we built ourselves, for use
// in user-facing detail templates. It never parses error text and never
// returns userinfo, ports, or query data. Hosts outside [a-z0-9.-] (or any
// parse failure) yield "", which selects the host-less detail fallbacks.
func requestHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || !validHostPattern.MatchString(host) {
		return ""
	}
	return host
}

// assetBasename returns the final path segment of a URL we built (query
// stripped by construction), or "" when it is "/" or ".".
func assetBasename(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	if base == "/" || base == "." || base == "" {
		return ""
	}
	return base
}

// classifyNetworkError maps a transport error to (code, safe detail). host
// is the pre-sanitised request hostname (see requestHost); "" is allowed
// and selects the host-less detail fallbacks. Callers must not call it for
// context.Canceled errors (see classifiedTransportError).
func classifyNetworkError(err error, host string) (string, string) {
	return classifyNetworkErrorPhase(err, host, phaseTransport)
}

// classifyNetworkErrorPhase is classifyNetworkError with an operation
// phase. phaseBodyRead yields the "download was interrupted" template for
// mid-body read failures (after the redirect and timeout checks, which
// remain more specific). SG1 resolution.
func classifyNetworkErrorPhase(err error, host string, phase string) (string, string) {
	// 1. Redirect policy rejection.
	if errors.Is(err, errRedirectRejected) {
		return "redirect_rejected", "GitHub redirected the request to an unexpected address"
	}
	// 2. Timeout (before DNS so a timed-out lookup reports timeout).
	if isTimeoutError(err) {
		return "timeout", hostClause("No answer from %s in time", "No answer in time", host)
	}
	// Body-read interruption (SG1): reachable only with the phase flag.
	if phase == phaseBodyRead {
		return "network_error", hostClause("The download from %s was interrupted", "The download was interrupted", host)
	}
	// 3. DNS.
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "network_error", hostClause("DNS lookup for %s failed", "DNS lookup failed", host)
	}
	// 4. TLS (typed first, then a category-only text fallback).
	if isTLSError(err) {
		return "network_error", hostClause("Certificate check failed for %s", "Certificate check failed", host)
	}
	// 5. Connection refused.
	if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(safeHTTPErrorText(err), "connection refused") {
		return "network_error", hostClause("The connection to %s was refused", "The connection was refused", host)
	}
	// 6. Reset/EOF/unexpected-EOF/EPIPE and 7. everything else (including
	// generic transport failures): generic connect failure.
	return "network_error", hostClause("Could not connect to %s", "Could not connect", host)
}

func hostClause(withHost, withoutHost, host string) string {
	if host == "" {
		return withoutHost
	}
	return fmt.Sprintf(withHost, host)
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsTimeout {
		return true
	}
	var timeoutErr interface{ Timeout() bool }
	if errors.As(err, &timeoutErr) && timeoutErr.Timeout() {
		return true
	}
	return false
}

func isTLSError(err error) bool {
	var hostnameErr x509.HostnameError
	if errors.As(err, &hostnameErr) {
		return true
	}
	var invalidErr x509.CertificateInvalidError
	if errors.As(err, &invalidErr) {
		return true
	}
	var authorityErr x509.UnknownAuthorityError
	if errors.As(err, &authorityErr) {
		return true
	}
	var headerErr *tls.RecordHeaderError
	if errors.As(err, &headerErr) {
		return true
	}
	// Category-selection fallback only: the matched text is never copied
	// into the detail.
	text := strings.ToLower(safeHTTPErrorText(err))
	return strings.Contains(text, "x509:") || strings.Contains(text, "tls:") || strings.Contains(text, "certificate")
}

// classifiedTransportError converts a transport failure into a coded
// AppError whose Detail is the safe classifier template and whose Cause is
// the original error (debug log only). context.Canceled passes through
// unwrapped so reportError's "Interrupted." + exit 130 path applies.
func classifiedTransportError(err error, host, phase string) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	code, detail := classifyNetworkErrorPhase(err, host, phase)
	return apperrors.Wrap(code, detail, err)
}

// requestBuildErrorDetail builds the io_error detail for a request that
// could not be constructed. rawURL is the URL we attempted to build.
func requestBuildErrorDetail(rawURL string) string {
	return hostClause("Could not build the request to %s", "Could not build the request", requestHost(rawURL))
}

// httpStatusDetail builds the safe detail for a non-200 response. When
// asset != "" the detail names the asset; otherwise it names the host.
// SG6 resolution: when both are empty the detail is just "HTTP <code>".
func httpStatusDetail(statusCode int, asset, host string) string {
	if asset != "" {
		return fmt.Sprintf("HTTP %d for %s", statusCode, asset)
	}
	if host != "" {
		return fmt.Sprintf("HTTP %d from %s", statusCode, host)
	}
	return fmt.Sprintf("HTTP %d", statusCode)
}

func statusErrorCode(statusCode int) string {
	if statusCode == httpStatusNotFound {
		return "not_found"
	}
	return "http_error"
}

const httpStatusNotFound = 404

// httpStatusError builds the coded error for a non-200 response at a
// download site (asset form, falling back to the host form).
func httpStatusError(statusCode int, rawURL string) error {
	detail := httpStatusDetail(statusCode, assetBasename(rawURL), requestHost(rawURL))
	return appError(statusErrorCode(statusCode), detail)
}

// httpStatusErrorFromHost builds the coded error for a non-200 response at
// a host-detail site (the latest-release fetch).
func httpStatusErrorFromHost(statusCode int, host string) error {
	return appError(statusErrorCode(statusCode), httpStatusDetail(statusCode, "", host))
}
