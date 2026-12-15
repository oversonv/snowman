package app

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

func TestCountPrunableGenerations(t *testing.T) {
	gens := []domain.ProfileGeneration{{ID: "gen1"}, {ID: "gen2"}, {ID: "gen3"}, {ID: "gen4"}}
	tests := []struct {
		name    string
		current string
		keep    int
		want    int
	}{
		{name: "current newest keep 1", current: "gen4", keep: 1, want: 3},
		{name: "current newest keep 2", current: "gen4", keep: 2, want: 2},
		{name: "current not newest keep 1 retains current only", current: "gen2", keep: 1, want: 3},
		{name: "current not newest keep 2 retains current and newest", current: "gen2", keep: 2, want: 2},
		{name: "current oldest keep 2", current: "gen1", keep: 2, want: 2},
		{name: "keep covers all", current: "gen2", keep: 4, want: 0},
		{name: "keep exceeds all", current: "gen2", keep: 9, want: 0},
		{name: "empty current counts toward keep", current: "", keep: 1, want: 4},
		{name: "empty current keep 2", current: "", keep: 2, want: 3},
		{name: "missing current counts toward keep", current: "missing", keep: 2, want: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CountPrunableGenerations(gens, tc.current, tc.keep); got != tc.want {
				t.Fatalf("CountPrunableGenerations(current=%q keep=%d) = %d, want %d", tc.current, tc.keep, got, tc.want)
			}
		})
	}
	if got := CountPrunableGenerations(nil, "", 1); got != 0 {
		t.Fatalf("CountPrunableGenerations(nil) = %d, want 0", got)
	}
}
