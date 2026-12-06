package snowman

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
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

func TestResolveFallbackDNSServersDefaultsOnAndroidWhenMissing(t *testing.T) {
	dir := t.TempDir()
	got := resolveFallbackDNSServers([]string{filepath.Join(dir, "missing.conf")}, "android")
	if !reflect.DeepEqual(got, defaultFallbackDNSServers) {
		t.Fatalf("resolveFallbackDNSServers(missing) = %v, want %v", got, defaultFallbackDNSServers)
	}
}
