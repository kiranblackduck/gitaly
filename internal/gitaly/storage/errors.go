package storage

import (
	"errors"
	"fmt"
)

// IsCommitErr checks if an error occurred as a result of a Commit
func IsCommitErr(target error) bool {
	var commitErr *CommitError

	return errors.As(target, &commitErr)
}

// CommitError is a custom error struct used when an error is returned as a
// result of a Commit()
type CommitError struct {
	cause error
}

func (c *CommitError) Error() string {
	return fmt.Sprintf("committing transaction: %s", c.cause.Error())
}

func (c *CommitError) Unwrap() error {
	return c.cause
}

// NewCommitError returns a CommitError instance
func NewCommitError(err error) *CommitError {
	return &CommitError{
		cause: err,
	}
}
