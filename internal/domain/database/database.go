// Package database holds the pure rules that decide which databases are visible.
package database

import "slices"

// State is the connection state of a database.
type State string

const (
	NotConnected State = "not_connected"
	Connected    State = "connected"
	Unavailable  State = "unavailable"
)

// Filter narrows the discovered databases. An empty Allowed means no restriction.
type Filter struct{ Allowed, Excluded []string }

// Eligible returns the discovered names that pass the filter, sorted and without
// repeats. Excluded wins over Allowed.
func (f Filter) Eligible(discovered []string) []string {
	out := make([]string, 0, len(discovered))
	for _, n := range discovered {
		if slices.Contains(f.Excluded, n) || (len(f.Allowed) > 0 && !slices.Contains(f.Allowed, n)) {
			continue
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
