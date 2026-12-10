package main

import (
	"errors"
	"regexp"
	"strings"
)

// maxOptionalFindings 是每輪最多順手修的 Low 與 Suggestion 數量，避免一次改動過大而讓驗證失敗、連必修項目的修正一起丟棄。
const maxOptionalFindings = 5

// markerPattern 是審查報告第一行的版本標記；與 scripts/reviewverdict 的判斷一致。
var markerPattern = regexp.MustCompile(`^<!-- claude-pr-review v=[0-9]{1,6} commit=[0-9a-f]{7,40} -->$`)

// optionalExcludedPrefixes 是 Low 與 Suggestion 不處理的目錄：修改它們需要重新產生 sqlcgen 或牽涉 migration，
// 模型沒有執行指令的能力，做不到。
var optionalExcludedPrefixes = []string{"db/queries/", "db/migrations/"}

// finding 是審查報告 frontmatter 裡的一筆發現。
type finding struct {
	ID, Severity, File, Status string
}

func (f finding) open() bool {
	return f.Status != "fixed" && f.Status != "invalid"
}

// optional 回報是否為 Low 或 Suggestion；缺少或未知的嚴重等級視為必修，與 reviewverdict 的判斷一致。
func (f finding) optional() bool {
	level := strings.ToLower(f.Severity)
	return level == "low" || level == "suggestion"
}

// selectTargets 算出這一輪要修的發現：所有 open 的 Critical、High、Medium（必修），
// 加上有必修時、位於可寫入目錄的 open Low 與 Suggestion（選修，最多 maxOptionalFindings 項，依報告順序）。
// 沒有必修時回傳空清單，呼叫端不需要呼叫模型。報告格式不合法時回傳錯誤。
func selectTargets(report string) ([]finding, error) {
	lines := strings.Split(strings.ReplaceAll(report, "\r\n", "\n"), "\n")
	if !markerPattern.MatchString(strings.TrimSpace(lines[0])) {
		return nil, errors.New("審查報告缺少版本標記")
	}
	front, ok := frontmatter(lines[1:])
	if !ok {
		return nil, errors.New("審查報告缺少 frontmatter")
	}
	all := parseFindings(front)

	hasRequired := false
	for _, f := range all {
		if f.open() && !f.optional() {
			hasRequired = true
			break
		}
	}
	if !hasRequired {
		return []finding{}, nil
	}

	targets := []finding{}
	optionalCount := 0
	for _, f := range all {
		switch {
		case !f.open():
		case !f.optional():
			targets = append(targets, f)
		case optionalCount < maxOptionalFindings && optionalWritable(f.File):
			targets = append(targets, f)
			optionalCount++
		}
	}
	return targets, nil
}

// optionalWritable 回報選修項目的檔案是否在可寫入且模型做得到的位置。
func optionalWritable(file string) bool {
	cleaned, err := clean(file, false)
	if err != nil || !hasAllowedPrefix(cleaned) {
		return false
	}
	for _, p := range optionalExcludedPrefixes {
		if strings.HasPrefix(cleaned, p) {
			return false
		}
	}
	return true
}

func joinIDs(targets []finding) string {
	ids := make([]string, 0, len(targets))
	for _, f := range targets {
		ids = append(ids, f.ID)
	}
	return strings.Join(ids, "、")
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

// parseFindings 取出 frontmatter 裡每個以 - id: 開頭的項目；第一個 - id: 之前的內容不算。
func parseFindings(front []string) []finding {
	var out []finding
	var cur *finding
	for _, line := range front {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "- id:"):
			out = append(out, finding{ID: fieldValue(trimmed, "- id:")})
			cur = &out[len(out)-1]
		case cur == nil:
		case strings.HasPrefix(trimmed, "severity:"):
			cur.Severity = fieldValue(trimmed, "severity:")
		case strings.HasPrefix(trimmed, "status:"):
			cur.Status = fieldValue(trimmed, "status:")
		case strings.HasPrefix(trimmed, "file:"):
			cur.File = fieldValue(trimmed, "file:")
		}
	}
	return out
}

// fieldValue 回傳欄位的值，去掉前綴、前後空白與行尾的 # 註解（模型可能照抄提示裡的註解）。
func fieldValue(line, prefix string) string {
	value := strings.TrimPrefix(line, prefix)
	if i := strings.Index(value, " #"); i >= 0 {
		value = value[:i]
	}
	return strings.TrimSpace(value)
}
