package worker

import "errors"

// permanentError marks a failure that retrying won't fix.
type permanentError struct{ err error }

// Error returns the wrapped error's message.
func (e permanentError) Error() string { return e.err.Error() }

// Unwrap gives back the wrapped error, so errors.Is still sees it.
func (e permanentError) Unwrap() error { return e.err }

// Permanent wraps err so the worker marks the job DEAD straight away
// instead of retrying it (e.g. the pull request no longer exists).
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}
