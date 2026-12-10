// Command reviewverdict 從 PR 的留言找出 github-actions[bot] 最新的 Claude 審查報告，判斷這份報告
// 對目前的 head commit 是否通過，印成 GitHub Actions 的輸出格式（verdict=pass|needs_changes|unknown）。
// 由 PR 審查的 CI workflow 執行，決定是否啟用 auto-merge；任何不確定的情況都回報 unknown，不會是 pass。
//
//	go run ./scripts/reviewverdict <留言 JSON 檔（gh api --paginate 的輸出）> <目前的 head commit>
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// 審查結果。unknown 代表報告不完整、格式不符或前後矛盾，一律不得合併。
const (
	verdictPass         = "pass"
	verdictNeedsChanges = "needs_changes"
	verdictUnknown      = "unknown"
)

// truncatedNote 是審查腳本（scripts/claudereview）在回覆被截斷時附在報告結尾的註記開頭；
// 只檢查報告最後幾行，避免報告本文引用這個字樣時被誤判。
const (
	truncatedNote = "> 回覆超過長度上限"
	// tailLines 是檢查截斷註記的範圍：註記之後只會接頁尾（分隔線與模型那一行）。
	tailLines = 6
)

const (
	// reportAuthor 是唯一被信任的報告作者；他人留言即使內容完全相同也不採用。
	reportAuthor = "github-actions[bot]"
	// markerPrefix 是報告第一行的開頭，用來和 bot 的其他留言區分。
	markerPrefix = "<!-- claude-pr-review v="
)

var (
	// commitPattern 是 commit 的合法格式（小寫十六進位 7 到 40 位）。
	commitPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	markerPattern = regexp.MustCompile(`^<!-- claude-pr-review v=[0-9]{1,6} commit=([0-9a-f]{7,40}) -->$`)
	countsPattern = regexp.MustCompile(`^counts:\s*\{([^}]*)\}\s*(#.*)?$`)
	// blockingLevels 是不能有 open 項目的嚴重等級。
	blockingLevels = []string{"critical", "high", "medium"}
	// nonBlockingLevels 是 open 也不擋合併的嚴重等級。
	nonBlockingLevels = []string{"low", "suggestion"}
)

// result 是報告解析結果。Commit 只有版本標記合法時才有值。
type result struct {
	Verdict string
	Commit  string
}

func main() {
	if len(os.Args) != 3 {
		_, _ = fmt.Fprintln(os.Stderr, "用法：reviewverdict <留言 JSON 檔> <目前的 head commit>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2], os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(commentsPath, head string, out io.Writer) error {
	raw, err := os.ReadFile(commentsPath)
	if err != nil {
		return fmt.Errorf("讀取留言：%w", err)
	}
	r, err := decide(raw, head)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "verdict=%s\n", r.Verdict)
	return err
}

// decide 找出 github-actions[bot] 最後一則帶版本標記的留言，判斷它對 head 是否通過。
// 報告審查的 commit 不是 head、找不到報告或報告不完整時都是 unknown；輸入本身有問題時回傳錯誤。
func decide(commentsJSON []byte, head string) (result, error) {
	if !commitPattern.MatchString(head) {
		return result{}, fmt.Errorf("head commit 不合法：要是 7 到 40 位小寫十六進位")
	}
	body, err := latestReport(commentsJSON)
	if err != nil {
		return result{}, err
	}
	r := parse(body)
	if r.Commit != head {
		r.Verdict = verdictUnknown
	}
	return r, nil
}

// latestReport 解析 gh api --paginate 串接的多個 JSON 陣列，回傳最後一則 bot 報告；沒有時回傳空字串。
func latestReport(raw []byte) (string, error) {
	type comment struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Body string `json:"body"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	latest := ""
	for {
		var page []comment
		if err := dec.Decode(&page); err != nil {
			if errors.Is(err, io.EOF) {
				return latest, nil
			}
			return "", fmt.Errorf("解析留言 JSON：%w", err)
		}
		for _, c := range page {
			if c.User.Login == reportAuthor && strings.HasPrefix(c.Body, markerPrefix) {
				latest = c.Body
			}
		}
	}
}

// parse 只相信第一行的版本標記與緊接著的 frontmatter；本文與其他位置的文字一律不採用。
func parse(text string) result {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return result{Verdict: verdictUnknown}
	}
	m := markerPattern.FindStringSubmatch(strings.TrimSpace(lines[0]))
	if m == nil {
		return result{Verdict: verdictUnknown}
	}
	r := result{Verdict: verdictUnknown, Commit: m[1]}
	if truncated(lines) {
		return r
	}
	front, ok := frontmatter(lines[1:])
	if !ok {
		return r
	}
	verdict := ""
	var counts map[string]int
	seenVerdict, seenCounts := false, false
	for _, line := range front {
		switch {
		case strings.HasPrefix(line, "verdict:"):
			if seenVerdict {
				return r
			}
			seenVerdict = true
			verdict = fieldValue(line, "verdict:")
		case strings.HasPrefix(line, "counts:"):
			if seenCounts {
				return r
			}
			seenCounts = true
			if m := countsPattern.FindStringSubmatch(line); m != nil {
				counts = parseCounts(m[1])
			}
		}
	}
	if counts == nil {
		return r
	}
	switch verdict {
	case verdictNeedsChanges:
		r.Verdict = verdictNeedsChanges
	case verdictPass:
		if openBlocking(counts, front) == 0 {
			r.Verdict = verdictPass
		}
	}
	return r
}

// truncated 回報報告結尾是否有截斷註記。
func truncated(lines []string) bool {
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < tailLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
		if strings.HasPrefix(line, truncatedNote) {
			return true
		}
	}
	return false
}

// frontmatter 取出開頭兩條 --- 之間的行；開頭不是 --- 或沒有結尾時回傳 false。
func frontmatter(lines []string) ([]string, bool) {
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return lines[1:i], true
		}
	}
	return nil, false
}

// parseCounts 解析 {critical: 0, high: 1, ...}；任何欄位缺少、重複或不是非負整數都回傳 nil。
func parseCounts(body string) map[string]int {
	counts := map[string]int{}
	for _, part := range strings.Split(body, ",") {
		name, value, ok := strings.Cut(part, ":")
		if !ok {
			return nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return nil
		}
		key := strings.TrimSpace(name)
		if _, dup := counts[key]; dup {
			return nil
		}
		counts[key] = n
	}
	for _, level := range blockingLevels {
		if _, ok := counts[level]; !ok {
			return nil
		}
	}
	return counts
}

// openBlocking 回傳還開著的 Critical、High、Medium 數量：counts 的總和，以及 findings 裡 status 為 open 的項目，
// 取較大者，讓 verdict、counts 與逐項發現任一處不一致時都不會被當成 pass。
func openBlocking(counts map[string]int, front []string) int {
	fromCounts := 0
	for _, level := range blockingLevels {
		fromCounts += counts[level]
	}
	fromFindings, severity, status, inItem := 0, "", "", false
	flush := func() {
		if !inItem {
			return
		}
		// 只有明確標為 fixed 或 invalid 的項目才不算 open；缺少、大小寫不符或未知的狀態都當作 open。
		// 嚴重等級只有 low、suggestion 不擋；缺少或未知的等級（含模型照抄的範本選項）一律當作擋合併。
		if status != "fixed" && status != "invalid" && !contains(nonBlockingLevels, strings.ToLower(severity)) {
			fromFindings++
		}
		severity, status = "", ""
	}
	for _, line := range front {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "- id:"):
			flush()
			inItem = true
		case strings.HasPrefix(trimmed, "severity:"):
			severity = fieldValue(trimmed, "severity:")
		case strings.HasPrefix(trimmed, "status:"):
			status = fieldValue(trimmed, "status:")
		}
	}
	flush()
	return max(fromCounts, fromFindings)
}

// fieldValue 回傳欄位的值，去掉前綴、前後空白與行尾的 # 註解（模型可能照抄提示裡的註解）。
func fieldValue(line, prefix string) string {
	value := strings.TrimPrefix(line, prefix)
	if i := strings.Index(value, " #"); i >= 0 {
		value = value[:i]
	}
	return strings.TrimSpace(value)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
