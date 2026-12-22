package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// C-1: when one parallel download fails fast (404), in-flight sibling
// downloads must be cancelled via the derived ctx rather than running to
// completion. Deterministic: the 404 handler waits until the slow
// trickle handler has started, and the trickle handler blocks on its
// request ctx, recording that cancellation was observed server-side.
func TestDownloadPendingPackagesCancelsSiblingsOnFailure(t *testing.T) {
	slowStarted := make(chan struct{})
	slowCancelled := make(chan struct{})
	var onceStarted, onceCancelled sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow.spkg":
			onceStarted.Do(func() { close(slowStarted) })
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("x"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// Poll with periodic writes: a server handler blocked
			// without writing may not observe the client disconnect
			// via ctx until it next writes, so trickle a byte per
			// tick (the client has cancelled long before this
			// matters, and the 30s fallback bounds the handler).
			trickle := time.NewTicker(50 * time.Millisecond)
			defer trickle.Stop()
			deadline := time.After(30 * time.Second)
		trickleLoop:
			for {
				select {
				case <-r.Context().Done():
					onceCancelled.Do(func() { close(slowCancelled) })
					break trickleLoop
				case <-deadline:
					break trickleLoop
				case <-trickle.C:
					if _, err := w.Write([]byte("x")); err != nil {
						onceCancelled.Do(func() { close(slowCancelled) })
						break trickleLoop
					}
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
				}
			}
		case "/fast.spkg":
			// Fail only once the slow sibling is actually in flight,
			// so the test cannot pass by the sibling never starting.
			select {
			case <-slowStarted:
			case <-time.After(5 * time.Second):
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	sha := strings.Repeat("0", 64)
	plan := NewPackagePlan()
	plan.PendingDownloads["aaa-slow"] = pendingPackageDownload{
		ChannelURL: srv.URL,
		Name:       "slow",
		Version:    "1.0",
		Entry:      domain.RepositoryVersion{URL: "slow.spkg", SHA256: sha, Size: 1 << 20},
		Repo:       "test",
	}
	plan.PendingDownloads["bbb-fast"] = pendingPackageDownload{
		ChannelURL: srv.URL,
		Name:       "fast",
		Version:    "1.0",
		Entry:      domain.RepositoryVersion{URL: "fast.spkg", SHA256: sha, Size: 1024},
		Repo:       "test",
	}

	start := time.Now()
	err := downloadPendingPackages(plan)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("downloadPendingPackages: want error from fast 404, got nil")
	}
	// The trickle would otherwise block for its full 30s fallback; a
	// generous bound still proves prompt cancellation (elapsed << 30s).
	if elapsed > 10*time.Second {
		t.Fatalf("returned after %s; sibling was not cancelled promptly (trickle fallback is 30s)", elapsed)
	}
	select {
	case <-slowCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("slow trickle handler never observed request cancellation")
	}
}
