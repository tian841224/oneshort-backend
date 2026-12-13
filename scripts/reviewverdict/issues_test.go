// 用途：驗證自動合併前，審查報告與既有 Issue 會產生哪些待建立的 GitHub 請求。

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const issueDetails = `    background: "合併完成後會清理分支"
    impact: "刪除回傳 422 時可能誤報成功"
    recommendation: "查詢分支的實際狀態"
    verification: "確認分支仍存在時會回報失敗"
`

const trackingCounts = "{critical: 0, high: 0, medium: 0, low: 1, suggestion: 1}"

func trackingComments(t *testing.T, body string) []byte {
	t.Helper()
	first := pages(t, []comment{botComment(report("pass", zero, finding("F9", "Low", "open")))})
	last, err := json.Marshal([]map[string]any{
		{"id": 829, "user": map[string]string{"login": "github-actions[bot]"}, "body": body},
		{"id": 830, "user": map[string]string{"login": "someone"}, "body": report("needs_changes", zero)},
	})
	require.NoError(t, err)
	return append(first, last...)
}

func TestIssueRequests(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	body := report("pass", "{critical: 0, high: 0, medium: 0, low: 2, suggestion: 1}",
		finding("F1", "Medium", "fixed"), finding("F2", "Low", "invalid"),
		finding("F3", "Low", "open")+issueDetails+`    summary: "減少 \"重複查詢\"" # 說明`+"\n",
		finding("F4", "Suggestion", "open")+issueDetails+"    summary: '補上空值案例' # 說明\n",
		finding("F5", "Low", "open")+issueDetails+"    summary: \"補上 #53 的回歸測試\" # 參考 \"舊案例\"\n")
	list := func(existing string) []map[string]string {
		t.Helper()
		var out bytes.Buffer
		require.NoError(t, issueRequests(trackingComments(t, body), "abc1234", "53", strings.NewReader(existing), &out))
		var requests []map[string]string
		for line := range strings.Lines(out.String()) {
			var req map[string]string
			require.NoError(t, json.Unmarshal([]byte(line), &req))
			requests = append(requests, req)
		}
		return requests
	}
	requests := list("[]")
	require.Len(t, requests, 3)
	for _, section := range []string{
		"## 背景\n\n合併完成後會清理分支",
		"## 問題與影響\n\n刪除回傳 422 時可能誤報成功",
		"## 建議作法\n\n查詢分支的實際狀態",
		"## 驗收條件\n\n確認分支仍存在時會回報失敗",
	} {
		require.Contains(t, requests[0]["body"], section)
	}
	require.Contains(t, requests[0]["title"], "Low")
	require.Contains(t, requests[0]["title"], `減少 "重複查詢"`)
	require.Contains(t, requests[0]["body"], "a.go:1")
	require.Contains(t, requests[0]["body"], "https://github.com/owner/repo/pull/53#issuecomment-829")
	require.Contains(t, requests[0]["body"], "abc1234")
	require.Contains(t, requests[1]["title"], "Suggestion")
	require.Contains(t, requests[1]["title"], "補上空值案例")
	require.Equal(t, "[Low] 補上 ＃53 的回歸測試（PR #53 F5）", requests[2]["title"])
	require.Contains(t, requests[2]["body"], "補上 ＃53 的回歸測試")

	// 即使先前開的單已關閉，重跑時也只補尚未建立的項目。
	existing := `[{"user":{"login":"someone"},"body":"<!-- review-issue pr=53 id=F4 -->"},
		{"user":{"login":"github-actions[bot]"},"body":"<!-- review-issue pr=54 id=F4 -->"},
		{"user":{"login":"github-actions[bot]"},"pull_request":{},"body":"<!-- review-issue pr=53 id=F4 -->"}]`
	for i, key := range []string{
		"<!-- review-issue pr=53 id=F3 -->",
		"<!-- review-issue pr=53 id=F4 -->",
		"<!-- review-issue pr=53 id=F5 -->",
	} {
		require.True(t, strings.HasPrefix(requests[i]["body"], key+"\n"))
		page, err := json.Marshal([]map[string]any{{"user": map[string]string{"login": "github-actions[bot]"}, "body": key + "\r\n已處理", "state": "closed"}})
		require.NoError(t, err)
		existing += string(page)
		require.ElementsMatch(t, requests[i+1:], list(existing))
	}
}

func TestIssueRequestsKeepBareURLsInSummaryAsText(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	item := strings.Replace(finding("F1", "Low", "open")+issueDetails, "a.go", "internal/www.go", 1)
	body := report("pass", "{critical: 0, high: 0, medium: 0, low: 1, suggestion: 0}",
		item+"    summary: 參考 https://www.example.org/a、HTTP://example.org 和 WwW.example.org\n")
	var out bytes.Buffer
	require.NoError(t, issueRequests(trackingComments(t, body), "abc1234", "53", strings.NewReader("[]"), &out))
	var req map[string]string
	require.NoError(t, json.Unmarshal(out.Bytes(), &req))
	const summary = "參考 https：//www．example.org/a、HTTP：//example.org 和 WwW．example.org"
	require.Contains(t, req["title"], summary)
	require.Contains(t, req["body"], summary)
	require.Contains(t, req["body"], "`internal/www.go:1`")
	require.Contains(t, req["body"], "(https://github.com/owner/repo/pull/53#issuecomment-829)")
}

func TestIssueRequestsRequireCurrentPassingReport(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	empty := "{critical: 0, high: 0, medium: 0, low: 0, suggestion: 0}"
	clean := report("pass", empty, finding("F1", "Low", "fixed"), finding("F2", "Suggestion", "invalid"))
	var out bytes.Buffer
	require.NoError(t, issueRequests(trackingComments(t, clean), "abc1234", "53", strings.NewReader("[]"), &out))
	require.Empty(t, out.String())
	low := finding("F1", "Low", "open") + issueDetails + "    summary: 移除重複邏輯\n"
	suggestion := finding("F2", "Suggestion", "open") + issueDetails + "    summary: 補上說明\n"
	for _, body := range []string{
		strings.Replace(clean, "commit=abc1234", "commit=def5678", 1),
		report("needs_changes", zero, finding("F1", "Medium", "open")),
		report("pass", trackingCounts),
		report("pass", trackingCounts, low, strings.Replace(suggestion, "F2", "F1", 1)),
		report("pass", trackingCounts, low, strings.Replace(suggestion, "open", "unknown", 1)),
		report("pass", trackingCounts, low, finding("F2", "Suggestion", "open")+issueDetails),
		report("pass", trackingCounts, low, finding("F2", "Suggestion", "open")+issueDetails+"    summary: # 待填\n"),
		report("pass", trackingCounts, low),
	} {
		require.Error(t, issueRequests(trackingComments(t, body), "abc1234", "53", strings.NewReader("[]"), &out))
		require.Empty(t, out.String())
	}
	for _, existing := range []string{"", "null", "[]["} {
		require.Error(t, issueRequests(trackingComments(t, report("pass", trackingCounts, low, suggestion)), "abc1234", "53", strings.NewReader(existing), &out))
		require.Empty(t, out.String())
	}
}

func TestIssueRequestsValidateAllBeforeWriting(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	low := finding("F1", "Low", "open") + issueDetails + "    summary: 前一筆有效\n"
	second := finding("F2", "Suggestion", "open") + issueDetails
	check := func(item string) error {
		t.Helper()
		body := report("pass", trackingCounts, low, item)
		var out bytes.Buffer
		err := issueRequests(trackingComments(t, body), "abc1234", "53", strings.NewReader("[]"), &out)
		if err != nil {
			require.Empty(t, out.String())
		}
		return err
	}
	require.NoError(t, check(second+"    summary: "+strings.Repeat("字", 80)+"\n"))
	for _, field := range []string{"background", "impact", "recommendation", "verification"} {
		incomplete := strings.Replace(second, field+":", "missing:", 1)
		limit := strings.Repeat("字", 300)
		item := incomplete + "    summary: 長度上限\n    " + field + ": " + limit + "\n"
		var out bytes.Buffer
		require.NoError(t, issueRequests(trackingComments(t, report("pass", trackingCounts, low, item)), "abc1234", "53", strings.NewReader("[]"), &out))
		require.Contains(t, out.String(), limit, field)
		require.Error(t, check(incomplete+"    summary: 漏填欄位\n"), field)
		for _, value := range []string{"null", `"第一行\n第二行"`, strings.Repeat("字", 301)} {
			require.Error(t, check(incomplete+"    summary: 無效欄位\n    "+field+": "+value+"\n"), field)
		}
	}
	require.Error(t, check(strings.Replace(second, "合併完成後會清理分支", "需在本機確認", 1)+"    summary: 公開摘要\n"))
	for _, summary := range []string{"|-", ">", "null", "~", "[a, b]", strings.Repeat("字", 81), `"第一行\n第二行"`} {
		require.Error(t, check(second+"    summary: "+summary+"\n"), summary)
	}
	for _, line := range []string{"null", "0", "-1", "1.5", "1-2"} {
		require.Error(t, check(strings.Replace(second, "line: 1", "line: "+line, 1)+"    summary: 補測試\n"), line)
	}
	for _, file := range []string{`""`, "''", "~", "null", "|-", `"a\nb.go"`} {
		require.Error(t, check(strings.Replace(second, "file: a.go", "file: "+file, 1)+"    summary: 補測試\n"), file)
	}
}

func TestIssueRequestsSeparatePublicAndPrivateDetails(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "owner/repo")
	first := finding("F1", "Low", "open") + "    summary: 修正分支狀態\n" +
		strings.Replace(issueDetails, "查詢分支的實際狀態", "詢問 @owner 並查看 #22 和 https://www.example.com", 1)
	second := finding("F2", "Suggestion", "open") + "    summary: 需在本機確認\n" +
		strings.Replace(issueDetails, "合併完成後會清理分支", "不公開的內容", 1)
	var out bytes.Buffer
	require.NoError(t, issueRequests(trackingComments(t, report("pass", trackingCounts, first, second)), "abc1234", "53", strings.NewReader("[]"), &out))
	dec := json.NewDecoder(&out)
	var public, private map[string]string
	require.NoError(t, dec.Decode(&public))
	require.NoError(t, dec.Decode(&private))
	require.Contains(t, public["body"], "詢問 ＠owner 並查看 ＃22 和 https：//www．example.com")
	require.NotContains(t, public["body"], "不公開的內容")
	require.Contains(t, private["body"], "需在本機確認")
	require.NotContains(t, private["body"], "不公開的內容")
	require.NotContains(t, private["body"], "刪除回傳")
}
