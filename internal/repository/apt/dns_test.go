package apt

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestParseResolvConfNameservers(t *testing.T) {
	content := `
# Termux DNS config
nameserver 8.8.8.8
nameserver 8.8.4.4 ; inline comment
nameserver 8.8.8.8
nameserver invalid-ip
nameserver 2001:4860:4860::8888 # ipv6
search localdomain
`
	got := parseResolvConfNameservers(content)
	want := []string{
		"8.8.8.8:53",
		"8.8.4.4:53",
		"[2001:4860:4860::8888]:53",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseResolvConfNameservers() = %v, want %v", got, want)
	}
}

func TestTermuxResolvConfPaths(t *testing.T) {
	got := termuxResolvConfPaths("/custom/termux/usr")
	want := []string{
		"/custom/termux/usr/etc/resolv.conf",
		"/data/data/com.termux/files/usr/etc/resolv.conf",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("termuxResolvConfPaths(custom) = %v, want %v", got, want)
	}

	gotDefault := termuxResolvConfPaths("")
	wantDefault := []string{"/data/data/com.termux/files/usr/etc/resolv.conf"}
	if !reflect.DeepEqual(gotDefault, wantDefault) {
		t.Fatalf("termuxResolvConfPaths(empty) = %v, want %v", gotDefault, wantDefault)
	}
}

func TestResolveFallbackDNSServersReadsTermuxResolvConf(t *testing.T) {
	dir := t.TempDir()
	resolvPath := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(resolvPath, []byte("nameserver 1.1.1.1\nnameserver 9.9.9.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := resolveFallbackDNSServers([]string{filepath.Join(dir, "missing.conf"), resolvPath}, "android")
	want := []string{"1.1.1.1:53", "9.9.9.9:53"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resolveFallbackDNSServers() = %v, want %v", got, want)
	}
}

// BUG-14: public defaults must NOT be armed on non-Android platforms.
// termuxResolvConfPaths always returns a non-empty candidate list, so
// the old `len(candidateResolvConfs) > 0` disjunct armed them everywhere.
func TestResolveFallbackDNSServersNotArmedOnLinuxWhenMissing(t *testing.T) {
	dir := t.TempDir()
	got := resolveFallbackDNSServers([]string{filepath.Join(dir, "missing.conf")}, "linux")
	if len(got) != 0 {
		t.Fatalf("resolveFallbackDNSServers(linux, missing) = %v, want no public fallback", got)
	}
	// A non-empty candidate list (the production shape, since
	// termuxResolvConfPaths always appends a path) must not change this.
}

// BUG-14: arming at the Dial level is keyed on "no usable nameserver in
// the system resolv.conf", not file readability.
func TestDNSDialCandidatesArming(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.conf")
	empty := filepath.Join(dir, "empty.conf")
	if err := os.WriteFile(empty, []byte("# no nameservers here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	usable := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(usable, []byte("nameserver 192.0.2.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	termuxConf := filepath.Join(dir, "termux.conf")
	if err := os.WriteFile(termuxConf, []byte("nameserver 198.51.100.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := "192.0.2.53:53"

	cases := []struct {
		name     string
		system   string
		cands    []string
		goos     string
		wantTail []string
	}{
		{"usable system suppresses fallback (android)", usable, []string{termuxConf}, "android", nil},
		{"usable system suppresses fallback (linux)", usable, []string{termuxConf}, "linux", nil},
		{"empty system arms android public defaults", empty, []string{missing}, "android", defaultFallbackDNSServers},
		{"missing system arms android public defaults", missing, []string{missing}, "android", defaultFallbackDNSServers},
		{"empty system does not arm public DNS on linux", empty, []string{missing}, "linux", nil},
		{"missing system does not arm public DNS on linux", missing, []string{missing}, "linux", nil},
		{"empty system prefers termux-configured servers on linux", empty, []string{termuxConf}, "linux", []string{"198.51.100.1:53"}},
		{"empty system prefers termux-configured servers on android", empty, []string{termuxConf}, "android", []string{"198.51.100.1:53"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dnsDialCandidates(addr, tc.system, tc.cands, tc.goos)
			want := append([]string{addr}, tc.wantTail...)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("dnsDialCandidates() = %v, want %v", got, want)
			}
		})
	}
}

// BUG-14: total dial time is bounded by the overall budget regardless
// of candidate count / per-attempt timeouts (fake dialer, no network).
func TestDialDNSCandidatesBoundedStall(t *testing.T) {
	attempts := 0
	blocking := func(ctx context.Context, network, address string) (net.Conn, error) {
		attempts++
		<-ctx.Done()
		return nil, ctx.Err()
	}
	candidates := []string{"a:53", "b:53", "c:53", "d:53", "e:53"}
	start := time.Now()
	_, err := dialDNSCandidates(context.Background(), candidates, 250*time.Millisecond, 100*time.Millisecond, blocking)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error from all-blocking dialer")
	}
	if elapsed > 800*time.Millisecond {
		t.Fatalf("dialDNSCandidates took %v, want bounded near 250ms budget", elapsed)
	}
	if attempts >= len(candidates) {
		t.Fatalf("attempts = %d, want budget to cut the chain short of all %d candidates", attempts, len(candidates))
	}
}

// BUG-14: sequential order preserved, first success wins, later
// candidates are not dialed.
func TestDialDNSCandidatesSequentialFirstSuccess(t *testing.T) {
	var order []string
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		order = append(order, address)
		if address == "second:53" {
			client, _ := net.Pipe()
			return client, nil
		}
		return nil, errors.New("refused")
	}
	conn, err := dialDNSCandidates(context.Background(), []string{"first:53", "second:53", "third:53"}, 5*time.Second, time.Second, dial)
	if err != nil {
		t.Fatalf("dialDNSCandidates: %v", err)
	}
	defer conn.Close()
	if !reflect.DeepEqual(order, []string{"first:53", "second:53"}) {
		t.Fatalf("dial order = %v, want sequential stop at first success", order)
	}
}

// BUG-14: parent cancellation stops the chain immediately.
func TestDialDNSCandidatesParentCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attempts := 0
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		attempts++
		return nil, fmt.Errorf("dial %s: %w", address, ctx.Err())
	}
	start := time.Now()
	_, err := dialDNSCandidates(ctx, []string{"a:53", "b:53"}, 5*time.Second, time.Second, dial)
	if err == nil {
		t.Fatal("expected error on cancelled context")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("cancelled dial took %v", time.Since(start))
	}
	if attempts > 1 {
		t.Fatalf("attempts = %d, want chain stopped after cancelled attempt", attempts)
	}
}

func TestResolveFallbackDNSServersDefaultsOnAndroidWhenMissing(t *testing.T) {
	dir := t.TempDir()
	got := resolveFallbackDNSServers([]string{filepath.Join(dir, "missing.conf")}, "android")
	if !reflect.DeepEqual(got, defaultFallbackDNSServers) {
		t.Fatalf("resolveFallbackDNSServers(missing) = %v, want %v", got, defaultFallbackDNSServers)
	}
}
