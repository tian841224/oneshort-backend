//go:build integration

// 用途：guild 用例的整合測試（需要真的 PostgreSQL 與 Redis）：驗證建立、三態更新、
// 密碼切換與雜湊、人數上限、解散、並發更新與解散，以及失敗交易回滾。

package guild_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type guildEnv struct {
	pool *db.Pool
	clk  *testkit.Clock
	mod  *guild.Module
}

func newGuildEnv(t *testing.T) guildEnv {
	t.Helper()
	pool := testkit.NewDB(t)
	redisClient := testkit.NewRedis(t)
	clk := testkit.NewClock()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tx := db.NewRunner(pool, db.Hooks{})

	_, err := pool.Exec(t.Context(), `INSERT INTO catalog.job_classes (id, name) VALUES (100, '戰士')`)
	require.NoError(t, err)

	ob := outbox.NewWriter(clk)
	idMod := identity.New(identity.Deps{
		Pool:      pool,
		Tx:        tx,
		Redis:     redisClient,
		Clock:     clk,
		Logger:    logger,
		Sessions:  realtime.NewControl(redisClient, logger),
		Outbox:    ob,
		PINPepper: "test-pepper",
	})
	limiter := ratelimit.New(redisClient, clk, logger, ratelimit.Hooks{})
	images := imagefetch.NewFake()
	images.Set("https://example.com/icon.png", imagefetch.Image{Data: []byte("\x89PNG"), ContentType: "image/png"})
	mod := guild.New(guild.Deps{
		Pool:     pool,
		Tx:       tx,
		Clock:    clk,
		Logger:   logger,
		Outbox:   ob,
		Identity: idMod,
		Limiter:  limiter,
		Images:   images,
	})
	notifications := messaging.New(messaging.Deps{Pool: pool, Tx: tx, Clock: clk, Outbox: ob, Logger: logger})
	keys, err := crypto.ParseKeyring("k1:YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE=")
	require.NoError(t, err)
	parties := party.New(party.Deps{
		Pool: pool, Tx: tx, Clock: clk, Logger: logger, Outbox: ob,
		Identity: idMod, Messaging: notifications, PasswordKeys: keys,
		Catalog: catalog.New(catalog.Deps{Pool: pool, Tx: tx, Logger: logger}),
		Limiter: limiter,
	})
	parties.Wire(mod)
	mod.Wire(parties, notifications)
	return guildEnv{pool: pool, clk: clk, mod: mod}
}

func (e guildEnv) createMemberAccount(t *testing.T, code string) principal.Principal {
	t.Helper()
	ctx := t.Context()
	accID := uuid.New()
	charID := uuid.New()
	sessID := uuid.New()
	now := e.clk.Now()
	_, err := e.pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, pin_hash, created_at) VALUES ($1, 'MEMBER', 'h', $2)`, accID, now)
	require.NoError(t, err)
	_, err = e.pool.Exec(ctx, `INSERT INTO identity.characters (id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 100, 120, true, $5, $5)`, charID, accID, code, "角色"+code, now)
	require.NoError(t, err)
	_, tokHash, err := crypto.NewToken()
	require.NoError(t, err)
	_, err = e.pool.Exec(ctx, `INSERT INTO identity.sessions (id, token_hash, account_id, current_character_id, created_at, last_seen_at, expires_at, absolute_expires_at)
		VALUES ($1, $2, $3, $4, $5, $5, $6, $6)`, sessID, tokHash, accID, charID, now, now.Add(24*time.Hour))
	require.NoError(t, err)
	return principal.Principal{
		AccountID:   accID,
		Kind:        principal.KindMember,
		CharacterID: charID,
		SessionID:   sessID,
	}
}

func TestGuildUseCases_CreateUpdateDisbandAndRollback(t *testing.T) {
	env := newGuildEnv(t)
	ctx := t.Context()
	leader := env.createMemberAccount(t, "GLD01")
	other := env.createMemberAccount(t, "GLD02")

	// 建立 PASSWORD 公會並清洗 HTML；無效標籤被清除。
	cap10 := int32(10)
	created, err := env.mod.CreateGuild(ctx, leader, guild.CreateInput{
		Name:            "  冒險者公會  ",
		DescriptionHTML: `<script>alert(1)</script><p>歡迎<strong>加入</strong></p>`,
		IconURL:         "https://example.com/icon.png",
		JoinMode:        domain.JoinModePassword,
		Password:        "secret123",
		Capacity:        &cap10,
		MinLevel:        50,

		ImageQuotaSubject: "ip:" + uuid.NewString(),
	})
	require.NoError(t, err)
	require.Equal(t, "冒險者公會", created.Name)
	require.NotNil(t, created.DescriptionHTML)
	require.Equal(t, "<p>歡迎<strong>加入</strong></p>", *created.DescriptionHTML)
	require.Equal(t, domain.JoinModePassword, created.JoinMode)
	require.Equal(t, int32(1), created.MemberCount)
	require.NotNil(t, created.MyRole)
	require.Equal(t, domain.RoleLeader, *created.MyRole)

	// 資料庫確實儲存雜湊後的密碼而非明文。
	var storedHash *string
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT password_hash FROM guild.guilds WHERE id = $1`, created.ID).Scan(&storedHash))
	require.NotNil(t, storedHash)
	require.NotEqual(t, "secret123", *storedHash)
	ok, err := crypto.VerifyPassword("secret123", *storedHash)
	require.NoError(t, err)
	require.True(t, ok)

	// 非成員不可更新（回 NotFound，不洩漏存在與否）。
	_, err = env.mod.UpdateGuild(ctx, other, created.ID, guild.UpdateInput{Name: opt.Of("被改名")})
	testkit.RequireCode(t, err, domain.ErrNotFound.Code)

	// 補一名一般成員進資料庫以驗證人數下限與解散清除。
	_, err = env.pool.Exec(ctx, `INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at) VALUES ($1, $2, 'MEMBER', $3)`,
		created.ID, other.AccountID, env.clk.Now())
	require.NoError(t, err)

	// 一般成員嘗試更新或解散回 GUILD_FORBIDDEN。
	_, err = env.mod.UpdateGuild(ctx, other, created.ID, guild.UpdateInput{Name: opt.Of("篡位")})
	testkit.RequireCode(t, err, domain.ErrForbidden.Code)
	err = env.mod.DisbandGuild(ctx, other, created.ID)
	testkit.RequireCode(t, err, domain.ErrForbidden.Code)

	// 人數上限不可小於目前人數（2）。
	_, err = env.mod.UpdateGuild(ctx, leader, created.ID, guild.UpdateInput{Capacity: opt.Of(int32(1))})
	testkit.RequireCode(t, err, domain.ErrCapacityTooSmall.Code)

	// 維持 PASSWORD 不帶密碼沿用原密碼，且可清空描述與重設門檻。
	env.clk.Advance(time.Minute)
	updated, err := env.mod.UpdateGuild(ctx, leader, created.ID, guild.UpdateInput{
		DescriptionHTML: opt.Of("<p><br></p>"),
		IconURL:         opt.Null[string](),
		Capacity:        opt.Of(int32(0)),
		MinLevel:        opt.Null[int16](),
	})
	require.NoError(t, err)
	require.Nil(t, updated.DescriptionHTML)
	require.Nil(t, updated.IconURL)
	require.Nil(t, updated.Capacity)
	require.Equal(t, int16(0), updated.MinLevel)
	var sameHash *string
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT password_hash FROM guild.guilds WHERE id = $1`, created.ID).Scan(&sameHash))
	require.Equal(t, storedHash, sameHash)

	// 切換為 OPEN 清除密碼雜湊。
	updated, err = env.mod.UpdateGuild(ctx, leader, created.ID, guild.UpdateInput{
		JoinMode: opt.Of(domain.JoinModeOpen),
	})
	require.NoError(t, err)
	require.Equal(t, domain.JoinModeOpen, updated.JoinMode)
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT password_hash FROM guild.guilds WHERE id = $1`, created.ID).Scan(&sameHash))
	require.Nil(t, sameHash)

	// 解散：停用公會、清空所有成員、寫入 guild.disbanded 與每位成員的撤銷事件。
	require.NoError(t, env.mod.DisbandGuild(ctx, leader, created.ID))
	var active bool
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT is_active FROM guild.guilds WHERE id = $1`, created.ID).Scan(&active))
	require.False(t, active)
	var memberCount int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT count(*) FROM guild.guild_members WHERE guild_id = $1`, created.ID).Scan(&memberCount))
	require.Zero(t, memberCount)

	var revokeCount int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events WHERE type = 'subscription.revoked'`).Scan(&revokeCount))
	require.Equal(t, 2, revokeCount)

	var disbandedEvents int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events WHERE type = $1`, events.TypeGuildDisbanded).Scan(&disbandedEvents))
	require.Equal(t, 3, disbandedEvents) // 1 筆給 guild room + 2 筆給成員 account room

	// 重複解散回 GUILD_NOT_FOUND。
	testkit.RequireCode(t, env.mod.DisbandGuild(ctx, leader, created.ID), domain.ErrNotFound.Code)
}

func TestGuildUseCases_ConcurrentDisbandAndUpdate(t *testing.T) {
	env := newGuildEnv(t)
	ctx := t.Context()
	leader := env.createMemberAccount(t, "CONCL")

	created, err := env.mod.CreateGuild(ctx, leader, guild.CreateInput{
		Name:     "並發公會",
		JoinMode: domain.JoinModeOpen,
	})
	require.NoError(t, err)

	// 多個 goroutine 並發解散與更新：解散只能成功一次，其餘解散／更新在解散後不得再成功。
	errs := testkit.RunConcurrently(4, func(i int) error {
		if i%2 == 0 {
			return env.mod.DisbandGuild(context.Background(), leader, created.ID)
		}
		_, err := env.mod.UpdateGuild(context.Background(), leader, created.ID, guild.UpdateInput{
			Name: opt.Of("更新後名稱"),
		})
		return err
	})

	disbandSuccess := 0
	for i, err := range errs {
		if i%2 == 0 {
			if err == nil {
				disbandSuccess++
			} else {
				testkit.RequireCode(t, err, domain.ErrNotFound.Code)
			}
			continue
		}
		if err != nil {
			testkit.RequireCode(t, err, domain.ErrNotFound.Code)
		}
	}
	require.Equal(t, 1, disbandSuccess)
}

func TestGuildUseCases_RevokedSessionDoesNotPersist(t *testing.T) {
	env := newGuildEnv(t)
	ctx := t.Context()
	leader := env.createMemberAccount(t, "RVK01")

	created, err := env.mod.CreateGuild(ctx, leader, guild.CreateInput{
		Name:     "正常公會",
		JoinMode: domain.JoinModeOpen,
	})
	require.NoError(t, err)

	// 撤銷 session 後再執行建立、更新與解散，均應在交易內重驗失敗且不改動資料庫或 outbox。
	_, err = env.pool.Exec(ctx, `UPDATE identity.sessions SET revoked_at = $2 WHERE id = $1`, leader.SessionID, env.clk.Now())
	require.NoError(t, err)

	_, err = env.mod.CreateGuild(ctx, leader, guild.CreateInput{
		Name:     "失效建立",
		JoinMode: domain.JoinModeOpen,
	})
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)

	_, err = env.mod.UpdateGuild(ctx, leader, created.ID, guild.UpdateInput{
		Name: opt.Of("失效更新"),
	})
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)

	err = env.mod.DisbandGuild(ctx, leader, created.ID)
	testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)

	var guildCount int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT count(*) FROM guild.guilds`).Scan(&guildCount))
	require.Equal(t, 1, guildCount)
	var name string
	var active bool
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT name, is_active FROM guild.guilds WHERE id = $1`, created.ID).Scan(&name, &active))
	require.Equal(t, "正常公會", name)
	require.True(t, active)

	var outboxCount int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&outboxCount))
	require.Equal(t, 1, outboxCount)
}
