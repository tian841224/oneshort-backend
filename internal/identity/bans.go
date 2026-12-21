// 用途：在管理員的交易中依平台帳號或 Discord 身分新增或解除封禁，提交後才撤掉登入快取並通知各實例。

package identity

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const (
	// MaxBanDiscordIDLen 是封禁對象 Discord ID 的最大位數。
	MaxBanDiscordIDLen = 64
	// MaxBanReasonLen 是封禁原因的最大字元數。
	MaxBanReasonLen = 500
)

// BanInput 擇一指定平台會員帳號或 Discord 使用者 ID。未指定期限代表永久封禁。
type BanInput struct {
	DiscordID   string
	AccountID   *uuid.UUID
	Reason      *string
	BannedUntil *time.Time
}

// 字串直接作為外部身分鍵，拒絕同一個 ID 的不同寫法。
func validBanDiscordID(id string) bool {
	if len(id) == 0 || len(id) > MaxBanDiscordIDLen || id[0] == '0' {
		return false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func (in BanInput) normalized(now time.Time) (BanInput, error) {
	if in.Reason != nil {
		reason := *in.Reason
		switch {
		case strings.TrimSpace(reason) == "":
			in.Reason = nil
		case !utf8.ValidString(reason), strings.ContainsRune(reason, '\x00'), utf8.RuneCountInString(reason) > MaxBanReasonLen:
			return BanInput{}, ErrBanInvalid
		}
	}
	if in.BannedUntil != nil {
		// 期限須在資料庫的微秒精度下仍晚於建立時間，且可用 UTC 格式回傳。
		until := in.BannedUntil.UTC().Truncate(time.Microsecond)
		if !until.After(now) || until.Year() > 9999 {
			return BanInput{}, ErrBanInvalid
		}
		in.BannedUntil = &until
	}
	return in, nil
}

// Ban 在呼叫端交易尚未鎖帳號時使用。Discord 可預先封禁，平台帳號則必須是現有會員。
func (m *Module) Ban(ctx context.Context, tx db.Tx, p principal.Principal, in BanInput) (Ban, error) {
	if !p.HasSession() {
		return Ban{}, apperr.ErrSessionRequired
	}
	actor, target, err := m.lockBanTarget(ctx, tx, p, in)
	if err != nil {
		return Ban{}, err
	}
	now := m.clock.Now().UTC()
	in, err = in.normalized(now)
	if err != nil {
		return Ban{}, err
	}
	q := sqlcgen.New(tx)
	// 衝突只看本次指定的對象。Discord 已綁定時，target 用於撤銷登入，不寫成帳號封禁。
	params := sqlcgen.InsertBanParams{
		Reason: in.Reason, BannedBy: &actor.AccountID, BannedUntil: in.BannedUntil, CreatedAt: now,
	}
	var active bool
	if in.AccountID != nil {
		params.Provider, params.AccountID = "ACCOUNT", in.AccountID
		active, err = q.HasActivePlatformBan(ctx, sqlcgen.HasActivePlatformBanParams{AccountID: *in.AccountID, Now: now})
	} else {
		params.Provider, params.Subject = providerDiscord, &in.DiscordID
		active, err = q.HasActiveBanForIdentity(ctx, sqlcgen.HasActiveBanForIdentityParams{
			Provider: providerDiscord, Subject: in.DiscordID, Now: &now,
		})
	}
	if err != nil {
		return Ban{}, fmt.Errorf("identity.Ban: 檢查有效封禁失敗: %w", err)
	}
	if active {
		return Ban{}, ErrBanConflict
	}
	params.ID, err = uuid.NewV7()
	if err != nil {
		return Ban{}, err
	}
	row, err := q.InsertBan(ctx, params)
	if err != nil {
		return Ban{}, fmt.Errorf("identity.Ban: 新增封禁失敗: %w", err)
	}
	if target != nil {
		ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{AccountID: *target, RevokedAt: &now})
		if err != nil {
			return Ban{}, fmt.Errorf("identity.Ban: 撤銷帳號登入失敗: %w", err)
		}
		if err := db.AfterCommit(ctx, func(ctx context.Context) { m.forgetAndBroadcastRevoked(ctx, ids) }); err != nil {
			return Ban{}, err
		}
	}
	return banOf(sqlcgen.ListBansRow(row)), nil
}

func (m *Module) lockBanTarget(ctx context.Context, tx db.Tx, p principal.Principal, in BanInput) (principal.Principal, *uuid.UUID, error) {
	if in.AccountID == nil {
		if !validBanDiscordID(in.DiscordID) {
			return principal.Principal{}, nil, ErrBanInvalid
		}
		return m.lockBanAccounts(ctx, tx, p, in.DiscordID)
	}
	if in.DiscordID != "" || *in.AccountID == uuid.Nil {
		return principal.Principal{}, nil, ErrBanInvalid
	}
	actor, accounts, err := m.lockSessionAndAccounts(ctx, tx, p, []uuid.UUID{*in.AccountID})
	if err != nil {
		return principal.Principal{}, nil, err
	}
	account, found := accounts[*in.AccountID]
	if err := canBan(actor, account.IsAdmin); err != nil {
		return principal.Principal{}, nil, err
	}
	if !found || account.Kind != string(principal.KindMember) || account.MergedInto != nil {
		return principal.Principal{}, nil, ErrBanInvalid
	}
	return actor, in.AccountID, nil
}

// 鎖定外部身分後才查綁定，確保取得的是綁定與解除綁定完成後的歸屬帳號。
func (m *Module) lockBanAccounts(ctx context.Context, tx db.Tx, p principal.Principal, subject string) (principal.Principal, *uuid.UUID, error) {
	q := sqlcgen.New(tx)
	if err := q.LockDiscordBan(ctx, subject); err != nil {
		return principal.Principal{}, nil, fmt.Errorf("identity.Ban: 鎖定 Discord 身分失敗: %w", err)
	}
	before, err := q.FindDiscordBanTarget(ctx, subject)
	var related []uuid.UUID
	if err == nil {
		related = []uuid.UUID{before.AccountID}
	} else if !db.IsNoRows(err) {
		return principal.Principal{}, nil, fmt.Errorf("identity.Ban: 預查綁定失敗: %w", err)
	}
	actor, err := m.LockSessionWithAccounts(ctx, tx, p, related)
	if err != nil {
		return principal.Principal{}, nil, err
	}

	// 解綁只需要帳號鎖。等候時若已解除綁定，仍保留外部身分封禁，但不得撤銷原帳號的登入。
	current, err := q.FindDiscordBanTarget(ctx, subject)
	var target *uuid.UUID
	if err == nil {
		if len(related) == 0 || current.AccountID != before.AccountID {
			return principal.Principal{}, nil, fmt.Errorf("identity.Ban: Discord 身分已移至未鎖定的帳號")
		}
		target = &current.AccountID
	} else if !db.IsNoRows(err) {
		return principal.Principal{}, nil, fmt.Errorf("identity.Ban: 重讀綁定失敗: %w", err)
	}
	if err := canBan(actor, current.IsAdmin); err != nil {
		return principal.Principal{}, nil, err
	}
	return actor, target, nil
}

// Unban 在呼叫端已鎖住並驗證管理員的交易內，只解除指定的那一輪封禁。
func (m *Module) Unban(ctx context.Context, tx db.Tx, banID, adminID uuid.UUID) error {
	q := sqlcgen.New(tx)
	if _, err := q.LockBan(ctx, banID); db.IsNoRows(err) {
		return ErrBanNotFound
	} else if err != nil {
		return fmt.Errorf("identity.Unban: 鎖定封禁失敗: %w", err)
	}
	if err := q.LiftBan(ctx, sqlcgen.LiftBanParams{ID: banID, LiftedBy: &adminID, Now: m.clock.Now().UTC()}); err != nil {
		return fmt.Errorf("identity.Unban: 解除封禁失敗: %w", err)
	}
	return nil
}
