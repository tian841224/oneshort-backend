//go:build integration

// 用途：從大廳快速加入，驗證選房、席位、並行搶位和帳號排他。
package app_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const quickJoinPath = "/parties/quick-join"

func (s identityServer) quickJoin(t *testing.T, actor partyActor, body string, status int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, quickJoinPath, randomIP(), actor.token, body)
	require.Equal(t, status, r.status, string(r.body))
	if status == http.StatusOK {
		require.Contains(t, r.header.Get("Content-Type"), "application/json")
	} else {
		require.Contains(t, r.header.Get("Content-Type"), "application/problem+json")
	}
	return r
}

func TestLobbyChannel_StandardCardsAndDetail(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "LCDLEAD", 80)
	visitor := s.member(t, "LCDVISIT", 65)
	room, created := s.createParty(t, leader, createBody(leader.characterID, raid, `"channel":"005"`), 201)
	require.NotContains(t, string(created.body), "show_channel_on_card")
	s.enterQuick(t, visitor, room.ID, "", 204)
	checkChannel := func(got *string, want string) {
		t.Helper()
		if want == "" {
			require.Nil(t, got)
			return
		}
		require.NotNil(t, got)
		require.Equal(t, want, *got)
	}
	checkCard := func(partyID uuid.UUID, query, want string) {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/parties"+query, randomIP(), "", "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var cards struct{ Items []partyBody }
		r.decode(t, &cards)
		for _, c := range cards.Items {
			if c.ID == partyID {
				checkChannel(c.Channel, want)
				return
			}
		}
		t.Fatalf("公開列表中找不到隊伍 %s", partyID)
	}
	check := func(want string) {
		t.Helper()
		checkCard(room.ID, "?kind=STANDARD&level=65", want)
		checkChannel(s.partyDetail(t, partyActor{}, room.ID).Channel, want)
		detail := s.partyDetail(t, visitor, room.ID)
		require.False(t, detail.Viewer.IsMember)
		checkChannel(detail.Channel, want)
	}
	check("005")

	// 切換為審核房後，卡片與非成員詳情皆不公開頻道。
	s.patchParty(t, leader, room.ID, `{"requires_approval":true}`, 200)
	check("")

	// 切換為密碼房後，即使通過 password-checks 與進房看房，非成員詳情仍不公開頻道。
	s.patchParty(t, leader, room.ID, `{"requires_approval":false,"requires_password":true,"password":"abcd"}`, 200)
	checkCard(room.ID, "?kind=STANDARD&level=65", "")
	r, _ := s.send(t, http.MethodPost, "/parties/"+room.ID.String()+"/password-checks", randomIP(), visitor.token, `{"password":"abcd"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	checkChannel(s.partyDetail(t, visitor, room.ID).Channel, "")
	s.enterQuick(t, visitor, room.ID, "abcd", 204)
	checkChannel(s.partyDetail(t, visitor, room.ID).Channel, "")

	// 一般公開預約開放房：卡片與匿名／非成員詳情皆公開頻道。
	schedAt := s.clk.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	schedRoom, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"channel":"012"`, fmt.Sprintf(`"scheduled_at":%q`, schedAt)), 201)
	checkCard(schedRoom.ID, "?kind=STANDARD&level=65", "012")
	checkChannel(s.partyDetail(t, partyActor{}, schedRoom.ID).Channel, "012")
	checkChannel(s.partyDetail(t, visitor, schedRoom.ID).Channel, "012")

	// 公會開放房：同公會非隊員詳情不公開頻道，隊員與幹部可見。
	guildOwner := s.member(t, "LCDGOWN", 80)
	guildOfficer := s.member(t, "LCDGOFF", 80)
	guildMember := s.member(t, "LCDGMEM", 65)
	guildPeer := s.member(t, "LCDGPEER", 65)
	guildID := s.partyReadGuild(t, guildOwner)
	s.addPartyReadMember(t, guildID, guildOfficer, "OFFICER")
	s.addPartyReadMember(t, guildID, guildMember, "MEMBER")
	s.addPartyReadMember(t, guildID, guildPeer, "MEMBER")
	guildRoom, _ := s.createParty(t, guildOwner, createBody(guildOwner.characterID, raid, `"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID), `"channel":"034"`), 201)
	checkChannel(s.partyDetail(t, guildPeer, guildRoom.ID).Channel, "")
	checkChannel(s.partyDetail(t, guildOfficer, guildRoom.ID).Channel, "034")
	checkChannel(s.partyDetail(t, guildOwner, guildRoom.ID).Channel, "034")
	s.apply(t, guildMember, guildRoom.ID, "", 201)
	checkChannel(s.partyDetail(t, guildMember, guildRoom.ID).Channel, "034")

	// 快速開放房與一般開放房關團後，72 小時唯讀詳情皆不回傳頻道。
	openStdLeader := s.member(t, "LCDCSTD", 80)
	openStd, _ := s.createParty(t, openStdLeader, createBody(openStdLeader.characterID, raid, `"channel":"077"`), 201)
	checkChannel(s.partyDetail(t, partyActor{}, openStd.ID).Channel, "077")
	openQuickLeader := s.member(t, "LCDCQCK", 80)
	openQuick, _ := s.createParty(t, openQuickLeader, createBody(openQuickLeader.characterID, raid, `"kind":"QUICK"`, `"channel":"088"`), 201)
	checkChannel(s.partyDetail(t, partyActor{}, openQuick.ID).Channel, "088")
	s.disbandParty(t, openStdLeader, openStd.ID, http.StatusNoContent)
	s.disbandParty(t, openQuickLeader, openQuick.ID, http.StatusNoContent)
	s.clk.Advance(time.Hour)
	for _, tc := range []struct {
		who partyActor
		id  uuid.UUID
	}{
		{openStdLeader, openStd.ID},
		{openQuickLeader, openQuick.ID},
	} {
		closed := s.partyDetail(t, tc.who, tc.id)
		require.Equal(t, "CLOSED", closed.Status)
		require.Nil(t, closed.Channel)
	}
}

func TestLobbyQuickJoin_FiltersRankAndAdmission(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	create := func(code string, extra ...string) partyBody {
		t.Helper()
		actor := s.member(t, code, 80)
		p, _ := s.createParty(t, actor, createBody(actor.characterID, raid, extra...), 201)
		s.clk.Advance(time.Second)
		return p
	}
	player := s.member(t, "QJPLAY", 60)
	pending := s.approvalParty(t, s.member(t, "QJAPPLY", 70), raid)
	app, _ := s.apply(t, player, pending.ID, "", 201)
	// 同人數優先剩一格的房間。關閉招募不算空位，最後才看建立時間。
	create("QJWIDE", `"slots":[{},{},{}]`)
	best := create("QJBEST", `"slots":[{},{"is_open":false},{"min_level":60,"max_level":60,"job_class_ids":[100]}]`)
	for i := range 20 {
		create(fmt.Sprintf("QJLATE%02d", i))
	}
	create("QJALT", `"target_raid_id":-`, `"target_custom_name":"另一個目標"`)
	path := "/parties?target=" + url.QueryEscape(best.Target.Name) + "&job_class_id=100&level=60&kind=STANDARD&type=BOSS&status=RECRUITING&time_scope=now"
	cards, cursor := s.publicCards(t, path, player.token)
	require.Len(t, cards, 20)
	require.NotNil(t, cursor)
	secondPage, _ := s.publicCards(t, path+"&cursor="+url.QueryEscape(*cursor), player.token)
	require.Len(t, secondPage, 3)
	require.Equal(t, best.ID, secondPage[0].ID)
	filter := fmt.Sprintf(`{"target":%q,"kind":"STANDARD","type":"BOSS","status":"RECRUITING","time_scope":"now","job_class_id":100,"level":60}`, best.Target.Name)
	r := s.quickJoin(t, player, filter, 200)
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"slot_id":%q}`, best.ID, best.Slots[2].ID), string(r.body))
	got := s.partyDetail(t, player, best.ID)
	require.True(t, got.Viewer.IsMember)
	require.Equal(t, player.characterID, got.Slots[2].Member.Character.ID)
	require.Equal(t, "ACTIVE", got.Status)
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, s.quickJoin(t, player, filter, 409)).Code)
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", best.ID))
	require.True(t, s.partyDetail(t, player, best.ID).Viewer.IsMember)
}

func TestLobbyQuickJoin_NotificationCountsAndConflictReplay(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "QJNPLY", 60)
	leaderA := s.member(t, "QJNLDRA", 80)
	leaderB := s.member(t, "QJNLDRB", 80)
	playerAcc := s.membershipAccount(t, player)
	leaderBAcc := s.membershipAccount(t, leaderB)

	pending := s.approvalParty(t, leaderA, raid)
	openRoom, _ := s.createParty(t, leaderB, createBody(leaderB.characterID, raid, `"slots":[{},{"min_level":60,"max_level":60,"job_class_ids":[100]}]`), http.StatusCreated)
	disableLegacyNotifications(t, s.pool, playerAcc, s.clk.Now())
	disableLegacyNotifications(t, s.pool, leaderBAcc, s.clk.Now())

	app, _ := s.apply(t, player, pending.ID, "", http.StatusCreated)
	filter := fmt.Sprintf(`{"target":%q,"kind":"STANDARD","type":"BOSS","status":"RECRUITING","time_scope":"now","job_class_id":100,"level":60}`, openRoom.Target.Name)
	joined := s.quickJoin(t, player, filter, http.StatusOK)
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"slot_id":%q}`, openRoom.ID, openRoom.Slots[1].ID), string(joined.body))

	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)

	countNotif := func(acc uuid.UUID, notifType string) int {
		t.Helper()
		var n int
		require.NoError(t, s.pool.QueryRow(t.Context(),
			`SELECT count(*) FROM messaging.notifications WHERE account_id = $1 AND type = $2`,
			acc, notifType).Scan(&n))
		return n
	}
	countNotifOutbox := func(acc uuid.UUID) int {
		t.Helper()
		var n int
		require.NoError(t, s.pool.QueryRow(t.Context(),
			`SELECT count(*) FROM platform.outbox_events WHERE type = 'notification.created' AND room = $1`,
			"account:"+acc.String()).Scan(&n))
		return n
	}
	require.Equal(t, 1, countNotif(leaderBAcc, "party.member_joined"))
	require.Equal(t, 1, countNotif(playerAcc, "party.application_auto_cancelled"))
	require.Equal(t, 1, countNotifOutbox(leaderBAcc))
	require.Equal(t, 1, countNotifOutbox(playerAcc))

	// 同身分重送應回 409 且通知、outbox 與席位筆數都不增加。
	conflict := s.quickJoin(t, player, filter, http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, conflict).Code)
	require.Equal(t, 1, countNotif(leaderBAcc, "party.member_joined"))
	require.Equal(t, 1, countNotif(playerAcc, "party.application_auto_cancelled"))
	require.Equal(t, 1, countNotifOutbox(leaderBAcc))
	require.Equal(t, 1, countNotifOutbox(playerAcc))
	require.Equal(t, player.characterID, s.partyDetail(t, player, openRoom.ID).Slots[1].Member.Character.ID)
}

func TestLobbyQuickJoin_NoMatchAndValidation(t *testing.T) {
	s := newIdentityServer(t)
	player := s.member(t, "QJTEST", 60)
	raid := s.firstRaidTargetID(t)
	s.quickJoin(t, partyActor{}, "{}", 401)
	for _, body := range []string{"null", `{"character_id":"x"}`, `{"mine":true}`, `{"guild_id":"x"}`, `{"kind":"xxx"}`, `{"time_scope":"later"}`, `{"level":201}`, `{"status":"HIDDEN"}`, `{"cursor":"skip"}`} {
		s.quickJoin(t, player, body, 400)
	}
	for i, extras := range [][]string{
		{`"requires_approval":true`},
		{`"requires_password":true`, `"password":"abcd"`},
		{`"allow_unlinked":false`},
		{`"slots":[{},{"min_level":61}]`},
		{`"slots":[{},{"job_class_ids":[200]}]`},
		{`"slots":[{},{"is_open":false}]`},
		{`"slots":[{}]`},
		{fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(10*time.Minute).Format(time.RFC3339))},
	} {
		a := s.member(t, fmt.Sprintf("QJOUT%02d", i), 80)
		s.createParty(t, a, createBody(a.characterID, raid, extras...), 201)
	}
	owner := s.member(t, "QJGUILD", 80)
	guildID := s.partyReadGuild(t, owner)
	s.createParty(t, owner, createBody(owner.characterID, raid, `"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID)), 201)
	leader := s.member(t, "QJHIDE", 80)
	hidden, _ := s.createParty(t, leader, createBody(leader.characterID, raid), 201)
	s.patchParty(t, leader, hidden.ID, `{"hidden":true}`, 200)
	s.clk.Advance(11 * time.Minute)
	noMatch := func(body string) {
		t.Helper()
		require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, s.quickJoin(t, player, body, 409)).Code)
	}
	noMatch(`{"time_scope":"now"}`)
	a := s.member(t, "QJOPEN", 80)
	s.createParty(t, a, createBody(a.characterID, raid), 201)
	for _, filter := range []string{`{"level":101}`, `{"job_class_id":200}`, `{"target":"不同"}`, `{"status":"ACTIVE"}`, `{"kind":"QUICK"}`, `{"type":"GROUP"}`} {
		noMatch(filter)
	}
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM party.party_applications").Scan(&n))
	require.Zero(t, n)
}

func TestLobbyQuickJoin_LostSeatRetriesWithinFilter(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	create := func(code string, extra ...string) partyBody {
		t.Helper()
		a := s.member(t, code, 80)
		room, _ := s.createParty(t, a, createBody(a.characterID, raid, extra...), 201)
		return room
	}
	second := create("QJSEC")
	first := create("QJFIRST", `"slots":[{},{},{}]`)
	other := create("QJOTHER", `"target_raid_id":-`, `"target_custom_name":"其他目標"`, `"slots":[{},{},{},{}]`)
	s.apply(t, s.member(t, "QJFILL", 70), first.ID, "", 201)
	s.apply(t, s.member(t, "QJOTH1", 70), other.ID, "", 201)
	s.apply(t, s.member(t, "QJOTH2", 70), other.ID, "", 201)
	winner := s.member(t, "QJWIN", 60)
	player := s.member(t, "QJWAIT", 60)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var pid int
	require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE", first.ID).Scan(&pid))
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, quickJoinPath, randomIP(), player.token, fmt.Sprintf(`{"target":%q}`, first.Target.Name))
		done <- r
	}()
	s.waitForPartyQueryLock(t, pid, "party.parties")
	_, err = tx.Exec(ctx, `INSERT INTO party.party_members (id, party_id, slot_id, character_id, role, exclusive, joined_at)
		VALUES ($1,$2,$3,$4,'MEMBER',true,$5)`, uuid.New(), first.ID, first.Slots[2].ID, winner.characterID, s.clk.Now())
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `UPDATE party.parties SET status='ACTIVE', revision=revision+1 WHERE id=$1`, first.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	r := <-done
	require.Equal(t, 200, r.status, string(r.body))
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"slot_id":%q}`, second.ID, second.Slots[1].ID), string(r.body))
	require.False(t, s.partyDetail(t, player, other.ID).Viewer.IsMember)
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", second.ID))
}

func TestLobbyQuickJoin_ConcurrentGuest(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	leader := s.member(t, "QJQUICK", 80)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{},{}]`), 201)
	var wg sync.WaitGroup
	statuses := make([]int, 3)
	for i := range statuses {
		wg.Go(func() {
			r, _ := s.send(t, http.MethodPost, quickJoinPath, randomIP(), guest.token, "{}")
			statuses[i] = r.status
		})
	}
	wg.Wait()
	require.ElementsMatch(t, []int{200, 409, 409}, statuses)
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", room.ID))
	got := s.partyDetail(t, guest, room.ID)
	require.Equal(t, guest.characterID, got.Slots[1].Member.Character.ID)
	require.Nil(t, got.Slots[2].Member)
}

func TestLobbyQuickJoin_LinkRequirement(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "QJOWNER", 80)
	player := s.member(t, "QJLINK", 65)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"allow_unlinked":false`, `"slots":[{},{}]`), 201)
	for _, denied := range []partyActor{s.guestActor(t), player} {
		require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, s.quickJoin(t, denied, "{}", 409)).Code)
	}
	require.Nil(t, s.partyDetail(t, leader, room.ID).Slots[1].Member)
	require.Zero(t, s.outboxCount(t, "party.member_joined", room.ID))
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		SELECT $1, account_id, 'DISCORD', 'linked', $3 FROM identity.characters WHERE id=$2`, uuid.New(), player.characterID, s.clk.Now())
	require.NoError(t, err)
	r := s.quickJoin(t, player, "{}", 200)
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"slot_id":%q}`, room.ID, room.Slots[1].ID), string(r.body))
	require.Equal(t, player.characterID, s.partyDetail(t, leader, room.ID).Slots[1].Member.Character.ID)
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", room.ID))
}

func TestLobbyQuickJoin_RecheckTargetReleasesFirstRoom(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "QJNEW", 60)
	leader := s.member(t, "QJLOCK1", 80)
	other := s.member(t, "QJLOCK2", 80)
	first, _ := s.createParty(t, leader, createBody(leader.characterID, raid), 201)
	s.clk.Advance(time.Second)
	second, _ := s.createParty(t, other, createBody(other.characterID, raid), 201)
	ctx := t.Context()
	tx1, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx1) }()
	tx2, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx2) }()
	const lock = "SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE"
	var pid1, pid2 int
	require.NoError(t, tx1.QueryRow(ctx, lock, first.ID).Scan(&pid1))
	require.NoError(t, tx2.QueryRow(ctx, lock, second.ID).Scan(&pid2))
	body := fmt.Sprintf(`{"target":%q}`, first.Target.Name)
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, quickJoinPath, randomIP(), player.token, body)
		done <- r
	}()
	waiter := s.waitForPartyQueryLock(t, pid1, "party.parties")
	_, err = tx1.Exec(ctx, `UPDATE party.parties SET target_raid_id=NULL, target_custom_name='變更目標', revision=revision+1 WHERE id=$1`, first.ID)
	require.NoError(t, err)
	require.NoError(t, tx1.Commit(ctx))
	require.Equal(t, waiter, s.waitForPartyQueryLock(t, pid2, "party.parties"))
	// 同一請求等候第二間時，其他人應能立刻鎖定第一間。
	var pid int
	require.NoError(t, s.pool.QueryRow(ctx, lock+" NOWAIT", first.ID).Scan(&pid))
	require.NoError(t, tx2.Commit(ctx))
	r := <-done
	require.Equal(t, 200, r.status, string(r.body))
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"slot_id":%q}`, second.ID, second.Slots[1].ID), string(r.body))
	require.Nil(t, s.partyDetail(t, leader, first.ID).Slots[1].Member)
	require.Zero(t, s.outboxCount(t, "party.member_joined", first.ID))
}

func TestLobbyQuickJoin_InvalidTargetAndMissingCharacter(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "QJNUL", 80)
	player := s.member(t, "QJNONE", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	r := s.quickJoin(t, player, `{"target":"a\u0000b"}`, 400)
	require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	for _, target := range []string{"a%00b", "a%FFb"} {
		r, _ = s.send(t, http.MethodGet, "/parties?target="+target, randomIP(), "", "")
		require.Equal(t, 400, r.status, string(r.body))
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	}
	p, err := s.container.Identity.Resolve(t.Context(), player.token)
	require.NoError(t, err)
	testkit.SetSessionCharacter(t, s.container.Redis, p, uuid.Nil)
	require.Equal(t, "IDENTITY_CURRENT_CHARACTER_REQUIRED", problem(t, s.quickJoin(t, player, "{}", 409)).Code)
	require.Nil(t, s.partyDetail(t, leader, room.ID).Slots[1].Member)
	require.Zero(t, s.outboxCount(t, "party.member_joined", room.ID))
}

// 送出後才切換角色時，進行中的請求仍使用送出當下的角色，下一個請求才使用新角色。
func TestLobbyQuickJoin_SwitchWhileWaitingKeepsCharacter(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "QJLEADER", 80)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	main := s.member(t, "QJMAIN", 90)
	alt := s.leaveAlt(t, main)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, main.token)
	require.NoError(t, err)
	require.Equal(t, main.characterID, p.CharacterID)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var pid int
	require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR NO KEY UPDATE", p.AccountID).Scan(&pid))
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, quickJoinPath, randomIP(), main.token, "{}")
		done <- r
	}()
	s.waitForPartyQueryLock(t, pid, "identity.accounts")
	testkit.SetSessionCharacter(t, s.container.Redis, p, alt.characterID)
	require.NoError(t, tx.Commit(ctx))
	r := <-done
	require.Equal(t, 200, r.status, string(r.body))
	got := s.partyDetail(t, leader, room.ID)
	require.NotNil(t, got.Slots[1].Member)
	require.Equal(t, main.characterID, got.Slots[1].Member.Character.ID)
	other := s.member(t, "QJLEAD2", 80)
	next, _ := s.createParty(t, other, createBody(other.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, s.quickJoin(t, main, "{}", 409)).Code)
	require.Equal(t, got, s.partyDetail(t, leader, room.ID))
	require.Nil(t, s.partyDetail(t, other, next.ID).Slots[1].Member)
}

// 大廳列表與快速加入共用篩選驗證：不存在的職業與超過 64 字的目標回 400，只有空白的目標視為沒有篩選目標。
func TestLobbyFilters_UnknownJobLongTargetAndBlankTarget(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "LFLEAD", 80)
	player := s.member(t, "LFPLAY", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	rejected := func(r result, field string) {
		t.Helper()
		p := problem(t, r)
		require.Equal(t, "REQUEST_VALIDATION_FAILED", p.Code)
		require.Len(t, p.Errors, 1)
		require.Equal(t, field, p.Errors[0].Field)
	}
	list := func(query string, status int) result {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/parties?"+query, randomIP(), "", "")
		require.Equal(t, status, r.status, string(r.body))
		return r
	}
	long := strings.Repeat("甲", 65)

	rejected(list("job_class_id=9999", 400), "job_class_id")
	rejected(s.quickJoin(t, player, `{"job_class_id":9999}`, 400), "job_class_id")
	rejected(list("target="+url.QueryEscape(long), 400), "target")
	rejected(s.quickJoin(t, player, fmt.Sprintf(`{"target":%q}`, long), 400), "target")
	both := problem(t, list("job_class_id=9999&target="+url.QueryEscape(long), 400))
	fields := make([]string, 0, len(both.Errors))
	for _, e := range both.Errors {
		fields = append(fields, e.Field)
	}
	require.ElementsMatch(t, []string{"target", "job_class_id"}, fields, "不存在的職業與其他欄位錯誤一起回報")

	var cards struct{ Items []partyBody }
	list("target="+url.QueryEscape(strings.Repeat("甲", 64)), 200).decode(t, &cards)
	require.Empty(t, cards.Items, "64 字仍可篩選，只是沒有同名目標")
	list("target="+url.QueryEscape("   "), 200).decode(t, &cards)
	require.Len(t, cards.Items, 1, "只有空白時不篩選目標")
	require.Equal(t, room.ID, cards.Items[0].ID)

	var joined struct {
		PartyID uuid.UUID `json:"party_id"`
	}
	s.quickJoin(t, player, `{"target":"   "}`, 200).decode(t, &joined)
	require.Equal(t, room.ID, joined.PartyID)
}

func TestLobbyQuickJoin_SkipsKickLimitedPartyWithoutLocking(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	host := s.member(t, "QJKHOST", 80)
	kicked, _ := s.createParty(t, host, createBody(host.characterID, raid), 201)
	other := s.member(t, "QJKOTHR", 80)
	open, _ := s.createParty(t, other, createBody(other.characterID, raid), 201)
	player := s.member(t, "QJKPLAY", 60)
	for range 3 {
		s.apply(t, player, kicked.ID, "", 201)
		var id string
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id::text FROM party.party_members
			WHERE party_id=$1 AND character_id=$2 AND left_at IS NULL`, kicked.ID, player.characterID).Scan(&id))
		s.removePartyMember(t, kicked.ID, host, id, 204)
	}

	// 被踢達上限的隊伍排在最前面也不應成為候選，快速加入不必等它的隊伍鎖。
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, "SELECT 1 FROM party.parties WHERE id=$1 FOR UPDATE", kicked.ID)
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, quickJoinPath, randomIP(), player.token, "{}")
		done <- r
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(3 * time.Second):
		require.NoError(t, tx.Rollback(ctx))
		<-done
		t.Fatal("快速加入等待了被踢達上限隊伍的鎖")
	}
	require.NoError(t, tx.Rollback(ctx))
	require.Equal(t, 200, r.status, string(r.body))
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"slot_id":%q}`, open.ID, open.Slots[1].ID), string(r.body))
}
