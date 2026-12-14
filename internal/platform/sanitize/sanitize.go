// Package sanitize 提供富文字 HTML 的白名單清洗與可見字元計算工具。
//
// 用途：確保儲存在資料庫中的 `_html` 欄位（如公會介紹）只保留安全的排版標籤與連結，
// 並能一致計算清洗後的可見字元數與判斷是否為空內容。
package sanitize

import (
	"html"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/microcosm-cc/bluemonday"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Result 是 HTML 白名單清洗後的結果。
type Result struct {
	HTML         string
	VisibleRunes int
}

var (
	guildPolicy = newGuildPolicy()
	stripPolicy = bluemonday.StrictPolicy()
)

func newGuildPolicy() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements(
		"p", "br", "strong", "b", "em", "i", "u", "s", "del",
		"ul", "ol", "li", "blockquote", "code", "pre",
		"h1", "h2", "h3", "h4", "h5", "h6", "hr", "span",
	)
	p.AllowAttrs("href").OnElements("a")
	p.AllowURLSchemes("http", "https")
	p.AllowRelativeURLs(false)
	p.RequireParseableURLs(true)
	p.RequireNoFollowOnLinks(true)
	p.RequireNoReferrerOnLinks(true)
	return p
}

// GuildBodyHTML 清洗公告與聊天內文。原文含零字元時回傳空結果，讓寫入端拒絕整筆異動。
func GuildBodyHTML(raw string) Result {
	if strings.ContainsRune(raw, 0) {
		return Result{}
	}
	return GuildHTML(raw)
}

// GuildHTML 以公會富文字白名單清洗 raw，並計算可見字元數。
// 清洗後若沒有任何可見文字，回傳空的 Result{HTML: "", VisibleRunes: 0}。
func GuildHTML(raw string) Result {
	clean := guildPolicy.Sanitize(strings.ReplaceAll(raw, "\x00", ""))
	clean = enforceLinkRel(clean)
	clean = strings.ReplaceAll(clean, "\x00", "")
	visible := VisibleRuneCount(clean)
	if visible == 0 {
		return Result{}
	}
	return Result{
		HTML:         clean,
		VisibleRunes: visible,
	}
}

// VisibleRuneCount 計算已清洗 HTML 去除標籤、解碼 HTML entity 並去除前後空白後的 Unicode 字元數。
func VisibleRuneCount(sanitizedHTML string) int {
	if sanitizedHTML == "" {
		return 0
	}
	plain := stripPolicy.Sanitize(sanitizedHTML)
	plain = html.UnescapeString(plain)
	plain = strings.TrimFunc(plain, unicode.IsSpace)
	if plain == "" {
		return 0
	}
	return utf8.RuneCountInString(plain)
}

// enforceLinkRel 確保所有 <a> 元素的 rel 屬性固定為 nofollow noopener noreferrer。
func enforceLinkRel(s string) string {
	if !strings.Contains(strings.ToLower(s), "<a") {
		return s
	}
	ctx := &xhtml.Node{Type: xhtml.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := xhtml.ParseFragment(strings.NewReader(s), ctx)
	if err != nil {
		return s
	}
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "a" {
			hasHref := false
			attrs := make([]xhtml.Attribute, 0, len(n.Attr)+1)
			for _, a := range n.Attr {
				if a.Key == "href" {
					hasHref = true
				}
				if a.Key == "rel" {
					continue
				}
				attrs = append(attrs, a)
			}
			if hasHref {
				attrs = append(attrs, xhtml.Attribute{Key: "rel", Val: "nofollow noopener noreferrer"})
			}
			n.Attr = attrs
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	var out strings.Builder
	for _, n := range nodes {
		walk(n)
		if err := xhtml.Render(&out, n); err != nil {
			return s
		}
	}
	return out.String()
}
