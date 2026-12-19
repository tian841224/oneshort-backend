// 用途：更新公會設定的寫入用例：支援三態部分更新、HTML 白名單清洗、密碼雜湊、交易外讀取圖示與人數下限檢查。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/sanitize"
)

// UpdateInput 是編輯公會的三態部分更新輸入。
type UpdateInput struct {
	Name            opt.Optional[string]
	DescriptionHTML opt.Optional[string]
	IconURL         opt.Optional[string]
	JoinMode        opt.Optional[domain.JoinMode]
	Password        opt.Optional[string]
	Capacity        opt.Optional[int32]
	MinLevel        opt.Optional[int16]
	// ImageQuotaSubject 是讀取新圖示連結前扣 media_preview 額度的對象，由 handler 依來源 IP 算出。
	ImageQuotaSubject string
}

// UpdateGuild 依會長權限更新公會設定，並於同一交易內發布 guild.updated 事件。
func (m *Module) UpdateGuild(ctx context.Context, p principal.Principal, guildID uuid.UUID, in UpdateInput) (Detail, error) {
	if !p.HasSession() {
		return Detail{}, apperr.ErrSessionRequired
	}
	if p.Kind != principal.KindMember {
		return Detail{}, apperr.ErrMemberRequired
	}
	patch, emptyPasswordSent, err := m.prepareUpdatePatch(ctx, guildID, in)
	if err != nil {
		return Detail{}, err
	}

	var out Detail
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		row, err := q.GetGuildForUpdate(ctx, guildID)
		if db.IsNoRows(err) {
			return domain.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("guild.UpdateGuild: 鎖定公會失敗: %w", err)
		}
		var callerRole domain.Role
		if memberRow, err := q.FindGuildMemberForShare(ctx, sqlcgen.FindGuildMemberForShareParams{
			GuildID: guildID, AccountID: fresh.AccountID,
		}); err == nil {
			callerRole = domain.Role(memberRow.Role)
		} else if !db.IsNoRows(err) {
			return fmt.Errorf("guild.UpdateGuild: 查詢公會成員失敗: %w", err)
		}
		if err := domain.CanUpdate(actorOf(fresh), row.IsActive, callerRole); err != nil {
			return err
		}
		memberCount, err := q.CountGuildMembers(ctx, guildID)
		if err != nil {
			return fmt.Errorf("guild.UpdateGuild: 計算成員數失敗: %w", err)
		}
		targetMode := domain.JoinMode(row.JoinMode)
		if v, ok := patch.JoinMode.Value(); ok {
			targetMode = v
		}
		if emptyPasswordSent && targetMode == domain.JoinModePassword {
			return domain.ErrPasswordRequired
		}

		agg := rehydrateGuild(row)
		if err := agg.Update(patch, memberCount, m.clock.Now()); err != nil {
			return err
		}
		snap := agg.Snapshot()
		if err := q.UpdateGuild(ctx, sqlcgen.UpdateGuildParams{
			Name:            snap.Name,
			DescriptionHtml: snap.DescriptionHTML,
			IconUrl:         snap.IconURL,
			JoinMode:        string(snap.JoinMode),
			PasswordHash:    snap.PasswordHash,
			Capacity:        snap.Capacity,
			MinLevel:        snap.MinLevel,
			UpdatedAt:       snap.UpdatedAt,
			ID:              snap.ID,
		}); err != nil {
			return fmt.Errorf("guild.UpdateGuild: 更新公會失敗: %w", err)
		}
		if err := m.publish(ctx, tx, agg.PullEvents(), nil); err != nil {
			return err
		}
		d, err := getGuildDetail(ctx, q, fresh, snap.ID)
		if err != nil {
			return err
		}
		out = d
		return nil
	})
	if err != nil {
		return Detail{}, err
	}
	return out, nil
}

// prepareUpdatePatch 在交易外完成全部輸入驗證，最後才讀取新的圖示連結，其他欄位不合法時不連線。
// 與目前已儲存的圖示相同時不重新讀取也不扣額度，讓已儲存的連結失效後仍能修改其他欄位。
func (m *Module) prepareUpdatePatch(ctx context.Context, guildID uuid.UUID, in UpdateInput) (domain.UpdatePatch, bool, error) {
	if in.Name.IsNull() {
		return domain.UpdatePatch{}, false, domain.ErrInvalid.WithFields(apperr.FieldError{
			Field: "name", Code: domain.ErrInvalid.Code, Message: "公會名稱不可為空",
		})
	}
	if v, ok := in.Name.Value(); ok {
		if _, err := domain.ValidateName(v); err != nil {
			return domain.UpdatePatch{}, false, err
		}
	}

	descPatch := opt.Absent[domain.SanitizedHTML]()
	if in.DescriptionHTML.IsNull() {
		descPatch = opt.Null[domain.SanitizedHTML]()
	} else if raw, ok := in.DescriptionHTML.Value(); ok {
		res := sanitize.GuildHTML(raw)
		s := domain.SanitizedHTML{HTML: res.HTML, VisibleRunes: res.VisibleRunes}
		if _, err := domain.ValidateDescription(s); err != nil {
			return domain.UpdatePatch{}, false, err
		}
		descPatch = opt.Of(s)
	}

	var icon *string
	if v, ok := in.IconURL.Value(); ok {
		validated, err := validateIcon(v)
		if err != nil {
			return domain.UpdatePatch{}, false, err
		}
		icon = validated
	}

	if in.JoinMode.IsNull() {
		return domain.UpdatePatch{}, false, domain.ErrJoinModeInvalid
	}
	if v, ok := in.JoinMode.Value(); ok && !v.Valid() {
		return domain.UpdatePatch{}, false, domain.ErrJoinModeInvalid
	}

	if v, ok := in.Capacity.Value(); ok {
		if _, err := domain.ValidateCapacity(&v, 0); err != nil {
			return domain.UpdatePatch{}, false, err
		}
	}
	if v, ok := in.MinLevel.Value(); ok {
		if err := domain.ValidateMinLevel(v); err != nil {
			return domain.UpdatePatch{}, false, err
		}
	}

	var hashedPassword *string
	emptyPasswordSent := in.Password.IsNull()
	if pw, ok := in.Password.Value(); ok {
		if pw == "" {
			emptyPasswordSent = true
		} else {
			if jm, hasJM := in.JoinMode.Value(); hasJM && jm != domain.JoinModePassword {
				return domain.UpdatePatch{}, false, domain.ErrInvalid.WithFields(apperr.FieldError{
					Field: "password", Code: domain.ErrInvalid.Code, Message: "非密碼加入方式不能設定密碼",
				})
			}
			if err := domain.ValidatePassword(pw); err != nil {
				return domain.UpdatePatch{}, false, err
			}
			h, err := crypto.HashPassword(pw)
			if err != nil {
				return domain.UpdatePatch{}, false, fmt.Errorf("guild.UpdateGuild: 雜湊密碼失敗: %w", err)
			}
			hashedPassword = &h
		}
	}

	if icon != nil {
		unchanged, err := m.iconUnchanged(ctx, guildID, *icon)
		if err != nil {
			return domain.UpdatePatch{}, false, err
		}
		if unchanged {
			icon = nil
		}
	}
	if err := m.checkIcon(ctx, icon, in.ImageQuotaSubject); err != nil {
		return domain.UpdatePatch{}, false, err
	}

	return domain.UpdatePatch{
		Name:        in.Name,
		Description: descPatch,
		IconURL:     in.IconURL,
		JoinMode:    in.JoinMode,
		NewPassword: hashedPassword,
		Capacity:    in.Capacity,
		MinLevel:    in.MinLevel,
	}, emptyPasswordSent, nil
}
