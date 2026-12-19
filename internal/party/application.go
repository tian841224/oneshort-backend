// 用途：申請加入、審核與取消的寫入用例。接受申請時一次鎖住受影響的隊伍集合（本隊，以及本隊是即時隊伍時
// 該帳號有待審申請的其他即時隊伍），在同一交易內建立成員、重算狀態、取消失效的申請並登記通知與事件。

package party

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// ApplicationStatus 是申請的處理狀態。
type ApplicationStatus string

const (
	applicationPending   ApplicationStatus = "PENDING"
	applicationAccepted  ApplicationStatus = "ACCEPTED"
	applicationRejected  ApplicationStatus = "REJECTED"
	applicationCancelled ApplicationStatus = "CANCELLED"
)

// 申請被取消的原因（寫入 party_applications.cancel_reason）。
const (
	cancelByApplicant       = "APPLICANT"
	cancelAcceptedElsewhere = "ACCEPTED_ELSEWHERE"
	cancelNoCompatibleSlot  = "NO_COMPATIBLE_SLOT"
	cancelRemovedByEdit     = "REMOVED_BY_EDIT"
)

// Application 是申請的狀態。
type Application struct {
	ID              uuid.UUID
	PartyID         uuid.UUID
	CharacterID     uuid.UUID
	PreferredSlotID *uuid.UUID
	Status          ApplicationStatus
	CreatedAt       time.Time
	DecidedAt       *time.Time
}

// ApplyInput 是申請加入的輸入。ClientIP 是已正規化的來源 IP key，只用於密碼限流。
type ApplyInput struct {
	PartyID         uuid.UUID
	CharacterID     uuid.UUID
	PreferredSlotID *uuid.UUID
	TargetSlotID    *uuid.UUID
	Password        string
	ClientIP        string
}

// Apply 以呼叫者名下的角色申請加入隊伍。隊伍免審核時，同一交易內直接接受並回傳已接受的申請。
func (m *Module) Apply(ctx context.Context, p principal.Principal, in ApplyInput) (Application, error) {
	return m.admit(ctx, p, in, false)
}

// JoinInput 指定進房或直接加入的角色與目標席位。ClientIP 是已正規化的來源 IP key，只用於密碼限流。
type JoinInput struct {
	PartyID, CharacterID uuid.UUID
	SlotID               *uuid.UUID
	Password, ClientIP   string
}

// JoinParty 將角色直接加入免審核的開放房或密碼房，支援指定目標席位，重送不重複建立成員。
func (m *Module) JoinParty(ctx context.Context, p principal.Principal, in JoinInput) error {
	_, err := m.admit(ctx, p, ApplyInput{PartyID: in.PartyID, CharacterID: in.CharacterID, TargetSlotID: in.SlotID, Password: in.Password, ClientIP: in.ClientIP}, true)
	return err
}

// admit 共用身分、密碼和鎖定流程，直接加入不建立申請。
func (m *Module) admit(ctx context.Context, p principal.Principal, in ApplyInput, direct bool) (Application, error) {
	if !p.HasSession() {
		return Application{}, apperr.ErrSessionRequired
	}
	q := sqlcgen.New(m.pool)
	pre, err := q.GetPartyForApply(ctx, in.PartyID)
	if db.IsNoRows(err) {
		return Application{}, ErrNotFound
	}
	if err != nil {
		return Application{}, fmt.Errorf("party.Apply: 查詢隊伍失敗: %w", err)
	}
	policy := policyOf(pre.Kind, pre.Scope, pre.Timing)
	if !policy.Supported() || !joinable(pre.Status) {
		return Application{}, ErrNotFound
	}
	if _, err := partyGuildOfficer(ctx, q, policy, pre.GuildID, p.AccountID); err != nil {
		return Application{}, err
	}
	if direct {
		if !policy.DirectJoinAllowed(pre.RequiresApproval) {
			return Application{}, ErrJoinMethodInvalid
		}
	} else {
		if !policy.ApplicationAllowed(pre.RequiresApproval) {
			return Application{}, ErrJoinMethodInvalid
		}
	}
	autoAccept := !pre.RequiresApproval
	affected, err := affectedParties(ctx, q, in.PartyID, []uuid.UUID{p.AccountID}, autoAccept && policy.Exclusive())
	if err != nil {
		return Application{}, err
	}

	spent, mustCheckPassword, err := m.spendApplyPasswordAttempt(ctx, p, pre.RequiresPassword && (!direct || in.Password != ""), in)
	if err != nil {
		return Application{}, err
	}
	var appID uuid.UUID
	if !direct {
		appID, err = uuid.NewV7()
		if err != nil {
			return Application{}, fmt.Errorf("party.Apply: 產生申請 ID 失敗: %w", err)
		}
	}
	memberID, err := uuid.NewV7()
	if err != nil {
		return Application{}, fmt.Errorf("party.Apply: 產生成員 ID 失敗: %w", err)
	}

	var out Application
	var refund bool
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		// 只有比對出密碼錯誤才算一次猜測；其他原因失敗都不是猜測，額度要退還。
		refund, out = true, Application{}
		q := sqlcgen.New(tx)
		char, fresh, err := m.identity.LockOwnedCharacter(ctx, tx, p, in.CharacterID)
		if err != nil {
			return err
		}
		locked, err := m.lockPartySet(ctx, tx, affected, in.PartyID, fresh.AccountID)
		if err != nil {
			return err
		}
		if !joinable(locked.Status) {
			return ErrNotFound
		}
		if locked.RequiresPassword != pre.RequiresPassword || locked.RequiresApproval != pre.RequiresApproval || locked.AllowUnlinked != pre.AllowUnlinked ||
			locked.Policy != policy {
			return ErrConcurrentChange
		}
		isMember, err := q.IsCharacterMember(ctx, sqlcgen.IsCharacterMemberParams{PartyID: in.PartyID, CharacterID: &in.CharacterID})
		if err != nil {
			return fmt.Errorf("party.Apply: 查詢成員失敗: %w", err)
		}
		if isMember && direct {
			if in.TargetSlotID != nil {
				rows, err := q.ListPartySlots(ctx, in.PartyID)
				if err != nil {
					return fmt.Errorf("party.JoinParty: 查詢席位失敗: %w", err)
				}
				for _, r := range rows {
					if r.CharacterID != nil && *r.CharacterID == in.CharacterID && r.ID != *in.TargetSlotID {
						return ErrAlreadyMember
					}
				}
			}
			return nil
		}
		actor, err := m.applicantIdentity(ctx, tx, fresh, !locked.AllowUnlinked)
		if err != nil {
			return err
		}
		if err := locked.Policy.CheckApplicant(actor, locked.AllowUnlinked); err != nil {
			return err
		}
		if err := checkKickLimit(ctx, q, in.PartyID, fresh.AccountID); err != nil {
			return err
		}
		var verified bool
		if locked.RequiresPassword {
			access, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: in.PartyID, AccountID: fresh.AccountID})
			if err != nil {
				return fmt.Errorf("party.Apply: 查詢帳號資格失敗: %w", err)
			}
			// 申請未附密碼時，只有預判為隊長的帳號會通過交易外的檢查。
			if !direct && in.Password == "" && !policy.PasswordExempt(access.IsLeader) {
				return ErrConcurrentChange
			}
			var hasGrant bool
			if direct && in.Password == "" {
				hasGrant, err = q.HasActivePasswordGrant(ctx, sqlcgen.HasActivePasswordGrantParams{PartyID: in.PartyID, AccountID: fresh.AccountID, Now: m.clock.Now()})
				if err != nil {
					return fmt.Errorf("party.JoinParty: 查詢密碼授權失敗: %w", err)
				}
			}
			verified, err = m.checkAdmissionPassword(locked, access, hasGrant, in.Password, mustCheckPassword)
			if err != nil {
				refund = !errors.Is(err, ErrPasswordIncorrect)
				return err
			}
		}
		if isMember {
			return ErrAlreadyMember
		}
		if autoAccept && policy.Exclusive() {
			if err := ensureAffectedUnchanged(ctx, q, affected, in.PartyID, fresh.AccountID); err != nil {
				return err
			}
			if err := checkActivity(ctx, q, in.PartyID, fresh.AccountID); err != nil {
				return err
			}
		}
		if direct {
			_, err := m.acceptApplication(ctx, tx, acceptRequest{party: locked, policy: policy, affected: affected, memberID: memberID, targetSlotID: in.TargetSlotID, applicant: applicantOf(char), auto: true, quickVerified: verified})
			return err
		}
		slots, err := q.ListSlotOpenings(ctx, in.PartyID)
		if err != nil {
			return fmt.Errorf("party.Apply: 查詢席位失敗: %w", err)
		}
		if err := checkPreferredSlot(slots, in.PreferredSlotID); err != nil {
			return err
		}
		cand := domain.Candidate{JobClassID: char.JobClassID, Level: char.Level}
		if _, ok := domain.BestSlot(openingsOf(slots), cand); !ok {
			return ErrNoCompatibleSlot
		}

		var visitStart *int64
		if policy.VisitorsAllowed() {
			if autoAccept {
				if visitStart, err = visitChatStart(ctx, q, locked.ID, fresh.AccountID); err != nil {
					return err
				}
			}
			if err := m.suspendVisitForApplication(ctx, tx, locked.ID, fresh); err != nil {
				return err
			}
		}
		now := m.clock.Now()
		if err := q.InsertApplication(ctx, sqlcgen.InsertApplicationParams{
			ID: appID, PartyID: in.PartyID, CharacterID: in.CharacterID, PreferredSlotID: in.PreferredSlotID, CreatedAt: now,
		}); err != nil {
			if db.IsUniqueViolation(err, "party_applications_pending_uq") {
				return ErrApplicationExists
			}
			return fmt.Errorf("party.Apply: 寫入申請失敗: %w", err)
		}
		out = Application{ID: appID, PartyID: in.PartyID, CharacterID: in.CharacterID, PreferredSlotID: in.PreferredSlotID, Status: applicationPending, CreatedAt: now}
		if autoAccept {
			if _, err := m.acceptApplication(ctx, tx, acceptRequest{
				party: locked, policy: policy, affected: affected,
				appID: appID, memberID: memberID,
				applicant: applicantOf(char), auto: true, visitChatAfterID: visitStart,
			}); err != nil {
				return err
			}
			out.Status, out.DecidedAt = applicationAccepted, &now
			return nil
		}
		if policy.Exclusive() {
			if cancelled, err := m.cancelIfOccupied(ctx, tx, &out, fresh.AccountID, now); err != nil || cancelled {
				return err
			}
		}
		return m.announceApplication(ctx, tx, q, locked.ID, appID, char.ID, fresh.AccountID, now)
	})
	if refund && spent.subjects != nil {
		m.refundPasswordAttempt(ctx, spent)
	}
	if err != nil {
		return Application{}, err
	}
	return out, nil
}

// spendApplyPasswordAttempt 在隊伍有密碼、而申請人預判不是隊長帳號時，先扣密碼嘗試額度（隊長身分在交易內以最新資料重驗）。
// 回傳 mustCheck 表示交易內要比對密碼；沒有帶密碼不算猜測，直接回 PARTY_PASSWORD_REQUIRED。
func (m *Module) spendApplyPasswordAttempt(ctx context.Context, p principal.Principal, requiresPassword bool, in ApplyInput) (passwordSpend, bool, error) {
	if !requiresPassword {
		return passwordSpend{}, false, nil
	}
	isLeader, err := sqlcgen.New(m.pool).IsPartyLeaderAccount(ctx, sqlcgen.IsPartyLeaderAccountParams{PartyID: in.PartyID, AccountID: p.AccountID})
	if err != nil {
		return passwordSpend{}, false, fmt.Errorf("party.Apply: 查詢隊長失敗: %w", err)
	}
	if isLeader {
		return passwordSpend{}, false, nil
	}
	if in.Password == "" {
		return passwordSpend{}, false, ErrPasswordRequired
	}
	spent, err := m.spendPasswordAttempt(ctx, p.AccountID, VerifyPasswordInput{PartyID: in.PartyID, Password: in.Password, ClientIP: in.ClientIP})
	if err != nil {
		return passwordSpend{}, false, err
	}
	return spent, true, nil
}

func (m *Module) applicantIdentity(ctx context.Context, tx db.Tx, fresh principal.Principal, needLink bool) (domain.ApplicantIdentity, error) {
	actor := domain.ApplicantIdentity{Guest: fresh.IsGuest()}
	if needLink && !actor.Guest {
		linked, err := m.identity.HasDiscordIdentity(ctx, tx, fresh.AccountID)
		if err != nil {
			return domain.ApplicantIdentity{}, err
		}
		actor.DiscordLinked = linked
	}
	return actor, nil
}

// announceApplication 通知隊長收到新的待審申請，並讓隊伍房間重讀申請列表。
func (m *Module) announceApplication(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, partyID, appID, applicantCharacter, applicantAccount uuid.UUID, now time.Time) error {
	if err := q.TouchPartyActivity(ctx, sqlcgen.TouchPartyActivityParams{ID: partyID, Now: now}); err != nil {
		return fmt.Errorf("party.Apply: 更新最後活動時間失敗: %w", err)
	}
	leader, err := q.GetLeaderCharacter(ctx, partyID)
	if err != nil {
		return fmt.Errorf("party.Apply: 查詢隊長失敗: %w", err)
	}
	if leader.AccountID != applicantAccount {
		if err := m.messaging.Notify(ctx, tx, []messaging.Notification{{
			AccountID: leader.AccountID, Type: messaging.NotifyPartyApplicationCreated,
			Data:             map[string]any{"party_id": partyID, "application_id": appID},
			ActorCharacterID: &applicantCharacter,
		}}); err != nil {
			return err
		}
	}
	return m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(partyID), events.TypePartyApplicationCreated,
		events.PartyApplicationCreated{PartyID: partyID, ApplicationID: appID}))
}

// ReviewInput 是審核申請的輸入。
type ReviewInput struct {
	PartyID       uuid.UUID
	ApplicationID uuid.UUID
	Action        domain.ReviewAction
}

// ReviewApplication 由管理者接受或拒絕待審申請。接受時申請角色必須仍可用，且受影響的隊伍集合在上鎖後沒有變大。
func (m *Module) ReviewApplication(ctx context.Context, p principal.Principal, in ReviewInput) (Application, error) {
	if !p.HasSession() {
		return Application{}, apperr.ErrSessionRequired
	}
	q := sqlcgen.New(m.pool)
	app, err := q.GetApplication(ctx, sqlcgen.GetApplicationParams{PartyID: in.PartyID, ID: in.ApplicationID})
	if db.IsNoRows(err) {
		return Application{}, ErrApplicationNotFound
	}
	if err != nil {
		return Application{}, fmt.Errorf("party.ReviewApplication: 查詢申請失敗: %w", err)
	}
	policy, err := precheckManagement(ctx, q, in.PartyID, p, manageApplications)
	if err != nil {
		return Application{}, err
	}
	accept := in.Action == domain.ReviewAccept
	affected, err := affectedParties(ctx, q, in.PartyID, []uuid.UUID{app.AccountID}, accept && policy.Exclusive())
	if err != nil {
		return Application{}, err
	}
	memberID, err := uuid.NewV7()
	if err != nil {
		return Application{}, fmt.Errorf("party.ReviewApplication: 產生成員 ID 失敗: %w", err)
	}

	var out Application
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Application{}
		q := sqlcgen.New(tx)
		var related []uuid.UUID
		if accept {
			related = []uuid.UUID{app.AccountID}
		}
		fresh, err := m.identity.LockSessionWithAccounts(ctx, tx, p, related)
		if err != nil {
			return err
		}
		// 登入合併可能已移除訪客角色。鎖住隊伍並重驗權限後，依最新申請狀態回應。
		applicants, err := m.identity.LockCharacters(ctx, tx, []uuid.UUID{app.CharacterID})
		if err != nil {
			return err
		}
		locked, err := m.lockPartySet(ctx, tx, affected, in.PartyID, fresh.AccountID, related...)
		if err != nil {
			return err
		}
		if _, err := locked.authorizeManagement(ctx, q, fresh.AccountID, manageApplications); err != nil {
			return err
		}
		if locked.Policy != policy {
			return ErrConcurrentChange
		}
		cur, err := q.GetApplication(ctx, sqlcgen.GetApplicationParams{PartyID: in.PartyID, ID: in.ApplicationID})
		if db.IsNoRows(err) {
			return ErrApplicationNotFound
		}
		if err != nil {
			return fmt.Errorf("party.ReviewApplication: 重讀申請失敗: %w", err)
		}
		if ApplicationStatus(cur.Status) != applicationPending {
			return ErrApplicationNotPending
		}
		if len(applicants) != 1 {
			return ErrConcurrentChange
		}
		applicant := applicants[0]
		if cur.CharacterID != applicant.ID || cur.AccountID != app.AccountID || applicant.AccountID != app.AccountID {
			return ErrConcurrentChange
		}
		var decidedBy *uuid.UUID
		if fresh.CharacterID != uuid.Nil {
			decidedBy = &fresh.CharacterID
		}
		now := m.clock.Now()
		out = Application{ID: cur.ID, PartyID: cur.PartyID, CharacterID: cur.CharacterID, PreferredSlotID: cur.PreferredSlotID, CreatedAt: cur.CreatedAt, DecidedAt: &now}
		if !accept {
			out.Status = applicationRejected
			return m.rejectApplication(ctx, tx, q, cur, decidedBy, now)
		}
		if err := checkKickLimit(ctx, q, in.PartyID, cur.AccountID); err != nil {
			return err
		}
		if applicant.DeletedAt != nil {
			return ErrApplicantUnavailable
		}
		if policy.Exclusive() {
			if err := ensureAffectedUnchanged(ctx, q, affected, in.PartyID, cur.AccountID); err != nil {
				return err
			}
			if cancelled, err := m.cancelIfOccupied(ctx, tx, &out, cur.AccountID, now); err != nil || cancelled {
				return err
			}
		}
		out.Status = applicationAccepted
		_, err = m.acceptApplication(ctx, tx, acceptRequest{
			party: locked, policy: policy, affected: affected,
			appID: cur.ID, memberID: memberID, applicant: applicantOf(applicant),
			decidedBy: decidedBy, deciderAccountID: &fresh.AccountID,
		})
		return err
	})
	if err != nil {
		return Application{}, err
	}
	return out, nil
}

func (m *Module) rejectApplication(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, app sqlcgen.GetApplicationRow, decidedBy *uuid.UUID, now time.Time) error {
	n, err := q.DecideApplication(ctx, sqlcgen.DecideApplicationParams{PartyID: app.PartyID, ID: app.ID, Status: string(applicationRejected), DecidedAt: &now, DecidedBy: decidedBy})
	if err != nil {
		return fmt.Errorf("party.ReviewApplication: 拒絕申請失敗: %w", err)
	}
	if n != 1 {
		return ErrApplicationNotPending
	}
	return m.messaging.Notify(ctx, tx, []messaging.Notification{{
		AccountID: app.AccountID, Type: messaging.NotifyPartyApplicationRejected,
		Data:             map[string]any{"party_id": app.PartyID, "application_id": app.ID},
		ActorCharacterID: decidedBy,
	}})
}

// CancelApplicationInput 是申請人取消申請的輸入。
type CancelApplicationInput struct {
	PartyID       uuid.UUID
	ApplicationID uuid.UUID
}

// CancelApplication 讓申請人取消自己名下角色的待審申請。
func (m *Module) CancelApplication(ctx context.Context, p principal.Principal, in CancelApplicationInput) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	// 鎖定前先用無鎖查詢擋下不屬於呼叫者的申請，避免拿任意申請 ID 就能讓別人的隊伍被鎖住；交易內會重驗。
	pre, err := sqlcgen.New(m.pool).GetApplication(ctx, sqlcgen.GetApplicationParams{PartyID: in.PartyID, ID: in.ApplicationID})
	if db.IsNoRows(err) || (err == nil && pre.AccountID != p.AccountID) {
		return ErrApplicationNotFound
	}
	if err != nil {
		return fmt.Errorf("party.CancelApplication: 查詢申請失敗: %w", err)
	}
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		// 自行取消可能寫入角色的進房紀錄，先依外鍵順序取得角色共享鎖。
		if _, err := m.identity.LockCharacterShared(ctx, tx, pre.CharacterID); err != nil {
			return err
		}
		party, err := m.lockPartySet(ctx, tx, []uuid.UUID{in.PartyID}, in.PartyID, fresh.AccountID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return ErrApplicationNotFound
			}
			return err
		}
		if party.Status == string(domain.StatusClosed) {
			return ErrApplicationNotFound
		}
		app, err := q.GetApplication(ctx, sqlcgen.GetApplicationParams{PartyID: in.PartyID, ID: in.ApplicationID})
		if db.IsNoRows(err) || (err == nil && app.AccountID != fresh.AccountID) {
			return ErrApplicationNotFound
		}
		if err != nil {
			return fmt.Errorf("party.CancelApplication: 查詢申請失敗: %w", err)
		}
		if app.CharacterID != pre.CharacterID {
			return ErrConcurrentChange
		}
		now := m.clock.Now()
		n, err := q.CancelApplication(ctx, sqlcgen.CancelApplicationParams{PartyID: app.PartyID, ID: app.ID, CancelReason: ptr(cancelByApplicant), DecidedAt: &now})
		if err != nil {
			return fmt.Errorf("party.CancelApplication: 取消申請失敗: %w", err)
		}
		if n != 1 {
			return ErrApplicationNotPending
		}
		if err := m.restoreVisits(ctx, q, party, fresh.AccountID, []uuid.UUID{app.CharacterID}); err != nil {
			return err
		}
		return m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(app.PartyID), events.TypePartyApplicationCancelled,
			events.PartyApplicationCancelled{PartyID: app.PartyID, ApplicationID: app.ID}))
	})
}

// applicant 是接受申請時需要的申請人資料（鎖定當下的最新值）。
type applicant struct {
	CharacterID uuid.UUID
	AccountID   uuid.UUID
	Candidate   domain.Candidate
}

func applicantOf(c identity.Character) applicant {
	return applicant{CharacterID: c.ID, AccountID: c.AccountID, Candidate: domain.Candidate{JobClassID: c.JobClassID, Level: c.Level}}
}

// acceptRequest 是接受申請所需的全部輸入；隊伍集合都已依 id 升序鎖定。
type acceptRequest struct {
	party            lockedParty
	policy           domain.Policy
	affected         []uuid.UUID
	appID            uuid.UUID
	memberID         uuid.UUID
	applicant        applicant
	decidedBy        *uuid.UUID
	deciderAccountID *uuid.UUID
	targetSlotID     *uuid.UUID
	auto             bool // 免審核的自動接受：申請人當下就看到結果，不另外通知
	quickVerified    bool
	visitChatAfterID *int64 // 申請人看房時的隊聊起點；空值時由 acceptApplication 讀取
}

// visitChatStart 讀取帳號看房時的隊聊起點，沒有聊天資格時回傳 nil。
func visitChatStart(ctx context.Context, q *sqlcgen.Queries, partyID, accountID uuid.UUID) (*int64, error) {
	start, err := q.GetVisitChatAfter(ctx, sqlcgen.GetVisitChatAfterParams{PartyID: partyID, AccountID: accountID})
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("party: 讀取看房隊聊起點失敗: %w", err)
	}
	return &start, nil
}

// acceptApplication 把申請人放進最適合的空席位並收尾：重算狀態、取消失效申請、登記通知與事件。
func (m *Module) acceptApplication(ctx context.Context, tx db.Tx, r acceptRequest) (uuid.UUID, error) {
	q := sqlcgen.New(tx)
	now := m.clock.Now()
	slots, err := q.ListSlotOpenings(ctx, r.party.ID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("party.acceptApplication: 查詢席位失敗: %w", err)
	}
	openings := openingsOf(slots)
	best, err := selectJoinSlot(slots, openings, r.targetSlotID, r.applicant.Candidate)
	if err != nil {
		return uuid.Nil, err
	}
	chatStart := r.visitChatAfterID
	if chatStart == nil {
		if chatStart, err = visitChatStart(ctx, q, r.party.ID, r.applicant.AccountID); err != nil {
			return uuid.Nil, err
		}
	}
	if err := insertMember(ctx, q, sqlcgen.InsertMemberParams{
		ID: r.memberID, PartyID: r.party.ID, SlotID: &best.ID, CharacterID: &r.applicant.CharacterID,
		Exclusive: r.policy.Exclusive(), JoinedAt: now, QuickPasswordVerified: r.quickVerified, VisitChatAfterID: chatStart,
	}); err != nil {
		switch {
		case db.IsUniqueViolation(err, "party_members_exclusive_uq"):
			return uuid.Nil, ErrActivityConflict
		case db.IsUniqueViolation(err, "party_members_party_character_uq"):
			return uuid.Nil, ErrAlreadyMember
		}
		return uuid.Nil, fmt.Errorf("party.acceptApplication: 寫入成員失敗: %w", err)
	}
	if r.policy.VisitorsAllowed() {
		if err := q.DeleteAccountVisits(ctx, sqlcgen.DeleteAccountVisitsParams{PartyID: r.party.ID, AccountID: r.applicant.AccountID}); err != nil {
			return uuid.Nil, err
		}
	}
	// 直接加入沒有申請紀錄。
	if r.appID != uuid.Nil {
		n, err := q.DecideApplication(ctx, sqlcgen.DecideApplicationParams{PartyID: r.party.ID, ID: r.appID, Status: string(applicationAccepted), DecidedAt: &now, DecidedBy: r.decidedBy})
		if err != nil {
			return uuid.Nil, fmt.Errorf("party.acceptApplication: 接受申請失敗: %w", err)
		}
		if n != 1 {
			return uuid.Nil, ErrApplicationNotPending
		}
	}
	occupied := len(slots) - len(openings) + 1
	visibility, err := domain.AfterActivity(domain.Status(r.party.Status), r.party.HiddenReason, nil, len(slots), occupied)
	if err != nil {
		return uuid.Nil, err
	}
	newStatus := visibility.Status
	revision, err := q.UpdatePartyAfterActivity(ctx, sqlcgen.UpdatePartyAfterActivityParams{
		ID: r.party.ID, Status: string(newStatus), HiddenReason: visibility.HiddenReason, LastActivityAt: now, Now: now,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("party.acceptApplication: 更新隊伍失敗: %w", err)
	}

	var notes []messaging.Notification
	if r.policy.Exclusive() {
		notes, err = cancelOtherApplications(ctx, q, r.party.ID, []uuid.UUID{r.applicant.AccountID}, r.affected, now)
		if err != nil {
			return uuid.Nil, err
		}
	}
	more, err := m.reevaluatePending(ctx, q, r.party.ID, slices.DeleteFunc(slices.Clone(openings), func(o domain.SlotOpening) bool { return o.ID == best.ID }), now)
	if err != nil {
		return uuid.Nil, err
	}
	notes = append(notes, more...)

	if !r.auto {
		notes = append(notes, messaging.Notification{
			AccountID: r.applicant.AccountID, Type: messaging.NotifyPartyApplicationAccepted,
			Data:             map[string]any{"party_id": r.party.ID, "application_id": r.appID},
			ActorCharacterID: r.decidedBy,
		})
	}
	if err := m.notifyLeaderOfJoin(ctx, q, r, &notes); err != nil {
		return uuid.Nil, err
	}
	if err := m.messaging.Notify(ctx, tx, notes); err != nil {
		return uuid.Nil, err
	}

	evs := []realtime.Event{realtime.ToRoom(realtime.PartyRoom(r.party.ID), events.TypePartyMemberJoined,
		events.PartyMemberJoined{PartyID: r.party.ID, Revision: revision})}
	if newStatus != domain.Status(r.party.Status) {
		evs = append(evs, realtime.ToRoom(realtime.PartyRoom(r.party.ID), events.TypePartyStatusChanged,
			events.PartyStatusChanged{PartyID: r.party.ID, Status: string(newStatus), Revision: revision}))
	}
	if err := m.outbox.Enqueue(ctx, tx, evs...); err != nil {
		return uuid.Nil, err
	}
	if newStatus != domain.StatusHidden {
		if err := publishListChanged(ctx, tx, m.outbox, r.policy, r.party.ID, revision, r.party.GuildID); err != nil {
			return uuid.Nil, err
		}
	}
	return best.ID, nil
}

// notifyLeaderOfJoin 通知隊長有人加入；隊長自己審核時不通知自己。
func (m *Module) notifyLeaderOfJoin(ctx context.Context, q *sqlcgen.Queries, r acceptRequest, notes *[]messaging.Notification) error {
	leader, err := q.GetLeaderCharacter(ctx, r.party.ID)
	if err != nil {
		return fmt.Errorf("party.acceptApplication: 查詢隊長失敗: %w", err)
	}
	if r.deciderAccountID != nil && *r.deciderAccountID == leader.AccountID {
		return nil
	}
	if leader.AccountID == r.applicant.AccountID {
		return nil
	}
	*notes = append(*notes, messaging.Notification{
		AccountID: leader.AccountID, Type: messaging.NotifyPartyMemberJoined,
		Data:             map[string]any{"party_id": r.party.ID, "character_id": r.applicant.CharacterID},
		ActorCharacterID: &r.applicant.CharacterID,
	})
	return nil
}

// reevaluatePending 先取消整隊編輯移出角色的待審申請，其餘依最終空位取消或調整偏好。
func (m *Module) reevaluatePending(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, remaining []domain.SlotOpening, now time.Time, removed ...uuid.UUID) ([]messaging.Notification, error) {
	pending, err := q.ListPendingApplicants(ctx, partyID)
	if err != nil {
		return nil, fmt.Errorf("party.reevaluatePending: 查詢待審申請失敗: %w", err)
	}
	var notes []messaging.Notification
	for _, a := range pending {
		candidate := domain.Candidate{JobClassID: a.CharacterJobClassID, Level: a.CharacterLevel}
		best, ok := domain.BestSlot(remaining, candidate)
		removedByEdit := slices.Contains(removed, a.CharacterID)
		switch {
		case removedByEdit || !ok:
			reason := cancelNoCompatibleSlot
			if removedByEdit {
				reason = cancelRemovedByEdit
			}
			if _, err := q.CancelApplication(ctx, sqlcgen.CancelApplicationParams{PartyID: partyID, ID: a.ID, CancelReason: &reason, DecidedAt: &now}); err != nil {
				return nil, fmt.Errorf("party.reevaluatePending: 取消申請失敗: %w", err)
			}
			notes = append(notes, autoCancelledNote(a.AccountID, partyID, a.ID, reason))
		case a.PreferredSlotID != nil && !slices.ContainsFunc(remaining, func(o domain.SlotOpening) bool {
			return o.ID == *a.PreferredSlotID && o.Accepts(candidate)
		}):
			if err := q.RepointApplication(ctx, sqlcgen.RepointApplicationParams{PartyID: partyID, ID: a.ID, PreferredSlotID: &best.ID}); err != nil {
				return nil, fmt.Errorf("party.reevaluatePending: 改指向席位失敗: %w", err)
			}
		}
	}
	return notes, nil
}

func autoCancelledNote(accountID, partyID, appID uuid.UUID, reason string) messaging.Notification {
	return messaging.Notification{
		AccountID: accountID, Type: messaging.NotifyPartyApplicationAutoCancelled,
		Data: map[string]any{"party_id": partyID, "application_id": appID, "reason": reason},
	}
}

// lockedParty 是鎖定後的隊伍列。
type lockedParty struct {
	Policy             domain.Policy
	ID                 uuid.UUID
	GuildID            *uuid.UUID
	GuildOfficer       bool
	Revision           int64
	Status             string
	HiddenReason       *string
	RequiresPassword   bool
	RequiresApproval   bool
	AllowUnlinked      bool
	PasswordCiphertext []byte
}

// lockPartySet 先鎖定公會職務，再依 ID 升序鎖住隊伍集合，並重驗主隊伍的公會歸屬。
func (m *Module) lockPartySet(ctx context.Context, tx db.Tx, ids []uuid.UUID, main, actorID uuid.UUID, others ...uuid.UUID) (lockedParty, error) {
	guildID, officer, err := m.lockPartyGuild(ctx, tx, main, actorID, others...)
	if err != nil {
		return lockedParty{}, err
	}
	rows, err := sqlcgen.New(tx).LockParties(ctx, ids)
	if err != nil {
		return lockedParty{}, fmt.Errorf("party: 鎖定隊伍失敗: %w", err)
	}
	for _, r := range rows {
		if r.ID != main {
			continue
		}
		policy := policyOf(r.Kind, r.Scope, r.Timing)
		if !policy.CanView(r.GuildID, guildID != nil) || (guildID != nil && (r.GuildID == nil || *r.GuildID != *guildID)) {
			return lockedParty{}, ErrNotFound
		}
		return lockedParty{
			Policy: policy, ID: r.ID, GuildID: r.GuildID, GuildOfficer: officer, Revision: r.Revision, Status: r.Status, HiddenReason: r.HiddenReason,
			RequiresPassword: r.RequiresPassword, RequiresApproval: r.RequiresApproval, AllowUnlinked: r.AllowUnlinked, PasswordCiphertext: r.PasswordCiphertext,
		}, nil
	}
	return lockedParty{}, ErrNotFound
}

// affectedParties 回傳要一起鎖定的本隊與帳號有待審申請的其他即時隊伍，依 id 升序。
func affectedParties(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, accountIDs []uuid.UUID, includeOthers bool) ([]uuid.UUID, error) {
	ids := []uuid.UUID{partyID}
	if includeOthers {
		others, err := q.ListOtherPendingImmediateParties(ctx, sqlcgen.ListOtherPendingImmediatePartiesParams{AccountIds: accountIDs, PartyID: partyID})
		if err != nil {
			return nil, fmt.Errorf("party: 查詢其他待審申請失敗: %w", err)
		}
		ids = append(ids, others...)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	return ids, nil
}

// ensureAffectedUnchanged 在鎖定後重查受影響的集合；集合變大代表有申請在上鎖前才建立，回 409 讓客戶端重試。
func ensureAffectedUnchanged(ctx context.Context, q *sqlcgen.Queries, affected []uuid.UUID, partyID, accountID uuid.UUID) error {
	now, err := affectedParties(ctx, q, partyID, []uuid.UUID{accountID}, true)
	if err != nil {
		return err
	}
	for _, id := range now {
		if !slices.Contains(affected, id) {
			return ErrConcurrentChange
		}
	}
	return nil
}

func policyOf(kind, scope, timing string) domain.Policy {
	return domain.Policy{Kind: domain.Kind(kind), Scope: domain.Scope(scope), Timing: domain.Timing(timing)}
}

// joinable 回報隊伍狀態是否開放申請：隱藏與已關閉的隊伍不接受新申請。
func joinable(status string) bool {
	return status == string(domain.StatusRecruiting) || status == string(domain.StatusActive)
}

// selectJoinSlot 有指定目標席位時只驗證並使用該席位，絕不改配其他席位；未指定時由 BestSlot 自動挑選。
func selectJoinSlot(slots []sqlcgen.ListSlotOpeningsRow, openings []domain.SlotOpening, targetSlotID *uuid.UUID, cand domain.Candidate) (domain.SlotOpening, error) {
	if targetSlotID == nil {
		best, ok := domain.BestSlot(openings, cand)
		if !ok {
			return domain.SlotOpening{}, ErrNoCompatibleSlot
		}
		return best, nil
	}
	for _, s := range slots {
		if s.ID != *targetSlotID {
			continue
		}
		if s.Occupied {
			return domain.SlotOpening{}, ErrSlotOccupied
		}
		if !s.IsOpen {
			return domain.SlotOpening{}, ErrSlotClosed
		}
		opening := domain.SlotOpening{
			ID: s.ID, Order: s.SlotOrder, JobClassIDs: s.JobClassIds, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel,
		}
		if !opening.Accepts(cand) {
			return domain.SlotOpening{}, ErrNoCompatibleSlot
		}
		return opening, nil
	}
	return domain.SlotOpening{}, ErrSlotNotFound
}

// openingsOf 取出開放招募且沒有人佔用的席位。
func openingsOf(rows []sqlcgen.ListSlotOpeningsRow) []domain.SlotOpening {
	out := make([]domain.SlotOpening, 0, len(rows))
	for _, r := range rows {
		if r.Occupied || !r.IsOpen {
			continue
		}
		out = append(out, domain.SlotOpening{
			ID: r.ID, Order: r.SlotOrder, JobClassIDs: r.JobClassIds, MinLevel: r.MinLevel, MaxLevel: r.MaxLevel,
		})
	}
	return out
}

// checkPreferredSlot 確認偏好席位屬於這支隊伍。
func checkPreferredSlot(rows []sqlcgen.ListSlotOpeningsRow, preferred *uuid.UUID) error {
	if preferred == nil {
		return nil
	}
	for _, r := range rows {
		if r.ID == *preferred {
			return nil
		}
	}
	return domain.ErrInvalid.WithFields(apperr.FieldError{
		Field: "preferred_slot_id", Code: domain.ErrInvalid.Code, Message: "偏好席位不屬於這支隊伍",
	})
}

func ptr[T any](v T) *T { return &v }
