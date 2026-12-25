// Package fault defines the error type shared by every layer.
package fault

// Error is a failure with a stable code and a flag telling callers whether retrying can help.
type Error struct {
	Code      string
	Message   string
	Retryable bool
	SQLState  string // of a statement the database refused; never in a response
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// New returns an Error with the given code, message and retry hint.
func New(code, message string, retryable bool) *Error {
	return &Error{Code: code, Message: message, Retryable: retryable}
}
