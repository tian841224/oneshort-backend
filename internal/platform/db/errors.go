package db

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL SQLSTATE codes used by the helpers.
const (
	sqlstateSerializationFailure = "40001"
	sqlstateDeadlockDetected     = "40P01"
	sqlstateUniqueViolation      = "23505"
	sqlstateForeignKeyViolation  = "23503"
	sqlstateCheckViolation       = "23514"
	sqlstateExclusionViolation   = "23P01"
)

func pgErr(err error) (*pgconn.PgError, bool) {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// SQLState returns the PostgreSQL error code of err, or "" when err is not a server error.
func SQLState(err error) string {
	if e, ok := pgErr(err); ok {
		return e.Code
	}
	return ""
}

// IsRetryable reports serialization failures and deadlocks.
func IsRetryable(err error) bool {
	e, ok := pgErr(err)
	return ok && (e.Code == sqlstateSerializationFailure || e.Code == sqlstateDeadlockDetected)
}

// IsNoRows reports a query that returned no row. Only store packages may use it;
// they translate it into the module's NotFound error or a (zero, false) result.
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

func violates(err error, sqlstate, constraint string) bool {
	e, ok := pgErr(err)
	return ok && e.Code == sqlstate && (constraint == "" || e.ConstraintName == constraint)
}

// IsUniqueViolation reports a unique violation of the named constraint ("" = any).
func IsUniqueViolation(err error, constraint string) bool {
	return violates(err, sqlstateUniqueViolation, constraint)
}

// IsForeignKeyViolation reports a foreign key violation of the named constraint ("" = any).
func IsForeignKeyViolation(err error, constraint string) bool {
	return violates(err, sqlstateForeignKeyViolation, constraint)
}

// IsCheckViolation reports a check violation of the named constraint ("" = any).
func IsCheckViolation(err error, constraint string) bool {
	return violates(err, sqlstateCheckViolation, constraint)
}

// IsExclusionViolation reports an exclusion violation of the named constraint ("" = any).
func IsExclusionViolation(err error, constraint string) bool {
	return violates(err, sqlstateExclusionViolation, constraint)
}
