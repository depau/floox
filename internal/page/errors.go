// Derived from Aragonite Alexandria Server internal/booxpage/errors.go, Apache-2.0.
package page

import "errors"

// ErrUnavailable marks a preview that failed because a page file is missing
// or unreadable right now. It may arrive later, so callers retry; any other
// preview error is a property of the page's data and won't change by waiting.
var ErrUnavailable = errors.New("page files are not all available")

// unavailableError is worded for the reader; its cause is for the log.
type unavailableError struct {
	msg   string
	cause error
}

func (e unavailableError) Error() string        { return e.msg }
func (e unavailableError) Is(target error) bool { return target == ErrUnavailable }
func (e unavailableError) Unwrap() error        { return e.cause }

func unavailable(msg string, cause error) error { return unavailableError{msg, cause} }
