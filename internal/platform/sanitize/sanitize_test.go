// 用途：驗證 platform/sanitize 的公會 HTML 白名單清洗、連結安全屬性、空白判斷、可見字數與模糊測試。

package sanitize_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/sanitize"
)

func TestGuildHTML_AllowedTagsAndLinks(t *testing.T) {
	raw := `<h1>公會介紹</h1><p>歡迎加入 <strong>OneShort</strong>，<em>一起</em>打王！</p>` +
		`<ul><li>規則一</li><li>規則二</li></ul>` +
		`<p><a href="https://example.com/guide?a=1&b=2">攻略連結</a>` +
		`與 <a href="http://example.org">備用連結</a></p>` +
		`<blockquote><code>/join</code></blockquote><hr><del>舊規則</del><u>底線</u><span>備註</span>`

	res := sanitize.GuildHTML(raw)
	require.NotContains(t, res.HTML, "<html>")
	require.NotContains(t, res.HTML, "<body>")
	require.Contains(t, res.HTML, "<h1>公會介紹</h1>")
	require.Contains(t, res.HTML, "<strong>OneShort</strong>")
	require.Contains(t, res.HTML, "<em>一起</em>")
	require.Contains(t, res.HTML, "<ul><li>規則一</li><li>規則二</li></ul>")
	require.Contains(t, res.HTML, `href="https://example.com/guide?a=1&amp;b=2"`)
	require.Contains(t, res.HTML, `href="http://example.org"`)
	require.Contains(t, res.HTML, "nofollow")
	require.Contains(t, res.HTML, "noopener")
	require.Contains(t, res.HTML, "noreferrer")
	require.Greater(t, res.VisibleRunes, 0)
}

func TestGuildHTML_StripsDangerousAndDisallowedContent(t *testing.T) {
	cases := map[string]struct {
		raw        string
		wantSub    string
		forbidSubs []string
	}{
		"移除 script 與事件屬性": {
			raw:        `<script>alert(1)</script><p onclick="alert(2)">歡迎<strong>加入</strong></p>`,
			wantSub:    `<p>歡迎<strong>加入</strong></p>`,
			forbidSubs: []string{"<script", "alert(", "onclick"},
		},
		"移除 img、table、svg、iframe": {
			raw:        `<p>正文</p><img src="https://evil.example/x.png" onerror="alert(1)"><table><tr><td>x</td></tr></table><svg onload="alert(1)"></svg><iframe src="https://evil.example"></iframe>`,
			wantSub:    "<p>正文</p>x",
			forbidSubs: []string{"<img", "<table", "<tr", "<td", "<svg", "<iframe", "onerror"},
		},
		"移除 style 與 class 屬性": {
			raw:        `<p class="danger" style="color:red"><span style="font-size:99px">文字</span></p>`,
			wantSub:    `<p><span>文字</span></p>`,
			forbidSubs: []string{"class=", "style="},
		},
		"移除 javascript 與 data 連結": {
			raw:        `<p><a href="javascript:alert(1)">點我</a> <a href="data:text/html,<script>alert(1)</script>">再點</a></p>`,
			wantSub:    "<p>點我 再點</p>",
			forbidSubs: []string{"javascript:", "data:", "href="},
		},
		"移除相對路徑連結": {
			raw:        `<p><a href="/admin">管理頁</a></p>`,
			wantSub:    "<p>管理頁</p>",
			forbidSubs: []string{"href="},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res := sanitize.GuildHTML(tc.raw)
			require.Equal(t, tc.wantSub, res.HTML)
			for _, forbid := range tc.forbidSubs {
				require.NotContains(t, strings.ToLower(res.HTML), strings.ToLower(forbid))
			}
		})
	}
}

func TestGuildHTML_EmptyAndVisibleRunes(t *testing.T) {
	t.Run("清洗會移除的屬性含零字元", func(t *testing.T) {
		const raw = "<p class=\"a\x00b\">集合</p>"
		require.Equal(t, "<p>集合</p>", sanitize.GuildHTML(raw).HTML)
		require.Zero(t, sanitize.GuildBodyHTML(raw))
	})

	cases := map[string]struct {
		raw       string
		wantEmpty bool
		wantRunes int
	}{
		"空字串": {
			raw:       "",
			wantEmpty: true,
			wantRunes: 0,
		},
		"只有空白與換行": {
			raw:       "   \t\n\u3000  ",
			wantEmpty: true,
			wantRunes: 0,
		},
		"只有空段落與 br": {
			raw:       "<p>   <br></p><p>&nbsp;\u00a0</p>",
			wantEmpty: true,
			wantRunes: 0,
		},
		"只剩危險標籤時清洗為空": {
			raw:       `<script>alert(1)</script><img src="https://example.com/a.png">`,
			wantEmpty: true,
			wantRunes: 0,
		},
		"中文、emoji 與 HTML entity 依可見字元計數": {
			raw:       "<p>  公會🔥 &amp; &lt;測試&gt;  </p>",
			wantEmpty: false,
			wantRunes: 10, // "公會🔥 & <測試>"（10 runes）
		},
		"NUL 位元組不應留存": {
			raw:       "<p>公會\x00介紹測試</p>",
			wantEmpty: false,
			wantRunes: 6,
		},
		"HTML 編碼 NUL 不應留存 NUL 位元組": {
			raw:       "<p>公會&#0;測試</p>",
			wantEmpty: false,
			wantRunes: 5,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res := sanitize.GuildHTML(tc.raw)
			require.NotContains(t, res.HTML, "\x00")
			if tc.wantEmpty {
				require.Empty(t, res.HTML)
			} else {
				require.NotEmpty(t, res.HTML)
			}
			require.Equal(t, tc.wantRunes, res.VisibleRunes)
			require.Equal(t, tc.wantRunes, sanitize.VisibleRuneCount(res.HTML))
		})
	}
}

func FuzzGuildHTML(f *testing.F) {
	seeds := []string{
		"",
		"<p>正常文字</p>",
		`<script>alert(1)</script><p>測試</p>`,
		`<a href="javascript:alert(1)">bad</a>`,
		`<a href="https://example.com">ok</a>`,
		`<p>&nbsp;&amp;&lt;&gt;</p>`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		res := sanitize.GuildHTML(raw)
		require.NotContains(t, res.HTML, "\x00")
		lower := strings.ToLower(res.HTML)
		require.NotContains(t, lower, "<script")
		require.NotContains(t, lower, "javascript:")
		require.GreaterOrEqual(t, res.VisibleRunes, 0)
		if res.HTML == "" {
			require.Zero(t, res.VisibleRunes)
		}
	})
}
