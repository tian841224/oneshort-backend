// Command reviewverdict 從 PR 的留言找出 github-actions[bot] 最新的 Claude 審查報告，判斷這份報告
// 對目前的 head commit 是否通過，並檢查同一個問題是否一直沒解決，印成 GitHub Actions 的輸出格式
// （verdict=pass|needs_changes|unknown 與 repeat=true|false）。
// 由 PR 審查的 CI workflow 執行，決定是否啟用 auto-merge；任何不確定的情況都回報 unknown，不會是 pass。
//
//	go run ./scripts/reviewverdict <留言 JSON 檔（gh api --paginate 的輸出）> <目前的 head commit>
//	go run ./scripts/reviewverdict -issues <留言 JSON 檔> <目前的 head commit> <PR 編號> < 既有 Issue 清單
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
	"unicode/utf8"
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
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	markerPattern  = regexp.MustCompile(`^<!-- claude-pr-review v=[0-9]{1,6} commit=([0-9a-f]{7,40}) -->$`)
	countsPattern  = regexp.MustCompile(`^counts:\s*\{([^}]*)\}\s*(#.*)?$`)
	quotedText     = regexp.MustCompile(`^(?:"((?:[^"\\]|\\.)*)"|'((?:[^']|'')*)')(?:\s+#.*)?$`)
	controlOrBreak = regexp.MustCompile(`[\p{Cc}\p{Zl}\p{Zp}]`)
	// blockingLevels 是不能有 open 項目的嚴重等級。
	blockingLevels = []string{"critical", "high", "medium"}
	// nonBlockingLevels 是 open 也不擋合併的嚴重等級。
	nonBlockingLevels = []string{"low", "suggestion"}
)

// repeatWindow 是判斷「同一個問題一直沒解決」要看的連續報告份數：四份報告代表同一個問題已經修正三次仍然存在。
const repeatWindow = 4

// result 是報告解析結果。Commit 只有版本標記合法時才有值；
// Repeat 表示最近連續 repeatWindow 份報告都有同一個還開著的 Critical、High、Medium 問題。
type result struct {
	Verdict   string
	Commit    string
	Repeat    bool
	CommentID int64
	Findings  []reportFinding
	Counts    map[string]int
}

func main() {
	if len(os.Args) == 5 && os.Args[1] == "-issues" {
		raw, err := os.ReadFile(os.Args[2])
		if err == nil {
			err = issueRequests(raw, os.Args[3], os.Args[4], os.Stdin, os.Stdout)
		}
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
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
	_, err = fmt.Fprintf(out, "verdict=%s\nrepeat=%t\n", r.Verdict, r.Repeat)
	return err
}

// decide 找出 github-actions[bot] 最後一則帶版本標記的留言，判斷它對 head 是否通過，
// 並檢查最近連續四份報告（同一個問題修正三次仍未解決）是否一直有同一個還開著的阻擋問題。
// 報告審查的 commit 不是 head、找不到報告或報告不完整時 verdict 是 unknown（也不判定重複）；輸入本身有問題時回傳錯誤。
func decide(commentsJSON []byte, head string) (result, error) {
	if !commitPattern.MatchString(head) {
		return result{}, fmt.Errorf("head commit 不合法：要是 7 到 40 位小寫十六進位")
	}
	reports, commentID, err := botReports(commentsJSON)
	if err != nil {
		return result{}, err
	}
	latest := ""
	if len(reports) > 0 {
		latest = reports[len(reports)-1]
	}
	r := parse(latest)
	r.CommentID = commentID
	if r.Commit != head {
		r.Verdict = verdictUnknown
		return r, nil
	}
	r.Repeat = repeated(reports)
	return r, nil
}

// repeated 回報最近連續 repeatWindow 個 commit 的報告是否有同一個（編號、檔案、嚴重等級都相同）還開著的阻擋問題。
// 這表示前面的修正沒有解決同一個原因，繼續自動修正沒有意義。
// 同一個 commit 重跑 workflow 或重新開啟 PR 會多留一份報告，連續審查同一個 commit 的報告只算一份（以最後一份為準），
// 避免多算「又修正了一次」。
func repeated(reports []string) bool {
	var distinct []string
	lastCommit := ""
	for _, r := range reports {
		commit := reportCommit(r)
		if commit != "" && commit == lastCommit {
			distinct[len(distinct)-1] = r
			continue
		}
		distinct = append(distinct, r)
		lastCommit = commit
	}
	if len(distinct) < repeatWindow {
		return false
	}
	recent := distinct[len(distinct)-repeatWindow:]
	common := openBlockingSignatures(recent[0])
	for _, r := range recent[1:] {
		next := openBlockingSignatures(r)
		for sig := range common {
			if !next[sig] {
				delete(common, sig)
			}
		}
	}
	return len(common) > 0
}

// reportCommit 回傳報告第一行版本標記裡的 commit；標記不合法時回傳空字串。
func reportCommit(report string) string {
	first, _, _ := strings.Cut(strings.ReplaceAll(report, "\r\n", "\n"), "\n")
	m := markerPattern.FindStringSubmatch(strings.TrimSpace(first))
	if m == nil {
		return ""
	}
	return m[1]
}

// openBlockingSignatures 回傳報告中還開著的 Critical、High、Medium 發現的識別字串；格式不合法的報告回傳空集合。
func openBlockingSignatures(report string) map[string]bool {
	sigs := map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(report, "\r\n", "\n"), "\n")
	if len(lines) == 0 || markerPattern.FindStringSubmatch(strings.TrimSpace(lines[0])) == nil {
		return sigs
	}
	front, ok := frontmatter(lines[1:])
	if !ok {
		return sigs
	}
	for _, f := range parseFindings(front) {
		if f.openBlocking() {
			sigs[f.ID+"|"+f.File+"|"+strings.ToLower(f.Severity)] = true
		}
	}
	return sigs
}

// botReports 解析 gh api --paginate 串接的多個 JSON 陣列，依序回傳所有 bot 帶版本標記的報告。
func botReports(raw []byte) ([]string, int64, error) {
	type comment struct {
		ID   int64 `json:"id"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Body string `json:"body"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var reports []string
	var latestID int64
	for {
		var page []comment
		if err := dec.Decode(&page); err != nil {
			if errors.Is(err, io.EOF) {
				return reports, latestID, nil
			}
			return nil, 0, fmt.Errorf("解析留言 JSON：%w", err)
		}
		for _, c := range page {
			if c.User.Login == reportAuthor && strings.HasPrefix(c.Body, markerPrefix) {
				reports = append(reports, c.Body)
				latestID = c.ID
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
		r.Findings = parseFindings(front)
		r.Counts = counts
		if openBlocking(counts, r.Findings) == 0 {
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

// reportFinding 是報告 frontmatter 裡的一筆發現。
type reportFinding struct {
	ID, Severity, File, Line, Status, Summary string
}

// openBlocking 回報這筆發現是否還開著且會擋合併。
// 只有明確標為 fixed 或 invalid 的項目才不算 open；缺少、大小寫不符或未知的狀態都當作 open。
// 嚴重等級只有 low、suggestion 不擋；缺少或未知的等級（含模型照抄的範本選項）一律當作擋合併。
func (f reportFinding) openBlocking() bool {
	return f.Status != "fixed" && f.Status != "invalid" && !contains(nonBlockingLevels, strings.ToLower(f.Severity))
}

// parseFindings 取出 frontmatter 裡每個以 - id: 開頭的項目；第一個 - id: 之前的內容不算。
func parseFindings(front []string) []reportFinding {
	var out []reportFinding
	var cur *reportFinding
	for _, line := range front {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "- id:"):
			out = append(out, reportFinding{ID: fieldValue(trimmed, "- id:")})
			cur = &out[len(out)-1]
		case cur == nil:
		case strings.HasPrefix(trimmed, "severity:"):
			cur.Severity = fieldValue(trimmed, "severity:")
		case strings.HasPrefix(trimmed, "status:"):
			cur.Status = fieldValue(trimmed, "status:")
		case strings.HasPrefix(trimmed, "file:"):
			cur.File = textField(trimmed, "file:")
		case strings.HasPrefix(trimmed, "line:"):
			cur.Line = fieldValue(trimmed, "line:")
		case strings.HasPrefix(trimmed, "summary:"):
			cur.Summary = textField(trimmed, "summary:")
		}
	}
	return out
}

// openBlocking 回傳還開著的 Critical、High、Medium 數量：counts 的總和，以及 findings 裡還開著的阻擋項目，
// 取較大者，讓 verdict、counts 與逐項發現任一處不一致時都不會被當成 pass。
func openBlocking(counts map[string]int, findings []reportFinding) int {
	fromCounts := 0
	for _, level := range blockingLevels {
		fromCounts += counts[level]
	}
	fromFindings := 0
	for _, f := range findings {
		if f.openBlocking() {
			fromFindings++
		}
	}
	return max(fromCounts, fromFindings)
}

// textField 只接受單行文字，保留引號內的 #，去掉行尾註解。
func textField(line, prefix string) string {
	s := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if s == "" || s[0] == '#' {
		return ""
	}
	if s[0] == '"' || s[0] == '\'' {
		match := quotedText.FindStringSubmatch(s)
		if match == nil {
			return ""
		}
		if s[0] == '\'' {
			s = strings.ReplaceAll(match[2], "''", "'")
		} else {
			decoded, err := strconv.Unquote(`"` + match[1] + `"`)
			if err != nil {
				return ""
			}
			s = decoded
		}
	} else {
		s = fieldValue(s, "")
		if strings.IndexAny(s, "|>!&*[{") == 0 || s == "~" || strings.EqualFold(s, "null") {
			return ""
		}
	}
	if !utf8.ValidString(s) || controlOrBreak.MatchString(s) {
		return ""
	}
	return strings.TrimSpace(s)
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
