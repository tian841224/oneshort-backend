// 用途：驗證修正前的發現篩選：有 Medium 以上時連同可修的 Low、Suggestion 一起修；
// 只剩 Low 以下就不呼叫模型；模型做不到的項目不送給它。

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// reportText 組出帶 frontmatter 的審查報告；每筆發現寫成「編號|嚴重等級|檔案|狀態」。
func reportText(findings ...string) string {
	var b strings.Builder
	b.WriteString("<!-- claude-pr-review v=1 commit=abc1234 -->\n---\nreview_version: 1\nverdict: needs_changes\nfindings:\n")
	for _, f := range findings {
		parts := strings.Split(f, "|")
		b.WriteString("  - id: " + parts[0] + "\n    severity: " + parts[1] + "\n    file: " + parts[2] + "\n    line: 1\n    status: " + parts[3] + "\n    origin: new\n")
	}
	b.WriteString("---\n\n本文\n")
	return b.String()
}

func ids(targets []finding) []string {
	out := make([]string, 0, len(targets))
	for _, f := range targets {
		out = append(out, f.ID)
	}
	return out
}

func TestSelectTargets(t *testing.T) {
	manyLow := []string{"F1|Medium|internal/a.go|open"}
	for i := 2; i <= 8; i++ {
		manyLow = append(manyLow, "F"+string(rune('0'+i))+"|Low|internal/a.go|open")
	}
	cases := []struct {
		name     string
		findings []string
		want     []string
	}{
		{"Medium 與可修的 Low 一起修", []string{"F8|Medium|internal/party/create.go|open", "F2|Low|internal/party/party.go|open"}, []string{"F8", "F2"}},
		{"Suggestion 也跟著修", []string{"F1|High|internal/a.go|open", "F4|Suggestion|docs/a.md|open"}, []string{"F1", "F4"}},
		{"只剩 Low 與 Suggestion 就不修", []string{"F2|Low|internal/a.go|open", "F4|Suggestion|internal/b.go|open"}, []string{}},
		{"db/queries 與 db/migrations 的 Low 不修", []string{"F1|Medium|internal/a.go|open", "F9|Low|db/queries/party/read.sql|open", "F4|Suggestion|db/migrations/1_a.sql|open"}, []string{"F1"}},
		{"sqlcgen 的 Low 不修", []string{"F1|Medium|internal/a.go|open", "F5|Low|internal/db/sqlcgen/x.go|open"}, []string{"F1"}},
		{"選修最多 5 項，依報告順序", manyLow, []string{"F1", "F2", "F3", "F4", "F5", "F6"}},
		{"不可寫目錄的 Low 不修", []string{"F1|Medium|internal/a.go|open", "F2|Low|.github/workflows/x.yml|open", "F3|Low|scripts/a.go|open"}, []string{"F1"}},
		{"已修正的 Low 不修", []string{"F1|Medium|internal/a.go|open", "F3|Low|internal/a.go|fixed"}, []string{"F1"}},
		{"已修正的 Medium 不算必修", []string{"F1|Medium|internal/a.go|fixed", "F2|Low|internal/a.go|open"}, []string{}},
		{"不可寫目錄的 Medium 仍在清單", []string{"F1|Medium|.github/workflows/x.yml|open"}, []string{"F1"}},
		{"未知嚴重等級視為必修", []string{"F1|Maybe|internal/a.go|open", "F2|Low|internal/a.go|open"}, []string{"F1", "F2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectTargets(reportText(tc.findings...))
			require.NoError(t, err)
			require.Equal(t, tc.want, ids(got))
		})
	}
}

func TestSelectTargetsRejectsMalformedReport(t *testing.T) {
	for name, report := range map[string]string{
		"沒有版本標記":         "---\nfindings:\n  - id: F1\n    severity: Medium\n    file: internal/a.go\n    status: open\n---\n",
		"沒有 frontmatter": "<!-- claude-pr-review v=1 commit=abc1234 -->\n報告：F1 [Medium]\n",
		"空報告":            "",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := selectTargets(report)
			require.Error(t, err)
		})
	}
}

func TestRunSkipsModelWhenOnlyLowFindingsRemain(t *testing.T) {
	root, _ := repo(t, map[string]string{"internal/a.go": "package a\n"})
	report := filepath.Join(t.TempDir(), "report.md")
	require.NoError(t, os.WriteFile(report, []byte(reportText("F2|Low|internal/a.go|open", "F4|Suggestion|internal/a.go|open")), 0o600))
	server, api := startAPI(t, step{text: "不該被呼叫"})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Empty(t, res.Changed)
	require.Empty(t, api.requests)
	require.NotEmpty(t, res.Summary)
}

func TestRunSendsOnlySelectedIDsToModel(t *testing.T) {
	root, _ := repo(t, map[string]string{"internal/a.go": "package a\n"})
	report := filepath.Join(t.TempDir(), "report.md")
	text := reportText("F8|Medium|internal/a.go|open", "F2|Low|internal/a.go|open", "F9|Low|db/queries/x.sql|open")
	require.NoError(t, os.WriteFile(report, []byte(text), 0o600))
	server, api := startAPI(t, step{text: "完成"})

	_, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Len(t, api.requests, 1)
	userMessage, _ := api.requests[0]["messages"].([]any)[0].(map[string]any)["content"].(string)
	require.Contains(t, userMessage, "F8")
	require.Contains(t, userMessage, "F2")
	require.NotContains(t, userMessage, "要修的編號：F8、F2、F9")
	require.Contains(t, userMessage, "要修的編號：F8、F2")
}

func TestRunFailsOnMalformedReportWithoutCallingModel(t *testing.T) {
	root, _ := repo(t, map[string]string{"internal/a.go": "package a\n"})
	report := filepath.Join(t.TempDir(), "report.md")
	require.NoError(t, os.WriteFile(report, []byte("沒有版本標記的報告"), 0o600))
	server, api := startAPI(t, step{text: "不該被呼叫"})

	_, err := runFix(t, server.URL, root, report)

	require.Error(t, err)
	require.Empty(t, api.requests)
}

func TestRunRejectsInvalidFindingIDsBeforeSelectingTargets(t *testing.T) {
	for name, findings := range map[string][]string{
		"空白":   {"|Medium|internal/a.go|open"},
		"非正整數": {"F0|High|internal/a.go|open"},
		"前導零":  {"F01|Medium|internal/a.go|open"},
		"只有選修": {"1|Low|internal/a.go|open"},
		"混合":   {"F1|High|internal/a.go|open", "F2 F3|Low|internal/b.go|open"},
		"重複":   {"F1|High|internal/a.go|open", "F1|Low|internal/b.go|fixed"},
	} {
		t.Run(name, func(t *testing.T) {
			root, report := repo(t, nil)
			require.NoError(t, os.WriteFile(report, []byte(reportText(findings...)), 0o600))
			server, api := startAPI(t)

			_, err := runFix(t, server.URL, root, report)
			require.ErrorContains(t, err, "問題編號")
			require.Empty(t, api.requests)
		})
	}
}
