//go:build integration

// 用途：從 WebSocket 與 HTTP 驗證在大廳和隊伍聊天 tag 發言人的成立條件、通知對象、重送與並發。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	mentionBody = "＠對方 我可以一起！"
	mentionType = "chat.mentioned"
	// 大廳每帳號 5 秒 1 則，前進時鐘後才能再次發言。
	lobbyChatWait = 6 * time.Second
)

// mentionedMessage 保留 mention 的原始 JSON，分辨欄位缺漏、null 與有值。
type mentionedMessage struct {
	MessageID string          `json:"message_id"`
	Body      string          `json:"body"`
	Mention   json.RawMessage `json:"mention"`
}

func sendMention(t *testing.T, ws *websocket.Conn, room, key, body string, target uuid.UUID) lobbyWSReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return lobbyWSCall(t, ctx, ws, map[string]string{
		"op": "chat.send", "ref": "mention", "room": room, "client_msg_id": key, "body": body,
		"mention_character_id": target.String(),
	})
}

// speak 以新連線發一則不 tag 人的訊息，讓角色成為該聊天室的發言人。
func (s identityServer) speak(t *testing.T, actor partyActor, room, body string) {
	t.Helper()
	ws := dialTestWS(t, s.srv, actor.token)
	reply := sendChat(t, ws, room, uuid.NewString(), body)
	require.Equal(t, "ack", reply.Op, reply.Code)
	require.NotEmpty(t, reply.Data)
	require.NoError(t, ws.CloseNow())
}

// mentionOK 送出 tag 對象的訊息並確認已儲存，回傳 ack 內容。
func (s identityServer) mentionOK(t *testing.T, actor partyActor, room string, target uuid.UUID) string {
	t.Helper()
	ws := dialTestWS(t, s.srv, actor.token)
	reply := sendMention(t, ws, room, uuid.NewString(), mentionBody, target)
	require.Equal(t, "ack", reply.Op, reply.Code)
	require.NotEmpty(t, reply.Data)
	require.NoError(t, ws.CloseNow())
	return string(reply.Data)
}

func (s identityServer) chatHistory(t *testing.T, actor partyActor, path string) []mentionedMessage {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodGet, path, "", http.StatusOK)
	var page struct {
		Items []mentionedMessage `json:"items"`
	}
	r.decode(t, &page)
	require.NotEmpty(t, page.Items)
	return page.Items
}

func (s identityServer) lastChat(t *testing.T, actor partyActor, path string) mentionedMessage {
	t.Helper()
	items := s.chatHistory(t, actor, path)
	return items[len(items)-1]
}

// requireLastMention 核對最新一則訊息的原文與 tag 對象；name 為空字串代表 mention 應是 null。
func (s identityServer) requireLastMention(t *testing.T, actor partyActor, path string, target uuid.UUID, name string) {
	t.Helper()
	last := s.lastChat(t, actor, path)
	require.Equal(t, mentionBody, last.Body)
	want := "null"
	if name != "" {
		want = fmt.Sprintf(`{"id":%q,"name":%q}`, target, name)
	}
	require.NotEmpty(t, last.Mention, "每則訊息都要有 mention 欄位")
	require.JSONEq(t, want, string(last.Mention))
}

func (s identityServer) mentionPrincipal(t *testing.T, actor partyActor) principal.Principal {
	t.Helper()
	p, err := s.container.Identity.Resolve(t.Context(), actor.token)
	require.NoError(t, err)
	return p
}

// handleMention 直接呼叫發言操作，不經過連線的發言頻率限制。
func (s identityServer) handleMention(ctx context.Context, p principal.Principal, room, key string, target uuid.UUID) (json.RawMessage, error) {
	raw, err := json.Marshal(map[string]any{
		"room": room, "client_msg_id": key, "body": mentionBody, "mention_character_id": target,
	})
	if err != nil {
		return nil, err
	}
	return s.container.Messaging.ClientOps()[0].Handle(ctx, p, raw)
}

func TestChatMention_LobbyNotifiesRecentSpeaker(t *testing.T) {
	s := newIdentityServer(t)
	sender, target := s.member(t, "MNSEND", 80), s.member(t, "MNTARG", 60)
	room := dialTestWS(t, s.srv, "")
	startGatewayAndOutbox(t, s.container, true)
	readWSUntil(t, room, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	s.speak(t, target, "lobby", "徵一位")
	require.Equal(t, "ack", subscribeRoom(t, room, "lobby").Op)
	inbox := dialTestWS(t, s.srv, target.token)
	s.mentionOK(t, sender, "lobby", target.characterID)

	event := readWSUntil(t, room, func(e realtime.WireEvent) bool { return e.Type == "chat.message_created" })
	var live mentionedMessage
	require.NoError(t, json.Unmarshal(event.Data, &live))
	require.Equal(t, mentionBody, live.Body)
	require.JSONEq(t, fmt.Sprintf(`{"id":%q,"name":"玩家MNTARG"}`, target.characterID), string(live.Mention))
	history := s.chatHistory(t, partyActor{}, "/lobby/messages")
	require.Len(t, history, 2)
	require.Equal(t, "null", string(history[0].Mention))
	require.Equal(t, live.MessageID, history[1].MessageID)
	require.JSONEq(t, string(live.Mention), string(history[1].Mention))

	notice := readWSUntil(t, inbox, func(e realtime.WireEvent) bool { return e.Type == "notification.created" })
	require.Equal(t, "account:"+s.membershipAccount(t, target).String(), notice.Room)
	var payload struct {
		Type  string          `json:"type"`
		Data  json.RawMessage `json:"data"`
		Actor struct {
			ID uuid.UUID `json:"id"`
		} `json:"actor"`
	}
	require.NoError(t, json.Unmarshal(notice.Data, &payload))
	require.Equal(t, mentionType, payload.Type)
	require.JSONEq(t, `{"party_id":null}`, string(payload.Data))
	require.Equal(t, sender.characterID, payload.Actor.ID)
	require.NotContains(t, string(notice.Data), "我可以一起")
	require.Equal(t, []string{mentionType}, s.notificationTypes(t, target))
	require.Empty(t, s.notificationTypes(t, sender))

	// 名稱在讀取時查詢，改名後歷史顯示新名稱。
	_, err := s.pool.Exec(t.Context(), "UPDATE identity.characters SET name = '新名稱' WHERE id = $1", target.characterID)
	require.NoError(t, err)
	s.requireLastMention(t, sender, "/lobby/messages", target.characterID, "新名稱")
}

func TestChatMention_OfflineAccountReadsNotificationLater(t *testing.T) {
	s := newIdentityServer(t)
	sender, target := s.guestActor(t), s.member(t, "MNAWAY", 60)
	s.speak(t, target, "lobby", "徵一位")
	s.mentionOK(t, sender, "lobby", target.characterID)
	s.clk.Advance(time.Hour)

	r := s.membershipRequest(t, target, http.MethodGet, "/me/notifications/unread-count", "", http.StatusOK)
	require.JSONEq(t, `{"unread_count":1}`, string(r.body))
	r = s.membershipRequest(t, target, http.MethodGet, "/me/notifications", "", http.StatusOK)
	require.NotContains(t, string(r.body), "我可以一起")
	var page struct {
		Items []struct {
			Type   string          `json:"type"`
			Data   json.RawMessage `json:"data"`
			ReadAt *time.Time      `json:"read_at"`
			Actor  struct {
				ID   uuid.UUID `json:"id"`
				Name string    `json:"name"`
			} `json:"actor"`
		} `json:"items"`
	}
	r.decode(t, &page)
	require.Len(t, page.Items, 1)
	require.Equal(t, mentionType, page.Items[0].Type)
	require.JSONEq(t, `{"party_id":null}`, string(page.Items[0].Data))
	require.Nil(t, page.Items[0].ReadAt)
	require.Equal(t, sender.characterID, page.Items[0].Actor.ID)
	require.Equal(t, "阿明", page.Items[0].Actor.Name)
}

func TestChatMention_OwnAccountIsNotNotified(t *testing.T) {
	s := newIdentityServer(t)
	player := s.member(t, "MNSELF", 80)
	s.speak(t, player, "lobby", "徵一位")
	s.clk.Advance(lobbyChatWait)
	s.mentionOK(t, player, "lobby", player.characterID)
	s.requireLastMention(t, player, "/lobby/messages", player.characterID, "玩家MNSELF")

	alt := s.leaveAlt(t, player)
	s.membershipRequest(t, player, http.MethodPatch, "/me/session", fmt.Sprintf(`{"current_character_id":%q}`, alt.characterID), http.StatusOK)
	s.clk.Advance(lobbyChatWait)
	s.mentionOK(t, alt, "lobby", player.characterID)
	s.requireLastMention(t, player, "/lobby/messages", player.characterID, "玩家MNSELF")
	require.Empty(t, s.notificationTypes(t, player))
}

func TestChatMention_PartyNotifiesOnlyAccountsInParty(t *testing.T) {
	s := newIdentityServer(t)
	leader, player := s.member(t, "MNHOST", 80), s.member(t, "MNPLAY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), http.StatusCreated)
	room, path := realtime.PartyChatRoom(party.ID), "/parties/"+party.ID.String()+"/messages"
	application, _ := s.apply(t, player, party.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", application.Status)
	mentions := func() (n int) {
		t.Helper()
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.notifications
			WHERE account_id=$1 AND type=$2 AND data=jsonb_build_object('party_id', $3::text)`,
			s.membershipAccount(t, player), mentionType, party.ID).Scan(&n))
		return n
	}
	s.speak(t, player, room, "我到了")

	s.mentionOK(t, leader, room, player.characterID)
	s.requireLastMention(t, leader, path, player.characterID, "玩家MNPLAY")
	require.Equal(t, 1, mentions())

	// 同帳號仍有其他角色在隊，帳號就還在隊伍裡。
	alt := s.leaveAlt(t, player)
	application, _ = s.apply(t, alt, party.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", application.Status)
	s.removePartyMember(t, party.ID, player, "me?character_id="+player.characterID.String(), http.StatusNoContent)
	s.mentionOK(t, leader, room, player.characterID)
	require.Equal(t, 2, mentions())

	// 全部離隊後留在房內看房，仍可讀寫隊聊，但不再通知。
	s.removePartyMember(t, party.ID, player, "me?all=true", http.StatusNoContent)
	s.speak(t, player, room, "我先看一下")
	s.mentionOK(t, leader, room, player.characterID)
	s.requireLastMention(t, leader, path, player.characterID, "玩家MNPLAY")
	require.Equal(t, 2, mentions())
	s.leaveVisit(t, player, party.ID, http.StatusNoContent)
	s.requireChatDenied(t, player, party.ID)
	s.mentionOK(t, leader, room, player.characterID)
	s.requireLastMention(t, leader, path, player.characterID, "玩家MNPLAY")
	require.Equal(t, 2, mentions())

	// 沒有入隊、只看房的發言者也不通知。
	visitor := s.member(t, "MNVISIT", 60)
	s.enterQuick(t, visitor, party.ID, "", http.StatusNoContent)
	s.speak(t, visitor, room, "還有缺人嗎")
	s.mentionOK(t, leader, room, visitor.characterID)
	s.requireLastMention(t, leader, path, visitor.characterID, "玩家MNVISIT")
	require.NotContains(t, s.notificationTypes(t, visitor), mentionType)
}

func TestChatMention_PartyNotifiesGuestAndGuildMembers(t *testing.T) {
	for _, tc := range []struct {
		name string
		join func(*testing.T, identityServer, partyActor) (partyActor, partyBody, string)
	}{
		{"訪客隊員", func(t *testing.T, s identityServer, leader partyActor) (partyActor, partyBody, string) {
			party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), http.StatusCreated)
			return s.guestActor(t), party, "阿明"
		}},
		{"公會隊伍成員", func(t *testing.T, s identityServer, leader partyActor) (partyActor, partyBody, string) {
			member := s.member(t, "MNGUILD", 60)
			guild := s.membershipGuild(t, leader, `{"name":"通知公會","join_mode":"OPEN"}`)
			s.joinGuildAs(t, member, guild, "{}", "JOINED")
			return member, s.guildParty(t, guild, leader), "玩家MNGUILD"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			leader := s.member(t, "MNLEAD", 80)
			target, party, name := tc.join(t, s, leader)
			room, path := realtime.PartyChatRoom(party.ID), "/parties/"+party.ID.String()+"/messages"
			application, _ := s.apply(t, target, party.ID, "", http.StatusCreated)
			require.Equal(t, "ACCEPTED", application.Status)
			s.speak(t, target, room, "我到了")
			requireNotified := func(want int) {
				t.Helper()
				s.requireGuildCount(t, want, `SELECT count(*) FROM messaging.notifications
					WHERE account_id=$1 AND type=$2 AND data=jsonb_build_object('party_id', $3::text)`,
					s.membershipAccount(t, target), mentionType, party.ID)
			}

			s.mentionOK(t, leader, room, target.characterID)
			s.requireLastMention(t, leader, path, target.characterID, name)
			requireNotified(1)

			s.removePartyMember(t, party.ID, target, "me?all=true", http.StatusNoContent)
			s.mentionOK(t, leader, room, target.characterID)
			s.requireLastMention(t, leader, path, target.characterID, name)
			requireNotified(1)
		})
	}
}

func TestChatMention_RequiresRecentMessageInSameRoom(t *testing.T) {
	s := newIdentityServer(t)
	leader, player := s.member(t, "MNRHOST", 80), s.member(t, "MNRPLAY", 60)
	silent, old := s.member(t, "MNRMUTE", 60), s.member(t, "MNROLD", 60)
	raid := s.firstRaidTargetID(t)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, raid), http.StatusCreated)
	application, _ := s.apply(t, player, party.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", application.Status)
	partyRoom := realtime.PartyChatRoom(party.ID)
	s.speak(t, old, "lobby", "昨天的發言")
	s.clk.Advance(24 * time.Hour)
	s.speak(t, player, partyRoom, "只在隊伍發言")

	refused := func(t *testing.T, sender partyActor, room, path string, target uuid.UUID) {
		t.Helper()
		s.clk.Advance(lobbyChatWait)
		s.mentionOK(t, sender, room, target)
		s.requireLastMention(t, sender, path, uuid.Nil, "")
	}
	lobbyPath, partyPath := "/lobby/messages", "/parties/"+party.ID.String()+"/messages"
	for name, target := range map[string]uuid.UUID{
		"從未發言": silent.characterID, "發言已滿 24 小時": old.characterID, "只在隊伍發言": player.characterID,
		"角色不存在": uuid.New(), "角色編號為零": uuid.Nil,
	} {
		t.Run(name, func(t *testing.T) { refused(t, leader, "lobby", lobbyPath, target) })
	}
	s.speak(t, silent, "lobby", "只在大廳發言")
	t.Run("只在大廳發言", func(t *testing.T) { refused(t, leader, partyRoom, partyPath, silent.characterID) })
	other, _ := s.createParty(t, silent, createBody(silent.characterID, raid), http.StatusCreated)
	s.speak(t, silent, realtime.PartyChatRoom(other.ID), "只在別的隊伍發言")
	t.Run("只在別的隊伍發言", func(t *testing.T) { refused(t, leader, partyRoom, partyPath, silent.characterID) })
	newcomer := s.member(t, "MNRNEW", 60)
	t.Run("第一則訊息就 tag 自己", func(t *testing.T) { refused(t, newcomer, "lobby", lobbyPath, newcomer.characterID) })
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications WHERE type=$1", mentionType)
}

func TestChatMention_RetryNotifiesOnce(t *testing.T) {
	s := newIdentityServer(t)
	sender, target, other := s.member(t, "MNREP1", 80), s.member(t, "MNREP2", 60), s.member(t, "MNREP3", 60)
	s.speak(t, target, "lobby", "徵一位")
	s.speak(t, other, "lobby", "我也徵")
	key := uuid.NewString()
	first := sendMention(t, dialTestWS(t, s.srv, sender.token), "lobby", key, mentionBody, target.characterID)
	require.Equal(t, "ack", first.Op, first.Code)
	// 斷線後以新連線重送，回覆與第一次相同。
	s.clk.Advance(lobbyChatWait)
	again := sendMention(t, dialTestWS(t, s.srv, sender.token), "lobby", key, mentionBody, target.characterID)
	require.Equal(t, "ack", again.Op, again.Code)
	require.JSONEq(t, string(first.Data), string(again.Data))
	// 重送只核對原本的內容，改 tag 別人仍回第一次的結果。
	p := s.mentionPrincipal(t, sender)
	for _, err := range testkit.RunConcurrently(4, func(i int) error {
		ack, err := s.handleMention(t.Context(), p, "lobby", key, []uuid.UUID{target.characterID, other.characterID}[i%2])
		if err == nil && string(ack) != string(first.Data) {
			return fmt.Errorf("重送結果不同：%s", ack)
		}
		return err
	}) {
		require.NoError(t, err)
	}
	require.Equal(t, []string{mentionType}, s.notificationTypes(t, target))
	require.Empty(t, s.notificationTypes(t, other))
	s.requireLastMention(t, sender, "/lobby/messages", target.characterID, "玩家MNREP2")
	require.Len(t, s.chatHistory(t, sender, "/lobby/messages"), 3)
}

func TestChatMention_RejectedInGuildAndDirectRooms(t *testing.T) {
	s := newDMServer(t)
	leader, member := s.member(t, "MNGLDR", 80), s.member(t, "MNGMEM", 70)
	guild := s.membershipGuild(t, leader, `{"name":"提及公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, guild, "{}", "JOINED")
	guildRoom := "guild:" + strings.TrimPrefix(guild, "/guilds/")
	directRoom := "direct:" + dmOpen(t, s, leader, member).ID
	speaker, ws := dialTestWS(t, s.srv, member.token), dialTestWS(t, s.srv, leader.token)
	require.Equal(t, "ack", sendGuildChat(t, speaker, guildRoom, uuid.NewString(), "公會發言").Op)
	require.Equal(t, "ack", sendChat(t, speaker, directRoom, uuid.NewString(), "私訊發言").Op)

	for room, field := range map[string]string{guildRoom: "body_html", directRoom: "body"} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		reply := lobbyWSCall(t, ctx, ws, map[string]string{
			"op": "chat.send", "ref": "mention", "room": room, "client_msg_id": uuid.NewString(),
			field: mentionBody, "mention_character_id": member.characterID.String(),
		})
		cancel()
		require.Equal(t, "REQUEST_VALIDATION_FAILED", reply.Code, room)
		require.Empty(t, reply.Data)
	}
	s.requireGuildCount(t, 2, "SELECT count(*) FROM messaging.chat_messages")
	require.NotContains(t, s.notificationTypes(t, member), mentionType)
}

func TestChatMention_InactiveTargetIsNotNotified(t *testing.T) {
	s := newIdentityServer(t)
	sender := s.member(t, "MNLIVE", 80)
	// 分身發言後切回主角色，才能停用或刪除分身。帳號仍有主角色可用。
	inactiveAlt := func(code, method, body string, status int) partyActor {
		t.Helper()
		owner := s.member(t, code, 60)
		alt := s.leaveAlt(t, owner)
		s.membershipRequest(t, owner, http.MethodPatch, "/me/session", fmt.Sprintf(`{"current_character_id":%q}`, alt.characterID), http.StatusOK)
		s.speak(t, alt, "lobby", "分身發言")
		s.membershipRequest(t, owner, http.MethodPatch, "/me/session", fmt.Sprintf(`{"current_character_id":%q}`, owner.characterID), http.StatusOK)
		s.membershipRequest(t, owner, method, "/me/characters/"+alt.characterID.String(), body, status)
		return alt
	}
	disabled := inactiveAlt("MNOFF", http.MethodPatch, `{"is_active":false}`, http.StatusOK)
	deleted := inactiveAlt("MNDEL", http.MethodDelete, "", http.StatusNoContent)
	guest := s.guestActor(t)
	s.speak(t, guest, "lobby", "訪客發言")
	s.logoutBeforeGuest(t, guest)
	banned := s.member(t, "MNBAN", 60)
	s.speak(t, banned, "lobby", "封禁前發言")
	s.banAccount(t, s.membershipAccount(t, banned), nil)

	for _, tc := range []struct {
		name, display string
		target        partyActor
	}{
		{"角色已停用", "分身", disabled}, {"角色已刪除", "分身", deleted}, {"訪客已結束", "阿明", guest}, {"帳號遭封禁", "玩家MNBAN", banned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.clk.Advance(lobbyChatWait)
			s.mentionOK(t, sender, "lobby", tc.target.characterID)
			s.requireLastMention(t, sender, "/lobby/messages", tc.target.characterID, tc.display)
			require.NotContains(t, s.notificationTypes(t, tc.target), mentionType)
		})
	}
}

func TestChatMention_RechecksTargetAfterWaitingForAccount(t *testing.T) {
	for _, tc := range []struct{ name, change, display string }{
		{"等待期間帳號結束", "UPDATE identity.accounts SET guest_expired_at=created_at WHERE id=$1", "阿明"},
		{"等待期間帳號清除", "DELETE FROM identity.accounts WHERE id=$1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			sender, guest := s.member(t, "MNWAIT", 80), s.guestActor(t)
			s.speak(t, guest, "lobby", "訪客發言")
			account, p := s.membershipAccount(t, guest), s.mentionPrincipal(t, sender)
			tx, err := s.pool.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()
			var blocker int
			require.NoError(t, tx.QueryRow(t.Context(),
				"SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR UPDATE", account).Scan(&blocker))
			finished := make(chan error, 1)
			go func() {
				_, err := s.handleMention(t.Context(), p, "lobby", uuid.NewString(), guest.characterID)
				finished <- err
			}()
			s.waitForPartyQueryLock(t, blocker, "identity.accounts")
			_, err = tx.Exec(t.Context(), tc.change, account)
			require.NoError(t, err)
			require.NoError(t, tx.Commit(t.Context()))
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-time.After(6 * time.Second):
				t.Fatal("等待發言逾時")
			}
			s.requireLastMention(t, sender, "/lobby/messages", guest.characterID, tc.display)
			s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications WHERE type=$1", mentionType)
		})
	}
}

func TestChatMention_MutualMentionsDoNotBlockEachOther(t *testing.T) {
	s := newIdentityServer(t)
	a, b := s.member(t, "MNPAIR1", 80), s.member(t, "MNPAIR2", 60)
	s.speak(t, a, "lobby", "徵一位")
	s.speak(t, b, "lobby", "我也徵")
	actors := []principal.Principal{s.mentionPrincipal(t, a), s.mentionPrincipal(t, b)}
	targets := []uuid.UUID{b.characterID, a.characterID}
	const each = 12
	for _, err := range testkit.RunConcurrently(each*2, func(i int) error {
		_, err := s.handleMention(t.Context(), actors[i%2], "lobby", uuid.NewString(), targets[i%2])
		return err
	}) {
		require.NoError(t, err)
	}
	require.Len(t, s.notificationTypes(t, a), each)
	require.Len(t, s.notificationTypes(t, b), each)
}

func TestChatMention_GuestPurgeKeepsMessage(t *testing.T) {
	s := newIdentityServer(t)
	sender, guest := s.member(t, "MNKEEP", 80), s.guestActor(t)
	s.speak(t, guest, "lobby", "訪客發言")
	s.logoutBeforeGuest(t, guest)
	s.clk.Advance(23 * time.Hour)
	s.mentionOK(t, sender, "lobby", guest.characterID)
	s.requireLastMention(t, sender, "/lobby/messages", guest.characterID, "阿明")
	s.clk.Advance(2 * time.Hour)
	purged, err := s.container.Identity.PurgeExpiredGuests(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, purged)
	s.requireLastMention(t, sender, "/lobby/messages", uuid.Nil, "")
}

func TestChatMention_BlankMessageIsIgnored(t *testing.T) {
	s := newIdentityServer(t)
	sender, target := s.member(t, "MNBLANK", 80), s.member(t, "MNQUIET", 60)
	s.speak(t, target, "lobby", "徵一位")
	reply := sendMention(t, dialTestWS(t, s.srv, sender.token), "lobby", uuid.NewString(), " \t\n ", target.characterID)
	require.Equal(t, "ack", reply.Op, reply.Code)
	require.Empty(t, reply.Data)
	require.Len(t, s.chatHistory(t, sender, "/lobby/messages"), 1)
	require.Empty(t, s.notificationTypes(t, target))
}
