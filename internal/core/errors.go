package core

import (
	"database/sql"
	"errors"
	"fmt"
)

// UserError is an error whose message is meant for end users: validation
// problems, missing records, or problems with a remote resource the user
// supplied (a feed URL, an uploaded file). The web layer shows its message;
// every other error is treated as internal, logged, and replaced by a
// generic message so SQL, file paths and stack details never reach clients.
type UserError struct {
	msg string
	err error
}

func (e *UserError) Error() string { return e.msg }
func (e *UserError) Unwrap() error { return e.err }

// NewUserError formats a user-facing error. Like fmt.Errorf, a %w verb keeps
// the wrapped error available to errors.Is/As.
func NewUserError(format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	return &UserError{msg: err.Error(), err: errors.Unwrap(err)}
}

// ErrNotFound marks a user-facing error for a record that does not exist, is
// deleted, or belongs to another user. The web layer can answer 404 for it.
var ErrNotFound = errors.New("not found")

// NewNotFoundError returns a user-facing error with the given message that
// matches ErrNotFound with errors.Is.
func NewNotFoundError(msg string) error {
	return &UserError{msg: msg, err: ErrNotFound}
}

// UserMessage returns the message of the first UserError in err's chain.
func UserMessage(err error) (string, bool) {
	var userErr *UserError
	if errors.As(err, &userErr) {
		return userErr.msg, true
	}
	return "", false
}

// RequireAffected turns an UPDATE/DELETE that matched no rows into a
// user-facing "not found" error, so callers do not report success for a
// wrong, foreign or deleted ID.
func RequireAffected(result sql.Result, notFound string) error {
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check affected rows: %w", err)
	}
	if n == 0 {
		return NewNotFoundError(notFound)
	}
	return nil
}
