// 用途：`oneshort seed` 在同一交易內建立示範帳號、角色、公會、隊伍與公告。
// 冪等：重複執行時略過已存在的資料，示範訪客只在首次建立時附帶 24 小時有效 session。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// DemoGuildSeeder 接收已鎖定的啟用角色與所屬帳號，在建立示範隊伍前建立公會。
type DemoGuildSeeder interface {
	SeedDemoGuild(ctx context.Context, tx db.Tx, owners map[uuid.UUID]uuid.UUID) (int64, error)
}

// DemoPartySeeder 在示範帳號及角色已鎖定的交易內，依啟用角色與所屬帳號補建隊伍。
type DemoPartySeeder interface {
	SeedDemoParties(ctx context.Context, tx db.Tx, owners map[uuid.UUID]uuid.UUID) (int64, error)
}

// DemoAnnouncementSeeder 以已鎖定且身分相符的示範管理員建立歡迎公告。
type DemoAnnouncementSeeder interface {
	SeedDemoAnnouncement(ctx context.Context, tx db.Tx, adminID uuid.UUID) (int64, error)
}

// SeederDeps 是示範資料寫入所需的依賴。只建立身分時可省略 Guild、Parties 與 Announcement。
type SeederDeps struct {
	Tx           db.TxRunner
	Clock        clock.Clock
	Logger       *slog.Logger
	PINPepper    string
	Guild        DemoGuildSeeder
	Parties      DemoPartySeeder
	Announcement DemoAnnouncementSeeder
}

// Seeder 在單一交易內建立示範資料，不使用登入或外部服務。
type Seeder struct {
	tx           db.TxRunner
	clock        clock.Clock
	logger       *slog.Logger
	pinPepper    string
	guild        DemoGuildSeeder
	parties      DemoPartySeeder
	announcement DemoAnnouncementSeeder
}

// NewSeeder 建立示範資料寫入器。
func NewSeeder(d SeederDeps) *Seeder {
	if d.Tx == nil || d.Clock == nil {
		panic("identity: Seeder 的 Tx 與 Clock 不可為 nil")
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Seeder{
		tx: d.Tx, clock: d.Clock, logger: logger.With(slog.String("module", "identity")),
		pinPepper: d.PINPepper, guild: d.Guild, parties: d.Parties, announcement: d.Announcement,
	}
}

// DemoCharacter 是示範帳號底下的一個遊戲角色定義。
type DemoCharacter struct {
	ID         uuid.UUID
	Code       string
	PlayerCode string
	Name       string
	JobClassID int16
	Level      int
	IsPrimary  bool
}

// DemoAccount 是 `oneshort seed` 建立的示範帳號定義（可為管理員、一般會員或訪客）。
type DemoAccount struct {
	ID         uuid.UUID
	Kind       principal.Kind
	IsAdmin    bool
	PIN        string
	Characters []DemoCharacter
}

// SeedCounts 是本次 `SeedDemo` 實際新建的筆數。
type SeedCounts struct {
	Accounts      int64
	Characters    int64
	Guilds        int64
	Parties       int64
	Announcements int64
}

const (
	demoAdminAccountID   = "01900000-0000-7000-8000-000000000101"
	demoAdminCharacterID = "01900000-0000-7000-8000-000000000201"
	demoAdminCode        = "ADMIN01"
)

// DefaultDemoAccounts 回傳預設的三種身分示範帳號：管理員、一般會員（雙角色）與訪客。
func DefaultDemoAccounts() []DemoAccount {
	return []DemoAccount{
		{
			ID:      uuid.MustParse(demoAdminAccountID),
			Kind:    principal.KindMember,
			IsAdmin: true,
			PIN:     "1234",
			Characters: []DemoCharacter{
				{
					ID:         uuid.MustParse(demoAdminCharacterID),
					Code:       demoAdminCode,
					PlayerCode: "DEMO0001",
					Name:       "示範管理員",
					JobClassID: 112,
					Level:      200,
					IsPrimary:  true,
				},
			},
		},
		{
			ID:      uuid.MustParse("01900000-0000-7000-8000-000000000102"),
			Kind:    principal.KindMember,
			IsAdmin: false,
			PIN:     "1234",
			Characters: []DemoCharacter{
				{
					ID:         uuid.MustParse("01900000-0000-7000-8000-000000000202"),
					Code:       "DEMO01",
					PlayerCode: "DEMO0002",
					Name:       "示範黑騎士",
					JobClassID: 132,
					Level:      160,
					IsPrimary:  true,
				},
				{
					ID:         uuid.MustParse("01900000-0000-7000-8000-000000000203"),
					Code:       "DEMO01B",
					PlayerCode: "DEMO0003",
					Name:       "示範主教",
					JobClassID: 232,
					Level:      155,
					IsPrimary:  false,
				},
			},
		},
		{
			ID:      uuid.MustParse("01900000-0000-7000-8000-000000000103"),
			Kind:    principal.KindGuest,
			IsAdmin: false,
			PIN:     "",
			Characters: []DemoCharacter{
				{
					ID:         uuid.MustParse("01900000-0000-7000-8000-000000000204"),
					Code:       "",
					Name:       "示範訪客",
					JobClassID: 312,
					Level:      150,
					IsPrimary:  true,
				},
			},
		},
	}
}

type validatedDemoCharacter struct {
	id         uuid.UUID
	code       *string
	playerCode *string
	name       string
	jobClassID int16
	level      int16
	isPrimary  bool
}

type validatedDemoAccount struct {
	id             uuid.UUID
	kind           principal.Kind
	isAdmin        bool
	pin            string
	pinHash        *string
	guestSessionID uuid.UUID
	guestTokenHash []byte
	characters     []validatedDemoCharacter
}

func validateDemoAccounts(accounts []DemoAccount) ([]validatedDemoAccount, error) {
	if len(accounts) == 0 {
		return nil, errors.New("identity.SeedDemo: 示範帳號清單不能為空")
	}
	seenAccounts := make(map[uuid.UUID]bool, len(accounts))
	seenChars := map[uuid.UUID]bool{}
	seenCodes := map[string]bool{}
	seenPlayerCodes := map[string]bool{}
	out := make([]validatedDemoAccount, 0, len(accounts))

	for i, acc := range accounts {
		if acc.ID == uuid.Nil {
			return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] id 不能為空", i)
		}
		if seenAccounts[acc.ID] {
			return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] id %s 重複", i, acc.ID)
		}
		seenAccounts[acc.ID] = true

		switch acc.Kind {
		case principal.KindMember:
			if err := validatePIN(acc.PIN); err != nil {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] PIN 不合法: %w", i, err)
			}
			if len(acc.Characters) == 0 {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] 至少要有一個角色", i)
			}
		case principal.KindGuest:
			if acc.IsAdmin {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] 訪客帳號不能是管理員", i)
			}
			if acc.PIN != "" {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] 訪客帳號不能設定 PIN", i)
			}
			if len(acc.Characters) != 1 {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] 訪客帳號必須恰好有一個角色", i)
			}
		default:
			return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] 帳號種類 %q 不合法", i, acc.Kind)
		}

		primaryCount := 0
		chars := make([]validatedDemoCharacter, 0, len(acc.Characters))
		for j, ch := range acc.Characters {
			if ch.ID == uuid.Nil {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] id 不能為空", i, j)
			}
			if seenChars[ch.ID] {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] id %s 重複", i, j, ch.ID)
			}
			seenChars[ch.ID] = true

			var codePtr, playerCodePtr *string
			if acc.Kind == principal.KindGuest {
				if ch.Code != "" || ch.PlayerCode != "" {
					return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] 訪客角色不能有角色代碼或玩家代碼", i, j)
				}
			} else {
				norm, err := NormalizeCode(ch.Code)
				if err != nil {
					return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] 代碼不合法: %w", i, j, err)
				}
				if seenCodes[norm] {
					return nil, fmt.Errorf("identity.SeedDemo: 角色代碼 %s 重複", norm)
				}
				seenCodes[norm] = true
				codePtr = &norm
				playerCode, err := normalizePlayerCode(ch.PlayerCode)
				if err != nil {
					return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] 玩家代碼不合法: %w", i, j, err)
				}
				if seenPlayerCodes[playerCode] {
					return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] 玩家代碼重複", i, j)
				}
				seenPlayerCodes[playerCode] = true
				playerCodePtr = &playerCode
			}

			prof, err := validateRequiredProfile(&ch.Name, &ch.JobClassID, &ch.Level)
			if err != nil {
				return nil, fmt.Errorf("identity.SeedDemo: accounts[%d].characters[%d] 角色資料不合法: %w", i, j, err)
			}
			if ch.IsPrimary {
				primaryCount++
			}
			chars = append(chars, validatedDemoCharacter{
				id:         ch.ID,
				code:       codePtr,
				playerCode: playerCodePtr,
				name:       prof.name,
				jobClassID: prof.jobClassID,
				level:      prof.level,
				isPrimary:  ch.IsPrimary,
			})
		}
		if primaryCount != 1 {
			return nil, fmt.Errorf("identity.SeedDemo: accounts[%d] 必須恰好有一個主要角色，實際為 %d", i, primaryCount)
		}
		out = append(out, validatedDemoAccount{
			id:         acc.ID,
			kind:       acc.Kind,
			isAdmin:    acc.IsAdmin,
			pin:        acc.PIN,
			characters: chars,
		})
	}
	return out, nil
}

// SeedDemo 在單一交易內冪等寫入示範資料，並回傳本次新建的筆數。
func (m *Seeder) SeedDemo(ctx context.Context, accounts []DemoAccount) (SeedCounts, error) {
	if m.pinPepper == "" {
		return SeedCounts{}, errors.New("identity.SeedDemo: 缺少 PINPepper")
	}
	validated, err := validateDemoAccounts(accounts)
	if err != nil {
		return SeedCounts{}, err
	}

	// 交易外預先雜湊 PIN 與產生訪客 session 識別，避免在資料庫交易內消耗 CPU 或重試時重複產生。
	hashes := make(map[string]string, len(validated))
	for i := range validated {
		if validated[i].kind == principal.KindGuest {
			_, tokenHash, tokErr := crypto.NewToken()
			if tokErr != nil {
				return SeedCounts{}, tokErr
			}
			ids, idErr := newIDs(1)
			if idErr != nil {
				return SeedCounts{}, idErr
			}
			validated[i].guestSessionID = ids[0]
			validated[i].guestTokenHash = tokenHash
			continue
		}
		h, ok := hashes[validated[i].pin]
		if !ok {
			h, err = crypto.HashPIN(validated[i].pin, m.pinPepper)
			if err != nil {
				return SeedCounts{}, err
			}
			hashes[validated[i].pin] = h
		}
		pinHash := h
		validated[i].pinHash = &pinHash
	}

	ids := make([]uuid.UUID, len(validated))
	for i, acc := range validated {
		ids[i] = acc.id
	}
	var result SeedCounts
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		now := m.clock.Now()
		q := sqlcgen.New(tx)
		var counts SeedCounts

		locked, err := lockAccountsNoKeyUpdate(ctx, q, ids)
		if err != nil {
			return err
		}
		type candidate struct {
			account validatedDemoAccount
			created bool
		}
		candidates := make([]candidate, 0, len(validated))
		for _, acc := range validated {
			row, exists := locked[acc.id]
			if exists && (row.Kind != string(acc.kind) || row.IsAdmin != acc.isAdmin || row.MergedInto != nil || row.GuestExpiredAt != nil) {
				continue
			}
			if !exists {
				if acc.kind == principal.KindMember {
					codes := make([]string, 0, len(acc.characters))
					for _, ch := range acc.characters {
						if ch.code != nil {
							codes = append(codes, *ch.code)
						}
					}
					used, err := q.CountCharactersByCodes(ctx, codes)
					if err != nil {
						return fmt.Errorf("identity.SeedDemo: 檢查角色代碼是否已被使用失敗: %w", err)
					}
					if used > 0 {
						continue
					}
				}
				n, err := q.InsertDemoAccount(ctx, sqlcgen.InsertDemoAccountParams{
					ID:        acc.id,
					Kind:      string(acc.kind),
					IsAdmin:   acc.isAdmin,
					PinHash:   acc.pinHash,
					CreatedAt: now,
				})
				if err != nil {
					return fmt.Errorf("identity.SeedDemo: 寫入示範帳號失敗: %w", err)
				}
				if n == 0 {
					// 另一個寫入者已取得同一帳號，本次沒有鎖住它。
					continue
				}
				candidates = append(candidates, candidate{account: acc, created: true})
				continue
			}
			candidates = append(candidates, candidate{account: acc})
		}

		// 示範資料和一般會員共用唯一索引。先鎖齊新代碼，避免在會員檢查後搶先寫入。
		var playerCodes []string
		for _, c := range candidates {
			for _, ch := range c.account.characters {
				if ch.playerCode != nil {
					playerCodes = append(playerCodes, *ch.playerCode)
				}
			}
		}
		if len(playerCodes) > 0 {
			if err := q.LockPlayerCodes(ctx, playerCodes); err != nil {
				return fmt.Errorf("identity.SeedDemo: 鎖定示範玩家代碼失敗: %w", err)
			}
		}
		ready := make([]validatedDemoAccount, 0, len(candidates))
		for _, c := range candidates {
			acc := c.account
			var inserted int64
			for _, ch := range acc.characters {
				n, err := q.InsertDemoCharacter(ctx, sqlcgen.InsertDemoCharacterParams{
					ID:         ch.id,
					AccountID:  acc.id,
					Code:       ch.code,
					PlayerCode: ch.playerCode,
					Name:       ch.name,
					JobClassID: ch.jobClassID,
					Level:      ch.level,
					IsPrimary:  ch.isPrimary,
					CreatedAt:  now,
				})
				if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
					return fmt.Errorf("identity.SeedDemo: 職業代碼 %d 不存在，請先執行 oneshort seed-catalog: %w", ch.jobClassID, err)
				}
				if err != nil {
					return fmt.Errorf("identity.SeedDemo: 寫入示範角色失敗: %w", err)
				}
				inserted += n
			}

			// 代碼預查後仍可能有玩家搶先註冊。新帳號必須建齊角色，既有帳號則允許略過重複角色。
			if c.created && inserted != int64(len(acc.characters)) {
				n, err := q.DeleteIncompleteDemoAccount(ctx, sqlcgen.DeleteIncompleteDemoAccountParams{ID: acc.id, CreatedAt: now})
				if err != nil {
					return fmt.Errorf("identity.SeedDemo: 撤回不完整的示範帳號失敗: %w", err)
				}
				if n != 1 {
					return errors.New("identity.SeedDemo: 未撤回不完整的示範帳號")
				}
				continue
			}

			if c.created && acc.kind == principal.KindGuest {
				if err := q.CreateSession(ctx, sqlcgen.CreateSessionParams{
					ID:                 acc.guestSessionID,
					TokenHash:          acc.guestTokenHash,
					AccountID:          acc.id,
					CurrentCharacterID: &acc.characters[0].id,
					CreatedAt:          now,
					ExpiresAt:          now.Add(guestSessionWindow),
				}); err != nil {
					return fmt.Errorf("identity.SeedDemo: 建立示範訪客 session 失敗: %w", err)
				}
			}
			if c.created {
				counts.Accounts++
			}
			counts.Characters += inserted
			ready = append(ready, acc)
		}

		var owners map[uuid.UUID]uuid.UUID
		if m.guild != nil || m.parties != nil || m.announcement != nil {
			owners, err = lockDemoOwners(ctx, q, ready)
			if err != nil {
				return err
			}
		}
		if m.guild != nil {
			counts.Guilds, err = m.guild.SeedDemoGuild(ctx, tx, owners)
			if err != nil {
				return fmt.Errorf("identity.SeedDemo: 建立示範公會失敗: %w", err)
			}
		}
		if m.parties != nil {
			counts.Parties, err = m.parties.SeedDemoParties(ctx, tx, owners)
			if err != nil {
				return fmt.Errorf("identity.SeedDemo: 建立示範隊伍失敗: %w", err)
			}
		}
		if m.announcement != nil {
			if adminID := demoAnnouncementAuthor(ready, owners); adminID != uuid.Nil {
				counts.Announcements, err = m.announcement.SeedDemoAnnouncement(ctx, tx, adminID)
				if err != nil {
					return fmt.Errorf("identity.SeedDemo: 建立示範公告失敗: %w", err)
				}
			}
		}
		result = counts
		return nil
	})
	if err != nil {
		return SeedCounts{}, err
	}
	m.logger.InfoContext(ctx, "示範帳號資料已寫入",
		slog.Int64("accounts", result.Accounts),
		slog.Int64("characters", result.Characters),
		slog.Int64("guilds", result.Guilds),
		slog.Int64("parties", result.Parties),
		slog.Int64("announcements", result.Announcements),
	)
	return result, nil
}

// demoAnnouncementAuthor 只接受預設管理員，即使傳入自訂的示範資料也不能改用其他身分發公告。
func demoAnnouncementAuthor(accounts []validatedDemoAccount, owners map[uuid.UUID]uuid.UUID) uuid.UUID {
	accountID, characterID := uuid.MustParse(demoAdminAccountID), uuid.MustParse(demoAdminCharacterID)
	if owners[characterID] != accountID {
		return uuid.Nil
	}
	for _, acc := range accounts {
		if acc.id != accountID || !acc.isAdmin {
			continue
		}
		for _, ch := range acc.characters {
			if ch.id == characterID && ch.code != nil && *ch.code == demoAdminCode {
				return accountID
			}
		}
	}
	return uuid.Nil
}

// lockDemoOwners 排除已停用、轉移或改過代碼的示範角色。
func lockDemoOwners(ctx context.Context, q *sqlcgen.Queries, accounts []validatedDemoAccount) (map[uuid.UUID]uuid.UUID, error) {
	type owner struct {
		accountID uuid.UUID
		code      string
	}
	var ids []uuid.UUID
	expected := make(map[uuid.UUID]owner)
	for _, acc := range accounts {
		for _, ch := range acc.characters {
			if ch.code != nil {
				ids = append(ids, ch.id)
				expected[ch.id] = owner{accountID: acc.id, code: *ch.code}
			}
		}
	}
	chars, err := q.LockCharacters(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("identity.SeedDemo: 鎖定示範角色失敗: %w", err)
	}
	active := make(map[uuid.UUID]uuid.UUID, len(chars))
	for _, ch := range chars {
		want := expected[ch.ID]
		if ch.DeletedAt == nil && ch.Code != nil && *ch.Code == want.code && ch.AccountID == want.accountID {
			active[ch.ID] = ch.AccountID
		}
	}
	return active, nil
}
