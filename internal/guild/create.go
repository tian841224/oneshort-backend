// 用途：建立公會的寫入用例：交易外驗證輸入、清洗 HTML、雜湊密碼與驗證圖示，交易內鎖定 session、授權、寫入公會與會長成員及即時事件。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/iconfile"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/sanitize"
)

// CreateInput 是建立公會的輸入。
type CreateInput struct {
	Name            string
	DescriptionHTML string
	IconBase64      *string
	JoinMode        domain.JoinMode
	Password        string
	Capacity        *int32
	MinLevel        int16
	// ImageQuotaSubject 是圖示上傳額度的來源 IP 識別值。
	ImageQuotaSubject string
}

// CreateGuild 建立新公會，並將建立者設為唯一會長。
func (m *Module) CreateGuild(ctx context.Context, p principal.Principal, in CreateInput) (Detail, error) {
	if err := domain.CanCreate(actorOf(p)); err != nil {
		return Detail{}, err
	}
	if !in.JoinMode.Valid() {
		return Detail{}, domain.ErrJoinModeInvalid
	}
	if _, err := domain.ValidateName(in.Name); err != nil {
		return Detail{}, err
	}
	sanitized := sanitize.GuildHTML(in.DescriptionHTML)
	descHTML := domain.SanitizedHTML{HTML: sanitized.HTML, VisibleRunes: sanitized.VisibleRunes}
	if _, err := domain.ValidateDescription(descHTML); err != nil {
		return Detail{}, err
	}
	if _, err := domain.ValidateCapacity(in.Capacity, 1); err != nil {
		return Detail{}, err
	}
	if err := domain.ValidateMinLevel(in.MinLevel); err != nil {
		return Detail{}, err
	}

	var passwordHash *string
	if in.JoinMode == domain.JoinModePassword {
		if in.Password == "" {
			return Detail{}, domain.ErrPasswordRequired
		}
		if err := domain.ValidatePassword(in.Password); err != nil {
			return Detail{}, err
		}
		h, err := crypto.HashPassword(in.Password)
		if err != nil {
			return Detail{}, fmt.Errorf("guild.CreateGuild: 雜湊密碼失敗: %w", err)
		}
		passwordHash = &h
	} else if in.Password != "" {
		return Detail{}, domain.ErrInvalid.WithFields(apperr.FieldError{
			Field: "password", Code: domain.ErrInvalid.Code, Message: "非密碼加入方式不能設定密碼",
		})
	}

	icon, err := iconfile.Prepare(ctx, in.IconBase64, m.limiter, in.ImageQuotaSubject, domain.ErrInvalid)
	if err != nil {
		return Detail{}, err
	}

	guildID, err := uuid.NewV7()
	if err != nil {
		return Detail{}, fmt.Errorf("guild.CreateGuild: 產生公會 ID 失敗: %w", err)
	}

	var out Detail
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := domain.CanCreate(actorOf(fresh)); err != nil {
			return err
		}
		now := m.clock.Now()
		agg, err := domain.NewGuild(domain.NewInput{
			ID:           guildID,
			CreatorID:    fresh.AccountID,
			Name:         in.Name,
			Description:  descHTML,
			JoinMode:     in.JoinMode,
			PasswordHash: passwordHash,
			Capacity:     in.Capacity,
			MinLevel:     in.MinLevel,
			Now:          now,
		})
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		if err := insertNewGuild(ctx, q, agg.Snapshot()); err != nil {
			return err
		}
		if icon != nil {
			if err := writeGuildIcon(ctx, q, guildID, icon); err != nil {
				return err
			}
		}
		if err := m.publish(ctx, tx, agg.PullEvents(), nil); err != nil {
			return err
		}
		d, err := getGuildDetail(ctx, q, fresh, guildID)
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

// 新公會的建立者同時是首位會長。
func insertNewGuild(ctx context.Context, q *sqlcgen.Queries, snap domain.Snapshot) error {
	if snap.CreatedBy == nil {
		return domain.ErrInvalid
	}
	if err := q.InsertGuild(ctx, sqlcgen.InsertGuildParams{
		ID:              snap.ID,
		Name:            snap.Name,
		DescriptionHtml: snap.DescriptionHTML,
		JoinMode:        string(snap.JoinMode),
		PasswordHash:    snap.PasswordHash,
		Capacity:        snap.Capacity,
		MinLevel:        snap.MinLevel,
		IsActive:        snap.IsActive,
		CreatedBy:       snap.CreatedBy,
		CreatedAt:       snap.CreatedAt,
		UpdatedAt:       snap.UpdatedAt,
	}); err != nil {
		return fmt.Errorf("guild.CreateGuild: 新增公會失敗: %w", err)
	}
	if err := q.InsertGuildMember(ctx, sqlcgen.InsertGuildMemberParams{
		GuildID:   snap.ID,
		AccountID: *snap.CreatedBy,
		Role:      string(domain.RoleLeader),
		JoinedAt:  snap.CreatedAt,
	}); err != nil {
		return fmt.Errorf("guild.CreateGuild: 新增會長成員失敗: %w", err)
	}
	return nil
}
