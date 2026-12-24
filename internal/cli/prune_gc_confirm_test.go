package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
)

// Audit W2: profiles prune --gc now confirms like store gc, except a
// non-interactive run without --yes refuses instead of proceeding.
func TestConfirmStoreGCRequiredIO(t *testing.T) {
	report := app.StoreGCReport{RemovedItems: 3, ReclaimedBytes: 2048}
	cases := []struct {
		name        string
		opts        app.ExecutionOptions
		input       string
		interactive bool
		prompt      bool
		wantErr     string
	}{
		{name: "non-interactive without yes refuses", interactive: false, wantErr: "non-interactive"},
		{name: "non-interactive with yes skips", opts: app.ExecutionOptions{Yes: true}, interactive: false},
		{name: "interactive y proceeds", input: "y\n", interactive: true, prompt: true},
		{name: "interactive empty defaults proceed", input: "\n", interactive: true, prompt: true},
		{name: "interactive n cancels", input: "n\n", interactive: true, prompt: true, wantErr: "aborted by user"},
		{name: "dry-run skips", opts: app.ExecutionOptions{DryRun: true}, interactive: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := confirmStoreGCIO(report, tc.opts, strings.NewReader(tc.input), &out, tc.interactive, true)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err=%v want containing %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("err=%v want nil", err)
			}
			if tc.prompt && !strings.Contains(out.String(), "Would clean 3 items") {
				t.Fatalf("prompt missing preview: %q", out.String())
			}
		})
	}
	// Nothing reclaimable: never refuses, even non-interactive.
	var out bytes.Buffer
	if err := confirmStoreGCIO(app.StoreGCReport{}, app.ExecutionOptions{}, strings.NewReader(""), &out, false, true); err != nil {
		t.Fatalf("empty report err=%v want nil", err)
	}
	// store gc polarity (requireConfirmation=false) keeps legacy
	// non-interactive proceed behaviour.
	if err := confirmStoreGCIO(report, app.ExecutionOptions{}, strings.NewReader(""), &out, false, false); err != nil {
		t.Fatalf("store-gc polarity err=%v want nil", err)
	}
}
