package cli

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"

	"crypto/x509"
)

// timeoutStub is a net.Error with Timeout() == true (A6).
type timeoutStub struct{}

func (timeoutStub) Error() string   { return "i/o timeout" }
func (timeoutStub) Timeout() bool   { return true }
func (timeoutStub) Temporary() bool { return true }

var _ net.Error = timeoutStub{}

func TestClassifyNetworkError(t *testing.T) {
	const host = "api.github.com"
	// NB: the sanctioned DNS template contains the word "lookup"; the
	// forbidden raw form is "lookup <host>: no such host".
	forbidden := []string{"dial tcp", "140.82.121.6", ":443", "no such host", ": lookup", "x509:", `Get "`, "SECRET"}
	cases := []struct {
		name   string
		err    error
		host   string
		code   string
		detail string
	}{
		{"DNSNotFound", &url.Error{Op: "Get", Err: &net.OpError{Op: "dial", Err: &net.DNSError{Name: host, IsNotFound: true}}}, host, "network_error", "DNS lookup for api.github.com failed"},
		{"DNSTimeout", &url.Error{Err: &net.DNSError{Name: host, IsTimeout: true}}, host, "timeout", "No answer from api.github.com in time"},
		{"DeadlineExceeded", &url.Error{Err: fmt.Errorf("dial: %w", context.DeadlineExceeded)}, host, "timeout", "No answer from api.github.com in time"},
		{"NetErrorTimeout", &url.Error{Err: timeoutStub{}}, host, "timeout", "No answer from api.github.com in time"},
		{"TLSHostname", &url.Error{Err: x509.HostnameError{Host: host}}, host, "network_error", "Certificate check failed for api.github.com"},
		{"TLSTextFallback", stderrors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), host, "network_error", "Certificate check failed for api.github.com"},
		{"Refused", &url.Error{Err: fmt.Errorf("dial tcp 140.82.121.6:443: %w", syscall.ECONNREFUSED)}, host, "network_error", "The connection to api.github.com was refused"},
		{"RefusedText", stderrors.New("dial tcp 140.82.121.6:443: connect: connection refused"), host, "network_error", "The connection to api.github.com was refused"},
		{"Reset", &url.Error{Err: fmt.Errorf("read: %w", syscall.ECONNRESET)}, host, "network_error", "Could not connect to api.github.com"},
		{"UnexpectedEOF", &url.Error{Err: fmt.Errorf("read: %w", io.ErrUnexpectedEOF)}, host, "network_error", "Could not connect to api.github.com"},
		{"Generic", stderrors.New("boom"), host, "network_error", "Could not connect to api.github.com"},
		{"RedirectRejected", &url.Error{Err: fmt.Errorf("%w: host evil.example", errRedirectRejected)}, host, "redirect_rejected", "GitHub redirected the request to an unexpected address"},
		{"EmptyHostDNS", &net.DNSError{Name: host, IsNotFound: true}, "", "network_error", "DNS lookup failed"},
		{"EmptyHostRefused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), "", "network_error", "The connection was refused"},
		{"EmptyHostTimeout", timeoutStub{}, "", "timeout", "No answer in time"},
		{"EmptyHostTLS", x509.HostnameError{Host: host}, "", "network_error", "Certificate check failed"},
		{"EmptyHostGeneric", stderrors.New("boom"), "", "network_error", "Could not connect"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, detail := classifyNetworkError(tc.err, tc.host)
			if code != tc.code || detail != tc.detail {
				t.Fatalf("classify = (%q, %q), want (%q, %q)", code, detail, tc.code, tc.detail)
			}
			for _, bad := range forbidden {
				if strings.Contains(detail, bad) {
					t.Fatalf("detail %q contains forbidden %q", detail, bad)
				}
			}
			if strings.Contains(detail, "evil.example") {
				t.Fatalf("detail %q echoes untrusted redirect host", detail)
			}
		})
	}
}

// TestClassifyNetworkErrorBodyReadPhase (SG1/A25): the interrupted
// template is reachable only via the phase-aware classifier, and timeout
// still wins over it.
func TestClassifyNetworkErrorBodyReadPhase(t *testing.T) {
	code, detail := classifyNetworkErrorPhase(stderrors.New("read reset"), "github.com", phaseBodyRead)
	if code != "network_error" || detail != "The download from github.com was interrupted" {
		t.Fatalf("body-read = (%q, %q)", code, detail)
	}
	code, detail = classifyNetworkErrorPhase(stderrors.New("read reset"), "", phaseBodyRead)
	if code != "network_error" || detail != "The download was interrupted" {
		t.Fatalf("body-read empty host = (%q, %q)", code, detail)
	}
	code, detail = classifyNetworkErrorPhase(timeoutStub{}, "github.com", phaseBodyRead)
	if code != "timeout" || detail != "No answer from github.com in time" {
		t.Fatalf("body-read timeout = (%q, %q), want timeout precedence", code, detail)
	}
	// The plain classifier never yields the body template.
	_, detail = classifyNetworkError(stderrors.New("read reset"), "github.com")
	if detail != "Could not connect to github.com" {
		t.Fatalf("transport detail = %q", detail)
	}
}

func TestRequestHost(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"https://api.github.com/x?sig=SECRET", "api.github.com"},
		{"https://user@github.com:443/x", "github.com"},
		{"https://github.com:badport/x", ""},
		{"://garbage\x7f", ""},
		{"", ""},
		{"https://127.0.0.1:8080/snowman-linux-arm64", "127.0.0.1"},
	}
	for _, tc := range cases {
		if got := requestHost(tc.raw); got != tc.want {
			t.Fatalf("requestHost(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestHTTPStatusDetailFallbacks(t *testing.T) {
	// SG6: both asset and host empty -> bare "HTTP <code>".
	if got := httpStatusDetail(500, "", ""); got != "HTTP 500" {
		t.Fatalf("got %q", got)
	}
	if got := httpStatusDetail(404, "", "github.com"); got != "HTTP 404 from github.com" {
		t.Fatalf("got %q", got)
	}
	if got := httpStatusDetail(503, "snowman-linux-arm64", "github.com"); got != "HTTP 503 for snowman-linux-arm64" {
		t.Fatalf("got %q", got)
	}
}

func TestRequestBuildErrorDetail(t *testing.T) {
	if got := requestBuildErrorDetail("https://api.github.com/x"); got != "Could not build the request to api.github.com" {
		t.Fatalf("got %q", got)
	}
	if got := requestBuildErrorDetail("://bad\x7f"); got != "Could not build the request" {
		t.Fatalf("got %q", got)
	}
}
