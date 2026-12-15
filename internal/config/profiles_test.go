package config

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

func selectorFixture() []domain.ProfileGeneration {
	return []domain.ProfileGeneration{
		{ID: "gen1"},
		{ID: "gen2"},
		{ID: "gen3"},
	}
}

// Pins the shared selector semantics: numeric/ID resolution is identical for
// both modes; only empty selection differs (current for show, previous for
// rollback).
func TestResolveGenerationSelector(t *testing.T) {
	gens := selectorFixture()
	tests := []struct {
		name       string
		current    string
		selector   string
		mode       GenerationSelectorEmptyMode
		wantID     string
		wantCode   string
		wantDetail string
	}{
		{name: "empty current mode", current: "gen3", selector: "", mode: GenerationSelectorCurrent, wantID: "gen3"},
		{name: "empty current mode first generation", current: "gen1", selector: "", mode: GenerationSelectorCurrent, wantID: "gen1"},
		{name: "empty previous mode", current: "gen3", selector: "", mode: GenerationSelectorPrevious, wantID: "gen2"},
		{name: "empty previous mode middle", current: "gen2", selector: "", mode: GenerationSelectorPrevious, wantID: "gen1"},
		{name: "empty previous mode no older", current: "gen1", selector: "", mode: GenerationSelectorPrevious, wantCode: "invalid_config", wantDetail: "no older generation available for rollback"},
		{name: "empty current missing", current: "missing", selector: "", mode: GenerationSelectorCurrent, wantCode: "invalid_database", wantDetail: "current profile generation is missing"},
		{name: "empty current unset", current: "", selector: "", mode: GenerationSelectorCurrent, wantCode: "invalid_database", wantDetail: "current profile generation is missing"},
		{name: "empty previous missing", current: "missing", selector: "", mode: GenerationSelectorPrevious, wantCode: "invalid_database", wantDetail: "current profile generation is missing"},
		{name: "empty unknown mode", current: "gen2", selector: "", mode: GenerationSelectorEmptyMode(99), wantCode: "invalid_config", wantDetail: "unknown generation selector mode"},
		{name: "numeric first", current: "gen3", selector: "1", mode: GenerationSelectorCurrent, wantID: "gen1"},
		{name: "numeric last previous mode", current: "gen3", selector: "3", mode: GenerationSelectorPrevious, wantID: "gen3"},
		{name: "numeric out of range", current: "gen3", selector: "99", mode: GenerationSelectorCurrent, wantCode: "profile_not_found", wantDetail: "generation 99"},
		{name: "numeric zero falls through to id", current: "gen3", selector: "0", mode: GenerationSelectorCurrent, wantCode: "profile_not_found", wantDetail: "generation 0"},
		{name: "numeric leading zero falls through to id", current: "gen3", selector: "01", mode: GenerationSelectorPrevious, wantCode: "profile_not_found", wantDetail: "generation 01"},
		{name: "numeric signed falls through to id", current: "gen3", selector: "+1", mode: GenerationSelectorCurrent, wantCode: "profile_not_found", wantDetail: "generation +1"},
		{name: "exact id", current: "gen3", selector: "gen2", mode: GenerationSelectorPrevious, wantID: "gen2"},
		{name: "unknown id", current: "gen3", selector: "nope", mode: GenerationSelectorCurrent, wantCode: "profile_not_found", wantDetail: "generation nope"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveGenerationSelector(gens, tc.current, tc.selector, tc.mode)
			if tc.wantCode != "" {
				appErr, ok := apperrors.As(err)
				if !ok || appErr.Code != tc.wantCode || appErr.Detail != tc.wantDetail {
					t.Fatalf("ResolveGenerationSelector(current=%q selector=%q mode=%d) err=%v, want %s %q", tc.current, tc.selector, tc.mode, err, tc.wantCode, tc.wantDetail)
				}
				return
			}
			if err != nil || got.ID != tc.wantID {
				t.Fatalf("ResolveGenerationSelector(current=%q selector=%q mode=%d) = %q, %v; want %q", tc.current, tc.selector, tc.mode, got.ID, err, tc.wantID)
			}
		})
	}
}
