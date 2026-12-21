//go:build integration

// 用途：Idempotency-Key 的端到端整合測試（完整組裝、真的 PostgreSQL 與 Redis）：
// 用 POST /me/characters 驗證相同鍵重送只建立一次並重放原回應、同鍵不同請求被拒絕、
// 業務錯誤不快取、並發相同請求只執行一次，以及保留期限過後鍵會被清除。

package app_test

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
)

// sendIdem 送出帶有 Idempotency-Key 的請求；key 為空字串時不帶標頭。
func sendIdem(t *testing.T, s identityServer, method, path, token, key, body string) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, s.srv.URL+"/api/v3"+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", frontend)
	req.Header.Set("X-Forwarded-For", randomIP())
	req.AddCookie(&http.Cookie{Name: "oneshort_session", Value: token})
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := s.srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return result{req: req, status: resp.StatusCode, header: resp.Header, body: b}
}

func characterCount(t *testing.T, s identityServer, token string) int {
	t.Helper()
	res, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), token, "")
	require.Equal(t, http.StatusOK, res.status, string(res.body))
	var listed struct {
		Items []struct{} `json:"items"`
	}
	res.decode(t, &listed)
	return len(listed.Items)
}

func TestIdempotencyAPI_PlayerCodeReplayChecksCurrentSession(t *testing.T) {
	for _, action := range []string{"建角", "編輯", "切角"} {
		t.Run(action, func(t *testing.T) {
			s := newIdentityServer(t)
			member := s.member(t, "OWNER", 50)
			method, path := http.MethodPost, "/me/characters"
			body := `{"code":"OTHER","name":"分身","job_class_id":0,"level":1,"player_code":"HIDDEN01"}`
			want := http.StatusCreated
			if action == "編輯" {
				method, path, want = http.MethodPatch, path+"/"+member.characterID.String(), http.StatusOK
				body = `{"player_code":"HIDDEN01"}`
			}
			if action == "切角" {
				created, _ := s.send(t, method, path, randomIP(), member.token, body)
				require.Equal(t, http.StatusCreated, created.status)
				var ch struct {
					ID string `json:"id"`
				}
				created.decode(t, &ch)
				method, path, want = http.MethodPatch, "/me/session", http.StatusOK
				body = `{"current_character_id":"` + ch.ID + `"}`
			}
			key := uuid.NewString()
			send := func() result { return sendIdem(t, s, method, path, member.token, key, body) }
			first := send()
			require.Equal(t, want, first.status, string(first.body))
			require.Contains(t, string(first.body), "HIDDEN01")
			replay := send()
			require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"))
			require.JSONEq(t, string(first.body), string(replay.body))

			// 模擬另一實例撤銷 session 而本實例尚未收到廣播。
			p, err := s.container.Identity.Resolve(t.Context(), member.token)
			require.NoError(t, err)
			_, err = s.pool.Exec(t.Context(), `UPDATE identity.sessions SET revoked_at = $2 WHERE id = $1`, p.SessionID, s.clk.Now())
			require.NoError(t, err)
			cached, err := s.container.Identity.Resolve(t.Context(), member.token)
			require.NoError(t, err)
			require.True(t, cached.HasSession())
			denied := send()
			require.Equal(t, http.StatusUnauthorized, denied.status, string(denied.body))
			require.Empty(t, denied.header.Get("Idempotent-Replayed"))
			require.NotContains(t, string(denied.body), "HIDDEN01")
			require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, denied).Code)
		})
	}
}

func TestIdempotencyAPI_ReplayMismatchAndErrorsAreNotCached(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0036","code":"IDEM1","pin":"1234","name":"主角","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	token := cookies[0].Value
	body := `{"player_code":"TEST0037","code":"IDEM2","name":"分身","job_class_id":0,"level":1}`
	key := uuid.NewString()

	first := sendIdem(t, s, http.MethodPost, "/me/characters", token, key, body)
	require.Equal(t, http.StatusCreated, first.status, string(first.body))
	require.Empty(t, first.header.Get("Idempotent-Replayed"))
	require.Equal(t, 2, characterCount(t, s, token))

	t.Run("相同鍵與相同請求重放原回應，不再建立", func(t *testing.T) {
		again := sendIdem(t, s, http.MethodPost, "/me/characters", token, key, body)
		require.Equal(t, http.StatusCreated, again.status)
		require.JSONEq(t, string(first.body), string(again.body))
		require.Equal(t, "true", again.header.Get("Idempotent-Replayed"))
		require.Equal(t, 2, characterCount(t, s, token))
	})

	t.Run("相同鍵但不同請求回 409", func(t *testing.T) {
		other := sendIdem(t, s, http.MethodPost, "/me/characters", token, key, `{"player_code":"TEST0038","code":"IDEM3","name":"另一個","job_class_id":0,"level":1}`)
		require.Equal(t, http.StatusConflict, other.status, string(other.body))
		require.Equal(t, apperr.CodeIdempotencyKeyMismatch, problem(t, other).Code)
		require.Equal(t, 2, characterCount(t, s, token))
	})

	t.Run("業務錯誤不快取，同一個鍵修正後可以重新執行", func(t *testing.T) {
		errKey := uuid.NewString()
		dup := sendIdem(t, s, http.MethodPost, "/me/characters", token, errKey, body) // 角色代碼 IDEM2 已存在
		require.GreaterOrEqual(t, dup.status, 400, string(dup.body))
		require.Equal(t, 2, characterCount(t, s, token))

		fixed := sendIdem(t, s, http.MethodPost, "/me/characters", token, errKey, `{"player_code":"TEST0039","code":"IDEM4","name":"修正","job_class_id":0,"level":1}`)
		require.Equal(t, http.StatusCreated, fixed.status, string(fixed.body))
		require.Equal(t, 3, characterCount(t, s, token))
	})

	t.Run("鍵格式不合法回 400，沒有 session 的請求忽略鍵", func(t *testing.T) {
		bad := sendIdem(t, s, http.MethodPost, "/me/characters", token, "not-a-uuid", body)
		require.Equal(t, http.StatusBadRequest, bad.status)
		require.Equal(t, apperr.CodeIdempotencyKeyInvalid, problem(t, bad).Code)

		anon := sendIdem(t, s, http.MethodPost, "/me/characters", "", uuid.NewString(), body)
		require.Equal(t, http.StatusUnauthorized, anon.status)
		require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, anon).Code)
	})
}

func TestIdempotencyAPI_ConcurrentSameKeyExecutesOnce(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0040","code":"IDEMC1","pin":"1234","name":"主角","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	token := cookies[0].Value
	key := uuid.NewString()
	body := `{"player_code":"TEST0041","code":"IDEMC2","name":"分身","job_class_id":0,"level":1}`

	const n = 6
	statuses := make([]int, n)
	codes := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := sendIdem(t, s, http.MethodPost, "/me/characters", token, key, body)
			statuses[i] = res.status
			if res.status == http.StatusConflict {
				codes[i] = problem(t, res).Code
			}
		}()
	}
	wg.Wait()

	created := 0
	for i, st := range statuses {
		switch st {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			require.Equal(t, apperr.CodeRequestInProgress, codes[i])
		default:
			t.Fatalf("非預期的狀態碼 %d", st)
		}
	}
	require.GreaterOrEqual(t, created, 1)
	require.Equal(t, 2, characterCount(t, s, token), "不論重放幾次，業務只執行一次")
}

func TestIdempotencyAPI_ExpiredKeysArePurged(t *testing.T) {
	s := newIdentityServer(t)
	reg, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"player_code":"TEST0042","code":"IDEMP1","pin":"1234","name":"主角","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, reg.status, string(reg.body))
	token := cookies[0].Value
	key := uuid.NewString()
	require.Equal(t, http.StatusCreated, sendIdem(t, s, http.MethodPost, "/me/characters", token, key,
		`{"player_code":"TEST0043","code":"IDEMP2","name":"分身","job_class_id":0,"level":1}`).status)

	s.clk.Advance(idempotency.RetentionPeriod + time.Minute)
	store := idempotency.NewStore(s.pool, s.clk)
	n, err := store.PurgeExpired(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

func TestIdempotencyAPI_RejectsCharacterReplayWithoutPlayerCode(t *testing.T) {
	s := newIdentityServer(t)
	member := s.member(t, "LEGACY", 80)
	account := s.membershipAccount(t, member)
	character := member.characterID.String()
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/me/characters", `{"code":"LEGACY2","name":"分身","job_class_id":0,"level":1}`, 201},
		{http.MethodPatch, "/me/characters/" + character, `{"name":"不該重放"}`, 200},
		{http.MethodPatch, "/me/session", `{"current_character_id":"` + character + `"}`, 200},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			key := uuid.New()
			hash := idempotency.HashRequest(tc.method+" icon-v1", "/api/v3"+tc.path, []byte(tc.body))
			legacy := `{"id":"` + character + `","code":"LEGACY","name":"舊角色","job_class_id":0,"level":80,"is_active":true,"is_primary":true,"icon_version":null,"created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}`
			if tc.path == "/me/session" {
				legacy = `{"character":` + legacy + `}`
			}
			_, err := s.pool.Exec(t.Context(), `INSERT INTO platform.idempotency_keys
				(account_id,idempotency_key,request_hash,created_at,response_status,response_content_type,response_body,completed_at)
				VALUES ($1,$2,$3,$4,$5,'application/json',$6,$4)`, account, key, hash, s.clk.Now(), tc.status, []byte(legacy))
			require.NoError(t, err)
			r := sendIdem(t, s, tc.method, tc.path, member.token, key.String(), tc.body)
			require.Equal(t, http.StatusConflict, r.status, string(r.body))
			require.Equal(t, apperr.CodeIdempotencyKeyMismatch, problem(t, r).Code)
			require.Empty(t, r.header.Get("Idempotent-Replayed"))
		})
	}
	require.Equal(t, 1, characterCount(t, s, member.token))
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.characters WHERE name='不該重放'")
}

func TestIdempotencyAPI_RejectsLegacyIconResponse(t *testing.T) {
	s := newIdentityServer(t)
	member := s.member(t, "OLDICON", 80)
	account := s.membershipAccount(t, member)
	guild := s.membershipGuild(t, member, `{"name":"保留原名","join_mode":"OPEN"}`)
	character := member.characterID.String()
	const oldCharacter = `{"avatar_url":"https://example.com/old.png"}`
	const oldGuild = `{"icon_url":"https://example.com/old.png"}`
	for _, tc := range []struct {
		method, path, body, response string
		status                       int
	}{
		{http.MethodPost, "/me/characters", `{"code":"OLDCH2","name":"分身","job_class_id":0,"level":1}`, oldCharacter, 201},
		{http.MethodPatch, "/me/characters/" + character, `{"name":"不該改名"}`, oldCharacter, 200},
		{http.MethodPatch, "/me/session", `{"current_character_id":"` + character + `"}`, `{"character":` + oldCharacter + `}`, 200},
		{http.MethodPost, "/guilds", `{"name":"不該建立","join_mode":"OPEN"}`, oldGuild, 201},
		{http.MethodPatch, guild, `{"name":"不該改名"}`, oldGuild, 200},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			key := uuid.New()
			// 舊版只以方法、網址和請求本文識別相同操作。
			hash := idempotency.HashRequest(tc.method, "/api/v3"+tc.path, []byte(tc.body))
			_, err := s.pool.Exec(t.Context(), `INSERT INTO platform.idempotency_keys
				(account_id,idempotency_key,request_hash,created_at,response_status,response_content_type,response_body,completed_at)
				VALUES ($1,$2,$3,$4,$5,'application/json',$6,$4)`, account, key, hash, s.clk.Now(), tc.status, []byte(tc.response))
			require.NoError(t, err)
			r := sendIdem(t, s, tc.method, tc.path, member.token, key.String(), tc.body)
			require.Equal(t, http.StatusConflict, r.status, string(r.body))
			require.Equal(t, apperr.CodeIdempotencyKeyMismatch, problem(t, r).Code)
			require.Empty(t, r.header.Get("Idempotent-Replayed"))
			require.NotContains(t, string(r.body), "old.png")
			s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.idempotency_keys
				WHERE account_id=$1 AND idempotency_key=$2 AND response_body=$3`, account, key, []byte(tc.response))
		})
	}
	require.Equal(t, 1, characterCount(t, s, member.token))
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.characters WHERE name='不該改名'")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE name='保留原名'")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds")
}
