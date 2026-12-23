package database_test

import (
	"slices"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/database"
)

func TestEligible(t *testing.T) {
	tests := []struct {
		name       string
		filter     database.Filter
		discovered []string
		want       []string
	}{
		{"excluded wins over allowed", database.Filter{Allowed: []string{"a", "b"}, Excluded: []string{"b"}}, []string{"a", "b", "c"}, []string{"a"}},
		{"no filter returns all sorted", database.Filter{}, []string{"c", "a", "b"}, []string{"a", "b", "c"}},
		{"empty allowed means no filter", database.Filter{Allowed: []string{}}, []string{"b", "a"}, []string{"a", "b"}},
		{"names are case sensitive", database.Filter{Allowed: []string{"app"}}, []string{"App", "app"}, []string{"app"}},
		{"duplicates are dropped", database.Filter{}, []string{"a", "a"}, []string{"a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.filter.Eligible(tc.discovered); !slices.Equal(got, tc.want) {
				t.Fatalf("Eligible = %v, want %v", got, tc.want)
			}
		})
	}
}
