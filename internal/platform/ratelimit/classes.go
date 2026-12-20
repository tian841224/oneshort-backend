// 用途：限流類別表，是各類別數值的唯一定義。
// 數值是程式常數，不做成環境變數；要調整就改這裡並走 review。

package ratelimit

import "time"

// Class 是限流類別。HTTP 路由在 httpx.Route.RateLimit 宣告；沒宣告時 GET 用 Query、其他用 Write。
type Class string

// HTTP 路由使用的限流類別。
const (
	Query       Class = "query"        // 一般讀取
	PublicQuery Class = "public_query" // 公開查詢：快速登入代碼狀態、Discord 授權網址（依 IP）
	Write       Class = "write"        // 一般寫入
	Login       Class = "login"        // 快速登入、Discord callback（依 IP）
	GuestCreate Class = "guest_create" // POST /guest-sessions（依 IP）
	BugReport   Class = "bug_report"   // POST /bug-reports（依 IP）
	ChatLobby   Class = "chat_lobby"   // WebSocket 大廳發言（依帳號）
	ChatParty   Class = "chat_party"   // WebSocket 隊伍發言（依帳號）
	ChatGuild   Class = "chat_guild"   // WebSocket 公會發言（依帳號）
	WSConnect   Class = "ws_connect"   // WebSocket /ws 握手升級（依 IP）
	WSSubscribe Class = "ws_subscribe" // WebSocket 已登入者訂閱私密房間，授權前扣額度（依帳號）
	// MediaImage 與 MediaPreview 會讓伺服器連外讀取圖片，都依 IP 計算（訪客帳號很便宜）。
	// MediaPreview 額度較少，預覽與儲存頭像、公會圖示時讀取新連結共用同一份額度，避免被當成開放代理。
	MediaImage   Class = "media_image"   // GET /characters/{id}/avatar、/guilds/{id}/icon（依 IP）
	MediaPreview Class = "media_preview" // POST /media/previews 與儲存新圖示連結（依 IP）

	// PartyPassword 與 PartyPasswordIP 是隊伍密碼比對的兩層限流，由 party 在比對前以 Allow 先扣額度、
	// 密碼正確時以 Refund 退還，所以實際只計密碼錯誤。subject 分別是「帳號:隊伍」與來源 IP。
	PartyPassword   Class = "party_password"    // 同帳號對同一隊
	PartyPasswordIP Class = "party_password_ip" // 同一 IP（不分隊伍）
	GuildPassword   Class = "guild_password"    // 同帳號對同一公會的密碼錯誤
	GuildPasswordIP Class = "guild_password_ip" // 同一 IP 的公會密碼錯誤
)

// Rule 是一條 GCRA 規則：平均每 Period 允許 Limit 次，連續最多可以一次用掉 Burst 次。
type Rule struct {
	Limit  int
	Period time.Duration
	Burst  int
}

// interval 是兩次請求之間的平均間隔（GCRA 的 emission interval）。
func (r Rule) interval() time.Duration { return r.Period / time.Duration(r.Limit) }

// spec 是一個類別的設定：所有規則都通過才放行；byIP 為 true 時不論有沒有 session 都以 IP 計算
// （訪客帳號很便宜，不能讓每個訪客各有一份額度）。
type spec struct {
	rules []Rule
	byIP  bool
}

// classes 是限流類別表。
var classes = map[Class]spec{
	Query:        {rules: []Rule{{Limit: 100, Period: time.Minute, Burst: 100}}},
	PublicQuery:  {rules: []Rule{{Limit: 100, Period: time.Minute, Burst: 100}}, byIP: true},
	Write:        {rules: []Rule{{Limit: 20, Period: time.Minute, Burst: 20}}},
	Login:        {rules: []Rule{{Limit: 5, Period: time.Minute, Burst: 5}}, byIP: true},
	GuestCreate:  {rules: []Rule{{Limit: 20, Period: time.Hour, Burst: 20}, {Limit: 1, Period: 10 * time.Second, Burst: 1}}, byIP: true},
	BugReport:    {rules: []Rule{{Limit: 3, Period: time.Minute, Burst: 3}}, byIP: true},
	ChatLobby:    {rules: []Rule{{Limit: 1, Period: 5 * time.Second, Burst: 1}}},
	ChatParty:    {rules: []Rule{{Limit: 1, Period: time.Second, Burst: 5}}},
	ChatGuild:    {rules: []Rule{{Limit: 1, Period: time.Second, Burst: 5}}},
	WSConnect:    {rules: []Rule{{Limit: 120, Period: time.Minute, Burst: 120}}, byIP: true},
	WSSubscribe:  {rules: []Rule{{Limit: 10, Period: time.Second, Burst: 30}}},
	MediaImage:   {rules: []Rule{{Limit: 300, Period: time.Minute, Burst: 300}}, byIP: true},
	MediaPreview: {rules: []Rule{{Limit: 10, Period: time.Minute, Burst: 10}}, byIP: true},

	PartyPassword:   {rules: []Rule{{Limit: 5, Period: 10 * time.Minute, Burst: 5}}},
	PartyPasswordIP: {rules: []Rule{{Limit: 30, Period: time.Hour, Burst: 30}}, byIP: true},
	GuildPassword:   {rules: []Rule{{Limit: 5, Period: 10 * time.Minute, Burst: 5}}},
	GuildPasswordIP: {rules: []Rule{{Limit: 30, Period: time.Hour, Burst: 30}}, byIP: true},
}

// Valid 回報 c 是否是表中的類別。
func (c Class) Valid() bool {
	_, ok := classes[c]
	return ok
}

// ByIP 回報這個類別是否一律以來源 IP 計算。
func (c Class) ByIP() bool { return classes[c].byIP }
