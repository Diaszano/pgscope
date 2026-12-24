package app_test

import (
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
)

func TestCostCountsTheRowTwice(t *testing.T) {
	// 9 bytes as JSON, 15 as the string {\"a\":\"x\"} with its quotes.
	if got := app.Cost([]byte(`{"a":"x"}`)); got != 24 {
		t.Errorf("Cost = %d, want 24", got)
	}
}
