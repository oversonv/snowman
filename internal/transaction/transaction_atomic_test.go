package transaction

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/profilefiles"
)

// ATOMIC-P4: Apply must apply Files (pointer last among caller-ordered
// file changes) and Links BEFORE the profile/current-profile
// singletons and the database write, so the generation selector is
// the single activation point and no reader observes a new
// declaration/DB against the old generation.
func TestTransactionApplyCheckpointOrderSinglePointer(t *testing.T) {
	paths, journal, _, newDB, _, _, _, _, _, _, _, _, _, _ := newTransactionCrashFixture(t)
	var order []string
	err := ApplyObserved(paths, journal, newDB, func(name string) error {
		order = append(order, name)
		return nil
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	index := map[string]int{}
	for i, name := range order {
		index[name] = i
	}
	mustBefore := [][2]string{
		{"file:0", "link:0"},
		{"link:1", "settings"},
		{"settings", "profile"},
		{"profile", "current_profile"},
		{"current_profile", "database"},
		{"database", "committed_journal"},
	}
	for _, pair := range mustBefore {
		ai, aok := index[pair[0]]
		bi, bok := index[pair[1]]
		if !aok || !bok {
			t.Fatalf("missing checkpoint %q or %q in %v", pair[0], pair[1], order)
		}
		if ai >= bi {
			t.Fatalf("checkpoint order %v: want %q before %q", order, pair[0], pair[1])
		}
	}
}

// ATOMIC-P4: a crash with the generation pointer already moved (but
// the committed journal not yet durable) must recover to the exact
// pre-switch state: old pointer, old profile singleton, old DB.
func TestTransactionCrashAfterPointerMoveRecoversOldGeneration(t *testing.T) {
	paths, journal, oldDB, newDB, _, newSettings, _, _, _, _, _, _, _, _ := newTransactionCrashFixture(t)
	_ = oldDB
	_ = newSettings
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(pointerPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointerPath, []byte("oldgen\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointerChange, err := CaptureFileChange(pointerPath, []byte("newgen\n"), 0o600, false)
	if err != nil {
		t.Fatal(err)
	}
	// Pointer is the LAST Files entry (after the lock file change).
	journal.Files = append(journal.Files, pointerChange)
	pointerIndex := fmt.Sprintf("file:%d", len(journal.Files)-1)

	interrupted := fmt.Errorf("simulated crash after pointer move")
	err = ApplyObserved(paths, journal, newDB, func(name string) error {
		if name == pointerIndex {
			return interrupted
		}
		return nil
	})
	if err != interrupted {
		t.Fatalf("expected injected interruption, got %v", err)
	}
	// Pre-recovery the pointer HAS moved: this is the crash window.
	if got, readErr := os.ReadFile(pointerPath); readErr != nil || string(got) != "newgen\n" {
		t.Fatalf("pre-recovery pointer = %q, %v; want newgen (crash window)", got, readErr)
	}
	if err := Recover(paths); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if got, readErr := os.ReadFile(pointerPath); readErr != nil || string(got) != "oldgen\n" {
		t.Fatalf("post-recovery pointer = %q, %v; want oldgen", got, readErr)
	}
	// Profile singleton must also be back to the pre-switch bytes:
	// with the ATOMIC-P4 order it was never reached before the crash,
	// and rollback restores it regardless.
	profilePath, err := profilefiles.ProfilePath(paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	gotProfile, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotProfile) != string(journal.ProfileBackup) {
		t.Fatalf("post-recovery profile = %q, want pre-switch backup %q", gotProfile, journal.ProfileBackup)
	}
}
