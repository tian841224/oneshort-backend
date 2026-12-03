// 用途：判斷 PostgreSQL 錯誤種類的工具，例如違反唯一鍵、外鍵、查無資料、可重試的交易衝突。

package db

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// 下面工具函式用到的 PostgreSQL 錯誤碼（SQLSTATE）。
const (
	sqlstateSerializationFailure = "40001"
	sqlstateDeadlockDetected     = "40P01"
	sqlstateUniqueViolation      = "23505"
	sqlstateForeignKeyViolation  = "23503"
	sqlstateCheckViolation       = "23514"
	sqlstateExclusionViolation   = "23P01"
)

// pgErr 從錯誤鏈中取出 PostgreSQL 伺服器回傳的錯誤。
func pgErr(err error) (*pgconn.PgError, bool) {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// SQLState 回傳 err 的 PostgreSQL 錯誤碼；不是資料庫伺服器錯誤時回傳空字串。
func SQLState(err error) string {
	if e, ok := pgErr(err); ok {
		return e.Code
	}
	return ""
}

// IsRetryable 回報是否為可重試的錯誤（交易序列化衝突或死結）。
func IsRetryable(err error) bool {
	e, ok := pgErr(err)
	return ok && (e.Code == sqlstateSerializationFailure || e.Code == sqlstateDeadlockDetected)
}

// IsNoRows 回報查詢是否沒有任何結果。只有 store 套件可以使用，
// 並要轉成該模組的 NotFound 錯誤或 (零值, false) 的回傳。
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// violates 回報 err 是否為指定錯誤碼、且（有指定時）違反指定名稱的約束。
func violates(err error, sqlstate, constraint string) bool {
	e, ok := pgErr(err)
	return ok && e.Code == sqlstate && (constraint == "" || e.ConstraintName == constraint)
}

// IsUniqueViolation 回報是否違反指定的唯一約束（空字串表示任何一個）。
func IsUniqueViolation(err error, constraint string) bool {
	return violates(err, sqlstateUniqueViolation, constraint)
}

// IsForeignKeyViolation 回報是否違反指定的外鍵約束（空字串表示任何一個）。
func IsForeignKeyViolation(err error, constraint string) bool {
	return violates(err, sqlstateForeignKeyViolation, constraint)
}

// IsCheckViolation 回報是否違反指定的 CHECK 約束（空字串表示任何一個）。
func IsCheckViolation(err error, constraint string) bool {
	return violates(err, sqlstateCheckViolation, constraint)
}

// IsExclusionViolation 回報是否違反指定的排除約束（空字串表示任何一個）。
func IsExclusionViolation(err error, constraint string) bool {
	return violates(err, sqlstateExclusionViolation, constraint)
}
