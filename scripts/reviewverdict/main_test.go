// 用途：驗證從 Claude 審查報告讀出 verdict 與審查 commit 的規則；任何不確定的情況都必須回報 unknown，不能被當成 pass。

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const marker = "<!-- claude-pr-review v=2 commit=abc1234 -->\n"

func report(verdict, counts string, findings ...string) string {
	var b strings.Builder
	b.WriteString(marker)
	b.WriteString("---\nreview_version: 2\nreviewed_commit: abc1234\nverdict: " + verdict + "\n")
	b.WriteString("counts: " + counts + "\nfindings:\n")
	for _, f := range findings {
		b.WriteString(f)
	}
	b.WriteString("---\n報告本文\n")
	return b.String()
}

func finding(id, severity, status string) string {
	return "  - id: " + id + "\n    severity: " + severity + "\n    file: a.go\n    line: 1\n    status: " + status + "\n"
}

const zero = "{critical: 0, high: 0, medium: 0, low: 1, suggestion: 2}"

func TestParse(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		verdict string
		commit  string
	}{
		{"沒有 open 的 Critical、High、Medium 才是 pass", report("pass", zero, finding("F1", "Low", "open"), finding("F2", "High", "fixed")), "pass", "abc1234"},
		{"沒有任何發現", report("pass", zero), "pass", "abc1234"},
		{"needs_changes", report("needs_changes", "{critical: 0, high: 1, medium: 0, low: 0, suggestion: 0}", finding("F1", "High", "open")), "needs_changes", "abc1234"},
		{"verdict 是 pass 但 counts 有 High", report("pass", "{critical: 0, high: 1, medium: 0, low: 0, suggestion: 0}"), "unknown", "abc1234"},
		{"verdict 是 pass 但有 open 的 Medium 發現", report("pass", zero, finding("F1", "Medium", "open")), "unknown", "abc1234"},
		{"severity 是未知值且 open（counts 填 0）不能 pass", report("pass", zero, finding("F1", "Severe", "open")), "unknown", "abc1234"},
		{"severity 照抄範本的整串選項不能 pass", report("pass", zero, finding("F1", "Critical｜High｜Medium｜Low｜Suggestion", "open")), "unknown", "abc1234"},
		{"沒有 severity 的 open 項目不能 pass", report("pass", zero, "  - id: F1\n    file: a.go\n    line: 1\n    status: open\n"), "unknown", "abc1234"},
		{"severity 是 Low 或 Suggestion 的 open 項目不擋 pass", report("pass", zero, finding("F1", "Low", "open"), finding("F2", "suggestion", "open")), "pass", "abc1234"},
		{"未知 severity 但已 fixed 不擋 pass", report("pass", zero, finding("F1", "Severe", "fixed")), "pass", "abc1234"},
		{"status 大小寫不符的 High 仍算 open", report("pass", zero, finding("F1", "High", "Open")), "unknown", "abc1234"},
		{"status 不是已知值的 Medium 仍算 open", report("pass", zero, finding("F1", "Medium", "wontfix")), "unknown", "abc1234"},
		{"沒有 status 的 High 仍算 open", report("pass", zero, "  - id: F1\n    severity: High\n    file: a.go\n    line: 1\n"), "unknown", "abc1234"},
		{"invalid 的發現不擋 pass", report("pass", zero, finding("F1", "Critical", "invalid")), "pass", "abc1234"},
		{"verdict 大小寫不符", report("PASS", zero), "unknown", "abc1234"},
		{"verdict 不是已知值", report("looks good", zero), "unknown", "abc1234"},
		{"缺少 counts", strings.Replace(report("pass", zero), "counts: "+zero+"\n", "", 1), "unknown", "abc1234"},
		{"counts 不是數字", report("pass", "{critical: x, high: 0, medium: 0, low: 0, suggestion: 0}"), "unknown", "abc1234"},
		{"沒有版本標記", strings.TrimPrefix(report("pass", zero), marker), "unknown", ""},
		{"commit 不合法", strings.Replace(report("pass", zero), "commit=abc1234", "commit=;rm", 1), "unknown", ""},
		{"沒有 frontmatter", marker + "沒有可審查的差異。\n", "unknown", "abc1234"},
		{"回覆被截斷", report("pass", zero) + "\n> 回覆超過長度上限，內容不完整。\n", "unknown", "abc1234"},
		{"報告結尾的行內提到截斷註記文字（不是獨立一行）不影響判斷", report("pass", zero) + "本文提到「> 回覆超過長度上限，內容不完整。」這段註記文字。\n", "pass", "abc1234"},
		{"報告中段引用截斷註記（其後超過 6 個非空行）不影響判斷", strings.Replace(report("pass", zero), "---\n報告本文\n", "---\n報告本文\n"+"\n> 回覆超過長度上限，內容不完整。\n"+strings.Repeat("後續的一行\n", 7), 1), "pass", "abc1234"},
		{"截斷註記後面接著頁尾仍判為 unknown", report("pass", zero) + "\n> 回覆超過長度上限，內容不完整。\n\n---\n模型：m｜effort：high\n", "unknown", "abc1234"},
		{"本文裡的 verdict 不算，只看 frontmatter", report("needs_changes", zero) + "verdict: pass\n", "needs_changes", "abc1234"},
		{"空內容", "", "unknown", ""},
		{"CRLF 換行的報告", strings.ReplaceAll(report("pass", zero), "\n", "\r\n"), "pass", "abc1234"},
		{"重複的 verdict", strings.Replace(report("needs_changes", zero), "verdict: needs_changes\n", "verdict: needs_changes\nverdict: pass\n", 1), "unknown", "abc1234"},
		{"重複的 counts", strings.Replace(report("pass", zero), "counts: "+zero+"\n", "counts: "+zero+"\ncounts: "+zero+"\n", 1), "unknown", "abc1234"},
		{"counts 重複的 key（後者不能覆蓋前者）", report("pass", "{critical: 5, critical: 0, high: 0, medium: 0, low: 0, suggestion: 0}"), "unknown", "abc1234"},
		{"counts 缺少 high", report("pass", "{critical: 0, medium: 0, low: 0, suggestion: 0}"), "unknown", "abc1234"},
		{"counts 後面的行尾註解不影響判斷", report("pass", zero+"   # 只計 open"), "pass", "abc1234"},
		{"verdict 後面的行尾註解不影響判斷", strings.Replace(report("pass", zero), "verdict: pass", "verdict: pass   # 沒有 open 的 Critical、High、Medium", 1), "pass", "abc1234"},
		{"status 後面的行尾註解不影響 open 判斷", report("pass", zero, strings.Replace(finding("F1", "High", "open"), "status: open", "status: open   # V1 一律 open", 1)), "unknown", "abc1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parse(tc.text)
			require.Equal(t, tc.verdict, got.Verdict)
			require.Equal(t, tc.commit, got.Commit)
		})
	}
}

type comment struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body string `json:"body"`
}

func botComment(body string) comment {
	c := comment{Body: body}
	c.User.Login = "github-actions[bot]"
	return c
}

func userComment(login, body string) comment {
	c := comment{Body: body}
	c.User.Login = login
	return c
}

// pages 把每一頁留言編成 JSON 陣列後串接，與 gh api --paginate 的輸出一致。
func pages(t *testing.T, pages ...[]comment) []byte {
	t.Helper()
	var out []byte
	for _, p := range pages {
		raw, err := json.Marshal(p)
		require.NoError(t, err)
		out = append(out, raw...)
		out = append(out, '\n')
	}
	return out
}

func TestDecide(t *testing.T) {
	pass := report("pass", zero)
	needs := report("needs_changes", "{critical: 0, high: 1, medium: 0, low: 0, suggestion: 0}", finding("F1", "High", "open"))
	cases := []struct {
		name     string
		comments []byte
		head     string
		verdict  string
	}{
		{"bot 最新報告通過且審查的就是 head", pages(t, []comment{userComment("someone", "討論"), botComment(pass)}), "abc1234", "pass"},
		{"head 是較長的完整 SHA 也要完全相同才算", pages(t, []comment{botComment(pass)}), "abc1234fffffffffffffffffffffffffffffffff", "unknown"},
		{"審查的 commit 不是目前的 head", pages(t, []comment{botComment(pass)}), "def5678", "unknown"},
		{"他人冒充的通過報告不採用，沿用 bot 的報告", pages(t, []comment{botComment(needs), userComment("attacker", pass)}), "abc1234", "needs_changes"},
		{"只有他人留下的報告", pages(t, []comment{userComment("attacker", pass)}), "abc1234", "unknown"},
		{"沒有任何留言", pages(t, []comment{}), "abc1234", "unknown"},
		{"bot 的其他留言沒有版本標記，不算報告", pages(t, []comment{botComment(pass), botComment("部署完成")}), "abc1234", "pass"},
		{"以 bot 最後一則報告為準：先 pass 後 needs_changes", pages(t, []comment{botComment(pass), botComment(needs)}), "abc1234", "needs_changes"},
		{"以 bot 最後一則報告為準：先 needs_changes 後 pass", pages(t, []comment{botComment(needs), botComment(pass)}), "abc1234", "pass"},
		{"跨頁：最後一頁的報告為準", pages(t, []comment{botComment(pass)}, []comment{botComment(needs)}), "abc1234", "needs_changes"},
		{"帳號名稱要完全相同", pages(t, []comment{userComment("github-actions", pass), userComment("github-actions[bot] ", pass)}), "abc1234", "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decide(tc.comments, tc.head)
			require.NoError(t, err)
			require.Equal(t, tc.verdict, got.Verdict)
		})
	}
}

func TestDecideRejectsMalformedInput(t *testing.T) {
	_, err := decide([]byte(`{not json`), "abc1234")
	require.Error(t, err)

	for _, head := range []string{"", "ABC1234", "abc", "abc1234;rm"} {
		_, err := decide(pages(t, []comment{botComment(report("pass", zero))}), head)
		require.Error(t, err, head)
	}
}

func TestRunReportsMissingOrInvalidReview(t *testing.T) {
	for _, tc := range []struct{ body, reason string }{
		{"沒有審查報告", "missing"},
		{marker + "缺少判定欄位", "invalid"},
	} {
		path := filepath.Join(t.TempDir(), "comments.json")
		require.NoError(t, os.WriteFile(path, pages(t, []comment{botComment(tc.body)}), 0o600))
		var out bytes.Buffer
		require.NoError(t, run(path, "abc1234", &out))
		require.Equal(t, "verdict=unknown\nrepeat=false\nreason="+tc.reason+"\n", out.String())
	}
}

func TestRunPrintsGithubOutputLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "comments.json")
	require.NoError(t, os.WriteFile(path, pages(t, []comment{botComment(report("pass", zero))}), 0o600))

	var out bytes.Buffer
	require.NoError(t, run(path, "abc1234", &out))
	require.Equal(t, "verdict=pass\nrepeat=false\n", out.String())
}

// commitFor 回傳指定版本報告審查的 commit：每個版本各自不同，最新一版當作目前的 head。
func commitFor(version int) string { return fmt.Sprintf("c%06d", version) }

// reportAt 產生版本標記與指定發現的報告，並指定它審查的 commit。
func reportAt(version int, commit, verdict string, findings ...string) string {
	r := report(verdict, "{critical: 0, high: 1, medium: 0, low: 0, suggestion: 0}", findings...)
	r = strings.Replace(r, "v=2 commit=abc1234", fmt.Sprintf("v=%d commit=%s", version, commit), 1)
	return strings.Replace(r, "reviewed_commit: abc1234", "reviewed_commit: "+commit, 1)
}

// reportOf 產生每個版本都審查不同 commit 的報告。
func reportOf(version int, verdict string, findings ...string) string {
	return reportAt(version, commitFor(version), verdict, findings...)
}

func findingOn(id, severity, status, file string) string {
	return "  - id: " + id + "\n    severity: " + severity + "\n    file: " + file + "\n    line: 1\n    status: " + status + "\n"
}

func TestDecideRepeatedProblem(t *testing.T) {
	same := func(v int) string {
		return reportOf(v, "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))
	}
	cases := []struct {
		name     string
		comments [][]comment
		head     string
		repeat   bool
	}{
		{"連續四份報告都有同一個 open 的 High（修正三次仍未解決）", [][]comment{{botComment(same(1)), botComment(same(2)), botComment(same(3)), botComment(same(4))}}, commitFor(4), true},
		{"只有三份報告（只修正過兩次）", [][]comment{{botComment(same(1)), botComment(same(2)), botComment(same(3))}}, commitFor(3), false},
		{"最新一份已修好", [][]comment{{botComment(same(1)), botComment(same(2)), botComment(same(3)), botComment(reportOf(4, "pass", findingOn("F1", "High", "fixed", "internal/a.go")))}}, commitFor(4), false},
		{"中間一份沒有這個問題", [][]comment{{botComment(same(1)), botComment(reportOf(2, "pass")), botComment(same(3)), botComment(same(4))}}, commitFor(4), false},
		{"編號不同代表不是同一個問題", [][]comment{{botComment(same(1)), botComment(reportOf(2, "needs_changes", findingOn("F2", "High", "open", "internal/a.go"))), botComment(same(3)), botComment(same(4))}}, commitFor(4), false},
		{"檔案不同代表不是同一個問題", [][]comment{{botComment(same(1)), botComment(same(2)), botComment(same(3)), botComment(reportOf(4, "needs_changes", findingOn("F1", "High", "open", "internal/b.go")))}}, commitFor(4), false},
		{"只看最後四份：更早的不算", [][]comment{{botComment(same(1)), botComment(reportOf(2, "pass")), botComment(same(3)), botComment(same(4)), botComment(same(5)), botComment(same(6))}}, commitFor(6), true},
		{"Low 與 Suggestion 不算", [][]comment{{
			botComment(reportOf(1, "pass", findingOn("F1", "Low", "open", "a.go"))),
			botComment(reportOf(2, "pass", findingOn("F1", "Low", "open", "a.go"))),
			botComment(reportOf(3, "pass", findingOn("F1", "Low", "open", "a.go"))),
			botComment(reportOf(4, "pass", findingOn("F1", "Low", "open", "a.go"))),
		}}, commitFor(4), false},
		{"他人留言冒充的報告不算", [][]comment{{botComment(same(1)), userComment("attacker", same(2)), botComment(same(3)), botComment(same(4))}}, commitFor(4), false},
		{"跨頁也算連續", [][]comment{{botComment(same(1))}, {botComment(same(2))}, {botComment(same(3))}, {botComment(same(4))}}, commitFor(4), true},
		{"四份之中有兩個問題，只要有一個重複就算", [][]comment{{
			botComment(reportOf(1, "needs_changes", findingOn("F1", "High", "open", "a.go"), findingOn("F2", "Medium", "open", "b.go"))),
			botComment(reportOf(2, "needs_changes", findingOn("F1", "High", "fixed", "a.go"), findingOn("F2", "Medium", "open", "b.go"))),
			botComment(reportOf(3, "needs_changes", findingOn("F3", "High", "open", "a.go"), findingOn("F2", "Medium", "open", "b.go"))),
			botComment(reportOf(4, "needs_changes", findingOn("F3", "High", "open", "a.go"), findingOn("F2", "Medium", "open", "b.go"))),
		}}, commitFor(4), true},
		{"同一個 commit 重跑多留的報告只算一次：四份報告只有三個 commit", [][]comment{{
			botComment(reportAt(1, commitFor(1), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(2, commitFor(2), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(3, commitFor(3), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(4, commitFor(3), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
		}}, commitFor(3), false},
		{"同一個 commit 重跑後仍有四個不同 commit 才算", [][]comment{{
			botComment(reportAt(1, commitFor(1), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(2, commitFor(2), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(3, commitFor(2), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(4, commitFor(3), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(5, commitFor(4), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
		}}, commitFor(4), true},
		{"重跑的報告以最後一份為準：重跑時問題已修好就不算", [][]comment{{
			botComment(reportAt(1, commitFor(1), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(2, commitFor(2), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(3, commitFor(3), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(4, commitFor(4), "needs_changes", findingOn("F1", "High", "open", "internal/a.go"))),
			botComment(reportAt(5, commitFor(4), "pass", findingOn("F1", "High", "fixed", "internal/a.go"))),
		}}, commitFor(4), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decide(pages(t, tc.comments...), tc.head)
			require.NoError(t, err)
			require.Equal(t, tc.repeat, got.Repeat)
		})
	}

	t.Run("審查的 commit 不是目前 head 時不判定為重複", func(t *testing.T) {
		got, err := decide(pages(t, []comment{botComment(same(1)), botComment(same(2)), botComment(same(3)), botComment(same(4))}), "def5678")
		require.NoError(t, err)
		require.False(t, got.Repeat)
	})
}

func TestRunReportsErrorForUnreadableFile(t *testing.T) {
	var out bytes.Buffer
	require.Error(t, run(filepath.Join(t.TempDir(), "none.json"), "abc1234", &out))
	require.Empty(t, out.String())
}
