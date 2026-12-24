package fault_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func TestErrorIsFoundThroughWrapping(t *testing.T) {
	err := fmt.Errorf("listing: %w", fault.New("DATABASE_UNAVAILABLE", "The database is unavailable.", true))
	var got *fault.Error
	if !errors.As(err, &got) || got.Code != "DATABASE_UNAVAILABLE" || !got.Retryable {
		t.Fatalf("got %#v", got)
	}
	if want := "DATABASE_UNAVAILABLE: The database is unavailable."; got.Error() != want {
		t.Fatalf("Error() = %q, want %q", got.Error(), want)
	}
}
