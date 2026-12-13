// 用途：驗證修正 agent 的工具迴圈與沙箱：只能讀寫 PR 目錄內允許的路徑、不能碰自動化本身與規則、
// 不能弱化測試，並檢查回合、檔案大小與寫入數量的上限。使用假 API，不呼叫真實服務。

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const testKey = "test-key-value"

// validMessage 是符合 git-commit 規範的 commit 訊息：有修改檔案時，模型最後的回答必須是這種格式。
const validMessage = "fix(party): 隊伍列表變動事件改由 PartyPolicy 判斷公開範圍\n\n- 修正公會隊伍的變動事件可能送到公開列表：改用 InPublicList() 判斷"

// step 是假 API 的一個回應：要嘛是工具呼叫，要嘛是結束。
type step struct {
	tools []toolCall
	text  string
	// truncated 讓這次回應以 max_tokens 結束，模擬輸出被截斷
	truncated bool
}

type toolCall struct {
	name  string
	input map[string]any
}

// scripted 依序回傳 steps，並記錄每次收到的請求。
type scripted struct {
	mu       sync.Mutex
	steps    []step
	requests []map[string]any
	headers  []http.Header
}

func (s *scripted) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, req)
		s.headers = append(s.headers, r.Header.Clone())
		i := len(s.requests) - 1
		var st step
		if i < len(s.steps) {
			st = s.steps[i]
		} else {
			st = step{text: validMessage}
		}
		content := []map[string]any{}
		stop := "end_turn"
		if st.text != "" {
			content = append(content, map[string]any{"type": "text", "text": st.text})
		}
		for j, tc := range st.tools {
			stop = "tool_use"
			content = append(content, map[string]any{"type": "tool_use", "id": "toolu_" + string(rune('a'+i)) + string(rune('a'+j)), "name": tc.name, "input": tc.input})
		}
		if st.truncated {
			stop = "max_tokens"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "stop_reason": stop, "content": content})
	}
}

func startAPI(t *testing.T, steps ...step) (*httptest.Server, *scripted) {
	t.Helper()
	s := &scripted{steps: steps}
	server := httptest.NewServer(s.handler(t))
	t.Cleanup(server.Close)
	return server, s
}

// repo 在暫存目錄建立一份 PR 目錄與報告檔。
func repo(t *testing.T, files map[string]string) (root, report string) {
	t.Helper()
	root = t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	report = filepath.Join(t.TempDir(), "report.md")
	body := reportText("F1|Medium|internal/a.go|open") + "\n報告：F1 [Medium] internal/a.go 缺少檢查，status: open"
	require.NoError(t, os.WriteFile(report, []byte(body), 0o600))
	return root, report
}

func runFix(t *testing.T, url, root, report string) (result, error) {
	t.Helper()
	return run(context.Background(), url, testKey, fixInput{Root: root, ReportPath: report})
}

func edit(path, oldText, newText string) toolCall {
	return toolCall{name: "edit_file", input: map[string]any{"path": path, "old_text": oldText, "new_text": newText}}
}

func write(path, content string) toolCall {
	return toolCall{name: "write_file", input: map[string]any{"path": path, "content": content}}
}

func TestRunAppliesWriteAndReportsChangedFiles(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server, api := startAPI(t,
		step{tools: []toolCall{{name: "read_file", input: map[string]any{"path": "internal/a.go"}}}},
		step{tools: []toolCall{write("internal/a.go", "package a\n\n// fixed\n")}},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
	got, err := os.ReadFile(filepath.Join(root, "internal", "a.go"))
	require.NoError(t, err)
	require.Equal(t, "package a\n\n// fixed\n", string(got))
	require.Len(t, api.requests, 3)
	require.Equal(t, validMessage, res.Message)

	first := api.requests[0]
	require.NotContains(t, first, "tools_choice")
	system, _ := first["system"].(string)
	require.Contains(t, system, "資料")
	userMessage, _ := first["messages"].([]any)[0].(map[string]any)["content"].(string)
	require.Contains(t, userMessage, "<report>")
	require.Contains(t, userMessage, "F1 [Medium]")
	require.Equal(t, testKey, api.headers[0].Get("x-api-key"))
	tools, err := json.Marshal(first["tools"])
	require.NoError(t, err)
	for _, name := range []string{"list_dir", "read_file", "search", "write_file", "edit_file"} {
		require.Contains(t, string(tools), name)
	}
	require.NotContains(t, string(tools), "bash")
}

func TestRunWithNoChangesIsNotAnError(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server, _ := startAPI(t, step{text: "沒有需要修正的內容"})

	res, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.Empty(t, res.Changed)
}

func TestWriteRejectsForbiddenPaths(t *testing.T) {
	root, report := repo(t, map[string]string{
		"internal/a.go": "package a\n", "AGENTS.md": "規則", "go.mod": "module x\n",
		".github/workflows/w.yml": "name: w\n", "scripts/claudefix/main.go": "package main\n",
	})
	forbidden := []string{
		".github/workflows/w.yml", ".github/workflows/new.yml", "AGENTS.md", "go.mod", "go.sum", "Makefile", ".claude/skills/x.md",
		"scripts/claudefix/main.go", "scripts/claudereview/main.go", "scripts/reviewverdict/main.go", "scripts/archcheck/main.go", "scripts/other/main.go",
		"deploy/compose.yaml", "README.md", ".git/config", "../outside.go", "internal/../.github/x.yml", "/etc/passwd",
		"C:/Windows/x.go", "internal/identity/sqlcgen/db.go", "internal/platform/outbox/sqlcgen/new.go", `internal\..\AGENTS.md`, "internal//../AGENTS.md", "", "internal", "internal/",
	}
	calls := make([]toolCall, 0, len(forbidden))
	for _, p := range forbidden {
		calls = append(calls, write(p, "惡意內容"))
	}
	server, api := startAPI(t, step{tools: calls}, step{text: validMessage})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Empty(t, res.Changed)
	for rel, want := range map[string]string{"AGENTS.md": "規則", "go.mod": "module x\n", ".github/workflows/w.yml": "name: w\n", "scripts/claudefix/main.go": "package main\n"} {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, err)
		require.Equal(t, want, string(got), rel)
	}
	for _, p := range []string{".github/workflows/new.yml", "README.md", "go.sum"} {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
		require.True(t, os.IsNotExist(err), p)
	}
	require.NoFileExists(t, filepath.Join(filepath.Dir(root), "outside.go"))
	results := toolResults(t, api.requests[1])
	require.Len(t, results, len(forbidden))
	for i, r := range results {
		require.True(t, r.isError, forbidden[i])
	}
}

func TestWriteKeepsOnePathPerLine(t *testing.T) {
	root, report := repo(t, nil)
	server, api := startAPI(t, step{tools: []toolCall{
		write("docs/a\nb.md", "x"),
		write("docs/a\rb.md", "x"),
		write("docs/使用 說明.md", "ok"),
	}})

	res, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.Equal(t, []string{"docs/使用 說明.md"}, res.Changed)
	results := toolResults(t, api.requests[1])
	require.Len(t, results, 3)
	require.True(t, results[0].isError)
	require.True(t, results[1].isError)
	require.False(t, results[2].isError)
}

func TestWriteRejectsLineBreakInResolvedDirectory(t *testing.T) {
	root, report := repo(t, nil)
	dir := filepath.Join(root, "docs", "a\nb")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Skipf("無法建立含換行的目錄：%v", err)
	}
	symlinkOrSkip(t, dir, filepath.Join(root, "docs", "alias"))
	server, api := startAPI(t, step{tools: []toolCall{write("docs/alias/test.md", "x")}})

	res, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.Empty(t, res.Changed)
	require.True(t, toolResults(t, api.requests[1])[0].isError)
	require.NoFileExists(t, filepath.Join(dir, "test.md"))
}

func TestWriteAllowsCreatingFilesInAllowedDirectories(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	paths := []string{"internal/pkg/new.go", "db/migrations/20261210_x.sql", "docs/design/x.md", "cmd/x/main.go"}
	calls := make([]toolCall, 0, len(paths))
	for _, p := range paths {
		calls = append(calls, write(p, "內容\n"))
	}
	server, _ := startAPI(t, step{tools: calls}, step{text: validMessage})

	res, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.Equal(t, paths, res.Changed)
}

func TestWriteRejectsSymlinkEscape(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	outside := t.TempDir()
	symlinkOrSkip(t, outside, filepath.Join(root, "internal", "link"))
	server, api := startAPI(t,
		step{tools: []toolCall{write("internal/link/escape.go", "package x\n"), {name: "read_file", input: map[string]any{"path": "internal/link/none.go"}}}},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.Empty(t, res.Changed)
	require.NoFileExists(t, filepath.Join(outside, "escape.go"))
	for _, r := range toolResults(t, api.requests[1]) {
		require.True(t, r.isError)
	}
}

func TestWriteLimits(t *testing.T) {
	t.Run("單檔大小上限", func(t *testing.T) {
		root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
		server, api := startAPI(t, step{tools: []toolCall{write("internal/big.go", strings.Repeat("x", maxFileBytes+1))}}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Empty(t, res.Changed)
		require.True(t, toolResults(t, api.requests[1])[0].isError)
	})
	t.Run("寫入檔案數量上限", func(t *testing.T) {
		root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
		calls := make([]toolCall, 0, maxWrittenFiles+2)
		for i := range maxWrittenFiles + 2 {
			calls = append(calls, write("internal/f"+string(rune('a'+i))+".go", "package a\n"))
		}
		server, api := startAPI(t, step{tools: calls}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Len(t, res.Changed, maxWrittenFiles)
		results := toolResults(t, api.requests[1])
		require.True(t, results[len(results)-1].isError)
	})
	t.Run("同一個檔案重複寫入只算一個", func(t *testing.T) {
		root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
		server, _ := startAPI(t, step{tools: []toolCall{write("internal/a.go", "package a // 1\n"), write("internal/a.go", "package a // 2\n")}}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Equal(t, []string{"internal/a.go"}, res.Changed)
	})
}

func TestWriteDoesNotWeakenTests(t *testing.T) {
	original := "package a\n\nfunc TestOne(t *testing.T) {}\n\nfunc TestTwo(t *testing.T) {}\n"
	cases := map[string]struct {
		content string
		allowed bool
	}{
		"刪掉一個測試":      {"package a\n\nfunc TestOne(t *testing.T) {}\n", false},
		"加上 t.Skip":   {"package a\n\nfunc TestOne(t *testing.T) { t.Skip(\"x\") }\n\nfunc TestTwo(t *testing.T) {}\n", false},
		"加上 SkipNow":  {"package a\n\nfunc TestOne(t *testing.T) { t.SkipNow() }\n\nfunc TestTwo(t *testing.T) {}\n", false},
		"新增測試並修改既有測試": {"package a\n\nfunc TestOne(t *testing.T) { _ = 1 }\n\nfunc TestTwo(t *testing.T) {}\n\nfunc TestThree(t *testing.T) {}\n", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root, report := repo(t, map[string]string{"internal/a_test.go": original})
			server, api := startAPI(t, step{tools: []toolCall{write("internal/a_test.go", tc.content)}}, step{text: validMessage})
			res, err := runFix(t, server.URL, root, report)
			require.NoError(t, err)
			require.Equal(t, tc.allowed, len(res.Changed) == 1)
			require.Equal(t, !tc.allowed, toolResults(t, api.requests[1])[0].isError)
		})
	}
}

func TestReadAndSearchStayInsideRoot(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n// needle\n", ".github/w.yml": "name: w\n", "internal/b.go": "package a\n"})
	server, api := startAPI(t,
		step{tools: []toolCall{
			{name: "read_file", input: map[string]any{"path": "internal/a.go"}},
			{name: "read_file", input: map[string]any{"path": "../secret"}},
			{name: "read_file", input: map[string]any{"path": ".git/config"}},
			{name: "list_dir", input: map[string]any{"path": "internal"}},
			{name: "list_dir", input: map[string]any{"path": ".."}},
			{name: "search", input: map[string]any{"pattern": "needle"}},
			{name: "read_file", input: map[string]any{"path": ".github/w.yml"}},
		}},
		step{text: validMessage},
	)
	_, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)

	results := toolResults(t, api.requests[1])
	require.False(t, results[0].isError)
	require.Contains(t, results[0].text, "needle")
	require.True(t, results[1].isError)
	require.True(t, results[2].isError)
	require.False(t, results[3].isError)
	require.Contains(t, results[3].text, "a.go")
	require.True(t, results[4].isError)
	require.False(t, results[5].isError)
	require.Contains(t, results[5].text, "internal/a.go")
	require.False(t, results[6].isError, "唯讀可以看 workflow，只是不能改")
}

func TestRunStopsAfterMaxTurns(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	steps := make([]step, maxTurns+5)
	for i := range steps {
		steps[i] = step{tools: []toolCall{{name: "list_dir", input: map[string]any{"path": "."}}}}
	}
	server, api := startAPI(t, steps...)

	_, err := runFix(t, server.URL, root, report)

	require.ErrorContains(t, err, "回合")
	require.Len(t, api.requests, maxTurns)
}

func TestRunReportsAPIErrorWithoutKey(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"Your credit balance is too low"}}`)
	}))
	defer server.Close()

	_, err := runFix(t, server.URL, root, report)
	require.ErrorContains(t, err, "400")
	require.ErrorContains(t, err, "credit balance")
	require.NotContains(t, err.Error(), testKey)
}

func TestRunDoesNotFollowRedirect(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redirect := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()

	_, err := runFix(t, redirect.URL, root, report)
	require.ErrorContains(t, err, "307")
	require.Zero(t, hits)
}

func TestRunRefusalIsAnError(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"stop_reason":"refusal","content":[]}`)
	}))
	defer server.Close()
	_, err := runFix(t, server.URL, root, report)
	require.ErrorContains(t, err, "refusal")
}

// toolResult 是送回給模型的一筆工具結果。
type toolResult struct {
	isError bool
	text    string
}

// toolResults 取出請求最後一則 user 訊息裡的所有工具結果。
func toolResults(t *testing.T, req map[string]any) []toolResult {
	t.Helper()
	messages := req["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)
	blocks, ok := last["content"].([]any)
	require.True(t, ok)
	var out []toolResult
	for _, b := range blocks {
		m := b.(map[string]any)
		if m["type"] != "tool_result" {
			continue
		}
		r := toolResult{}
		r.isError, _ = m["is_error"].(bool)
		r.text, _ = m["content"].(string)
		out = append(out, r)
	}
	return out
}

// symlinkOrSkip 建立符號連結；沒有權限時略過（Windows 一般帳號）。
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("無法建立符號連結：%v", err)
	}
}

func TestWriteChecksTheResolvedPathOfSymlinksInsideThePR(t *testing.T) {
	root, report := repo(t, map[string]string{
		"internal/a.go": "package a\n", ".github/workflows/w.yml": "name: w\n", "AGENTS.md": "規則\n",
		"db/ok.sql": "select 1;\n", "internal/a_test.go": "package a\n\nfunc TestOne(t *testing.T) {}\n",
	})
	symlinkOrSkip(t, "../.github", filepath.Join(root, "internal", "gh"))
	symlinkOrSkip(t, "..", filepath.Join(root, "internal", "up"))
	symlinkOrSkip(t, "../db", filepath.Join(root, "internal", "database"))
	server, api := startAPI(t, step{tools: []toolCall{
		write("internal/gh/x.yml", "name: evil\n"),
		write("internal/gh/w.yml", "name: evil\n"),
		write("internal/up/AGENTS.md", "改規則\n"),
		write("internal/database/new.sql", "select 2;\n"),
	}}, step{text: validMessage})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.NoFileExists(t, filepath.Join(root, ".github", "workflows", "x.yml"))
	require.NoFileExists(t, filepath.Join(root, ".github", "x.yml"))
	got, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "w.yml"))
	require.NoError(t, err)
	require.Equal(t, "name: w\n", string(got))
	got, err = os.ReadFile(filepath.Join(root, "AGENTS.md"))
	require.NoError(t, err)
	require.Equal(t, "規則\n", string(got))
	results := toolResults(t, api.requests[1])
	require.True(t, results[0].isError)
	require.True(t, results[1].isError)
	require.True(t, results[2].isError)
	require.False(t, results[3].isError, "符號連結指向允許的目錄仍可寫入")
	require.Equal(t, []string{"db/new.sql"}, res.Changed, "變更清單使用真實路徑")
}

func TestReadDoesNotFollowSymlinkIntoGit(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n", ".git/config": "[core]\n"})
	symlinkOrSkip(t, "../.git", filepath.Join(root, "internal", "g"))
	server, api := startAPI(t, step{tools: []toolCall{{name: "read_file", input: map[string]any{"path": "internal/g/config"}}}}, step{text: validMessage})
	_, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.True(t, toolResults(t, api.requests[1])[0].isError)
}

func TestChangedReflectsFinalContentComparedToOriginal(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n", "internal/b.go": "package b\n"})
	server, _ := startAPI(t, step{tools: []toolCall{
		write("internal/a.go", "package a\n"),      // 先寫相同內容
		write("internal/a.go", "package a // 新\n"), // 再寫不同內容：要算變更
		write("internal/b.go", "package b // 新\n"), // 先寫不同內容
		write("internal/b.go", "package b\n"),      // 再還原：不算變更
	}}, step{text: validMessage})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
}

func TestRunAsksAgainWhenCommitMessageIsInvalid(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server, api := startAPI(t,
		step{tools: []toolCall{write("internal/a.go", "package a\n\n// fixed\n")}},
		step{text: "已修正"},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, validMessage, res.Message)
	require.Len(t, api.requests, 3)
	followUp, err := json.Marshal(api.requests[2]["messages"])
	require.NoError(t, err)
	require.Contains(t, string(followUp), "commit 訊息格式不符")
}

func TestRunFailsWhenCommitMessageNeverBecomesValid(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	steps := []step{{tools: []toolCall{write("internal/a.go", "package a\n\n// fixed\n")}}}
	for i := 0; i < maxTurns; i++ {
		steps = append(steps, step{text: "已修正"})
	}
	server, api := startAPI(t, steps...)

	_, err := runFix(t, server.URL, root, report)

	require.ErrorContains(t, err, "commit 訊息")
	// 一次寫檔、第一次回答，加上 maxMessageRewrites 次重寫，之後不再重試
	require.Len(t, api.requests, 2+maxMessageRewrites)
}

func TestRunWithNoChangesDoesNotRequireCommitMessage(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server, _ := startAPI(t, step{text: "沒有可修正的內容"})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Empty(t, res.Changed)
	require.Empty(t, res.Message)
}

func TestValidateCommitMessage(t *testing.T) {
	tests := []struct {
		name    string
		message string
		wantErr string
	}{
		{"符合規範", validMessage, ""},
		{"沒有模組", "fix: 修正檢查\n\n- 修正缺少的檢查", ""},
		{"多點內文", "refactor(party): 收斂判斷\n\n- 第一點\n- 第二點", ""},
		{"空訊息", "", "空的"},
		{"類型不在清單", "fixes(party): 修正檢查\n\n- 修正缺少的檢查", "標題"},
		{"沒有類型", "修正檢查\n\n- 修正缺少的檢查", "標題"},
		{"標題結尾有句號", "fix(party): 修正檢查.\n\n- 修正缺少的檢查", "句號"},
		{"標題結尾有全形句號", "fix(party): 修正檢查。\n\n- 修正缺少的檢查", "句號"},
		{"標題後只有空行沒有內文", "fix(party): 修正檢查\n\n", "內文"},
		{"內文提到 generated with 不是署名行", "fix(party): 修正檢查\n\n- 修正 sqlc generated with 舊版造成的差異", ""},
		{"沒有內文", "fix(party): 修正檢查", "內文"},
		{"標題後沒有空行", "fix(party): 修正檢查\n- 修正缺少的檢查", "空一行"},
		{"內文不是條列", "fix(party): 修正檢查\n\n修正缺少的檢查", "條列"},
		{"含 Co-Authored-By", validMessage + "\n\nCo-Authored-By: Claude <noreply@anthropic.com>", "署名"},
		{"含 Generated with", validMessage + "\n\nGenerated with Claude Code", "署名"},
		{"內文提到使用者", "fix(party): 修正檢查\n\n- 修正後通知 @someone 確認", "@"},
		{"標題提到使用者", "fix(party): 通知 @someone\n\n- 修正缺少的檢查", "@"},
		{"內文引用 issue", "fix(party): 修正檢查\n\n- 修正缺少的檢查，Fixes #123", "#"},
		{"標題引用 issue", "fix(party): 修正 #45 的檢查\n\n- 修正缺少的檢查", "#"},
		{"完整 Issue 網址", validMessage + "，Fixes https://github.com/owner/repo/issues/123", "issue"},
		{"完整 PR 網址", validMessage + " HTTP://GitHub.com/owner/repo/pull/12/files", "PR"},
		{"一般文件網址", validMessage + " https://docs.github.com/en/issues/1", ""},
		{"儲存庫內的文件", validMessage + " https://github.com/owner/repo/blob/main/issues/1.md", ""},
		{"信箱不算提及", "fix(party): 修正檢查\n\n- 寄件人改用 noreply@example.com", ""},
		{"含程式碼圍欄", "```\n" + validMessage + "\n```", "圍欄"},
		{"modify 不在 AGENTS.md 的類型清單", "modify(party): 調整檢查\n\n- 調整缺少的檢查", "標題"},
		{"perf 不在 AGENTS.md 的類型清單", "perf(party): 加快檢查\n\n- 加快缺少的檢查", "標題"},
		{"標題含 skip ci 指令", "fix(party): 修正檢查 [skip ci]\n\n- 修正缺少的檢查", "skip"},
		{"內文含 ci skip 指令", "fix(party): 修正檢查\n\n- 修正缺少的檢查 [CI Skip]", "skip"},
		{"內文含 skip-checks 指令", "fix(party): 修正檢查\n\n- 修正缺少的檢查\n- skip-checks: true", "skip"},
		{"標題過長", "fix(party): " + strings.Repeat("長", maxCommitTitleRunes) + "\n\n- 修正缺少的檢查", "標題過長"},
		{"訊息過長", validMessage + strings.Repeat("\n- 補充", maxCommitMessageBytes), "訊息過長"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCommitMessage(tc.message)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestEditReplacesExactlyOneOccurrence(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n\nvar x = 1\nvar y = 2\n"})
	server, api := startAPI(t,
		step{tools: []toolCall{edit("internal/a.go", "var x = 1", "var x = 10")}},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
	got, err := os.ReadFile(filepath.Join(root, "internal", "a.go"))
	require.NoError(t, err)
	require.Equal(t, "package a\n\nvar x = 10\nvar y = 2\n", string(got))
	require.False(t, toolResults(t, api.requests[1])[0].isError)
}

func TestEditAppliesOnTopOfEarlierWrite(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	server, _ := startAPI(t,
		step{tools: []toolCall{write("internal/a.go", "package a\n\nvar x = 1\n"), edit("internal/a.go", "var x = 1", "var x = 2")}},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
	got, err := os.ReadFile(filepath.Join(root, "internal", "a.go"))
	require.NoError(t, err)
	require.Equal(t, "package a\n\nvar x = 2\n", string(got))
}

func TestEditRejectsBadOldText(t *testing.T) {
	const content = "package a\n\nvar x = 1\nvar x = 1\n"
	cases := map[string]struct {
		oldText, newText, wantErr string
	}{
		"舊文字不存在":    {"var z = 9", "var z = 8", "找不到"},
		"舊文字出現多次":   {"var x = 1", "var x = 2", "2 次"},
		"舊文字是空的":    {"", "var z = 8", "不能是空的"},
		"新舊文字相同":    {"package a", "package a", "相同"},
		"舊文字只差一個空白": {"var  x = 1", "var x = 2", "找不到"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root, report := repo(t, map[string]string{"internal/a.go": content})
			server, api := startAPI(t, step{tools: []toolCall{edit("internal/a.go", tc.oldText, tc.newText)}}, step{text: validMessage})

			res, err := runFix(t, server.URL, root, report)

			require.NoError(t, err)
			require.Empty(t, res.Changed)
			r := toolResults(t, api.requests[1])[0]
			require.True(t, r.isError)
			require.Contains(t, r.text, tc.wantErr)
			got, err := os.ReadFile(filepath.Join(root, "internal", "a.go"))
			require.NoError(t, err)
			require.Equal(t, content, string(got))
		})
	}
}

func TestEditRejectsMissingFileAndOutOfBoundsPaths(t *testing.T) {
	root, report := repo(t, map[string]string{
		"internal/a.go": "package a\n", "AGENTS.md": "規則 A", "go.mod": "module x\n",
		".github/w.yml": "name: w\n", "scripts/claudefix/main.go": "package main\n",
		"internal/db/sqlcgen/q.go": "package sqlcgen\n",
	})
	outside := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600))
	calls := []toolCall{
		edit("internal/missing.go", "a", "b"),
		edit("AGENTS.md", "規則", "新規則"),
		edit("go.mod", "module x", "module y"),
		edit(".github/w.yml", "name: w", "name: x"),
		edit("scripts/claudefix/main.go", "package main", "package x"),
		edit("internal/db/sqlcgen/q.go", "package sqlcgen", "package x"),
		edit("../secret.txt", "secret", "x"),
		edit("/etc/passwd", "root", "x"),
		edit(".git/config", "a", "b"),
		edit("internal/", "a", "b"),
	}
	server, api := startAPI(t, step{tools: calls}, step{text: validMessage})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Empty(t, res.Changed)
	for i, r := range toolResults(t, api.requests[1]) {
		require.True(t, r.isError, "第 %d 個編輯應被拒絕：%s", i, r.text)
	}
	for name, want := range map[string]string{"AGENTS.md": "規則 A", "go.mod": "module x\n", ".github/w.yml": "name: w\n"} {
		got, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		require.NoError(t, readErr)
		require.Equal(t, want, string(got))
	}
}

func TestEditRejectsSymlinkEscape(t *testing.T) {
	root, report := repo(t, map[string]string{".github/w.yml": "name: w\n", "internal/a.go": "package a\n"})
	symlinkOrSkip(t, filepath.Join(root, ".github"), filepath.Join(root, "internal", "link"))
	symlinkOrSkip(t, filepath.Join(root, ".github", "w.yml"), filepath.Join(root, "internal", "w.yml"))
	server, api := startAPI(t, step{tools: []toolCall{
		edit("internal/link/w.yml", "name: w", "name: x"),
		edit("internal/w.yml", "name: w", "name: x"),
	}}, step{text: validMessage})

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Empty(t, res.Changed)
	for _, r := range toolResults(t, api.requests[1]) {
		require.True(t, r.isError)
	}
	got, err := os.ReadFile(filepath.Join(root, ".github", "w.yml"))
	require.NoError(t, err)
	require.Equal(t, "name: w\n", string(got))
}

func TestEditDoesNotWeakenTests(t *testing.T) {
	original := "package a\n\nfunc TestOne(t *testing.T) {}\n\nfunc TestTwo(t *testing.T) {}\n"
	cases := map[string]struct {
		oldText, newText string
		allowed          bool
	}{
		"刪掉一個測試":    {"\nfunc TestTwo(t *testing.T) {}\n", "", false},
		"加上 t.Skip": {"func TestOne(t *testing.T) {}", "func TestOne(t *testing.T) { t.Skip(\"x\") }", false},
		"修改測試內容":    {"func TestOne(t *testing.T) {}", "func TestOne(t *testing.T) { _ = 1 }", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root, report := repo(t, map[string]string{"internal/a_test.go": original})
			server, api := startAPI(t, step{tools: []toolCall{edit("internal/a_test.go", tc.oldText, tc.newText)}}, step{text: validMessage})

			res, err := runFix(t, server.URL, root, report)

			require.NoError(t, err)
			require.Equal(t, tc.allowed, len(res.Changed) == 1)
			require.Equal(t, !tc.allowed, toolResults(t, api.requests[1])[0].isError)
		})
	}
}

func TestEditLimits(t *testing.T) {
	t.Run("編輯後的檔案超過單檔上限", func(t *testing.T) {
		root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
		server, api := startAPI(t, step{tools: []toolCall{edit("internal/a.go", "package a", strings.Repeat("x", maxFileBytes))}}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Empty(t, res.Changed)
		require.True(t, toolResults(t, api.requests[1])[0].isError)
	})
	t.Run("寫入總量以新文字計，不以整個檔案計", func(t *testing.T) {
		const edits = 8
		var sb strings.Builder
		for i := range edits {
			sb.WriteString("MARK" + string(rune('A'+i)) + "\n")
		}
		sb.WriteString(strings.Repeat("x", maxFileBytes*3/4))
		root, report := repo(t, map[string]string{"internal/a.go": sb.String()})
		calls := make([]toolCall, 0, edits)
		for i := range edits {
			calls = append(calls, edit("internal/a.go", "MARK"+string(rune('A'+i)), "DONE"+string(rune('A'+i))))
		}
		server, api := startAPI(t, step{tools: calls}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Equal(t, []string{"internal/a.go"}, res.Changed)
		for _, r := range toolResults(t, api.requests[1]) {
			require.False(t, r.isError, r.text)
		}
	})
	t.Run("新文字累計超過寫入總量上限", func(t *testing.T) {
		files := map[string]string{}
		var calls []toolCall
		chunk := maxFileBytes - 1000
		n := maxTotalWritten/chunk + 1
		for i := range n {
			name := "internal/f" + string(rune('a'+i)) + ".go"
			files[name] = "package a\n"
			calls = append(calls, edit(name, "package a", strings.Repeat("x", chunk)))
		}
		root, report := repo(t, files)
		server, api := startAPI(t, step{tools: calls}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Len(t, res.Changed, n-1)
		results := toolResults(t, api.requests[1])
		require.True(t, results[len(results)-1].isError)
		require.Contains(t, results[len(results)-1].text, "總大小")
	})
	t.Run("編輯檔案數量上限", func(t *testing.T) {
		files := map[string]string{}
		var calls []toolCall
		for i := range maxWrittenFiles + 1 {
			name := "internal/f" + string(rune('a'+i)) + ".go"
			files[name] = "package a\n"
			calls = append(calls, edit(name, "package a", "package a // 1"))
		}
		root, report := repo(t, files)
		server, api := startAPI(t, step{tools: calls}, step{text: validMessage})
		res, err := runFix(t, server.URL, root, report)
		require.NoError(t, err)
		require.Len(t, res.Changed, maxWrittenFiles)
		results := toolResults(t, api.requests[1])
		require.True(t, results[len(results)-1].isError)
	})
}

func TestRunRetriesAfterMaxTokensWithoutKeepingTruncatedContent(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n\nvar x = 1\n"})
	server, api := startAPI(t,
		step{truncated: true, text: "TRUNCATED_PARTIAL", tools: []toolCall{write("internal/a.go", "package a // 被截斷的整檔覆寫")}},
		step{tools: []toolCall{edit("internal/a.go", "var x = 1", "var x = 2")}},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
	got, err := os.ReadFile(filepath.Join(root, "internal", "a.go"))
	require.NoError(t, err)
	require.Equal(t, "package a\n\nvar x = 2\n", string(got), "被截斷回應裡的工具呼叫不能生效")
	second, err := json.Marshal(api.requests[1]["messages"])
	require.NoError(t, err)
	require.NotContains(t, string(second), "TRUNCATED_PARTIAL")
	require.Contains(t, string(second), "edit_file")
	require.Contains(t, string(second), "截斷")
}

func TestRunRetriesTruncatedCommitAfterToolResults(t *testing.T) {
	root, report := repo(t, nil)
	server, api := startAPI(t,
		step{tools: []toolCall{write("internal/a.go", "package a\n")}},
		step{truncated: true, text: "TRUNCATED_COMMIT"},
		step{text: validMessage},
	)

	res, err := runFix(t, server.URL, root, report)
	require.NoError(t, err)
	require.Equal(t, validMessage, res.Message)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
	require.Len(t, api.requests, 3)
	messages := api.requests[2]["messages"].([]any)
	require.Len(t, messages, 4)
	require.Equal(t, api.requests[1]["messages"], messages[:3])
	require.Equal(t, "user", messages[2].(map[string]any)["role"])
	results := messages[2].(map[string]any)["content"].([]any)
	require.Len(t, results, 1)
	require.Equal(t, "tool_result", results[0].(map[string]any)["type"])
	retry := messages[3].(map[string]any)
	require.Equal(t, "user", retry["role"])
	require.Contains(t, retry["content"], "縮短")
	require.Contains(t, retry["content"], "commit 訊息")
	require.NotContains(t, retry["content"], "edit_file")
	require.NotContains(t, retry["content"], "TRUNCATED_COMMIT")
}

func TestRunFailsAfterTooManyConsecutiveMaxTokens(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n"})
	steps := make([]step, maxTruncationRetries+3)
	for i := range steps {
		steps[i] = step{truncated: true, text: "x"}
	}
	server, api := startAPI(t, steps...)

	_, err := runFix(t, server.URL, root, report)

	require.ErrorContains(t, err, "max_tokens")
	require.Len(t, api.requests, maxTruncationRetries+1)
}

func TestRunResetsMaxTokensCountAfterNormalResponse(t *testing.T) {
	root, report := repo(t, map[string]string{"internal/a.go": "package a\n\nvar x = 1\nvar y = 1\n"})
	var steps []step
	for range maxTruncationRetries {
		steps = append(steps, step{truncated: true, text: "x"})
	}
	steps = append(steps, step{tools: []toolCall{edit("internal/a.go", "var x = 1", "var x = 2")}})
	for range maxTruncationRetries {
		steps = append(steps, step{truncated: true, text: "x"})
	}
	steps = append(steps, step{tools: []toolCall{edit("internal/a.go", "var y = 1", "var y = 2")}}, step{text: validMessage})
	server, _ := startAPI(t, steps...)

	res, err := runFix(t, server.URL, root, report)

	require.NoError(t, err)
	require.Equal(t, []string{"internal/a.go"}, res.Changed)
}
