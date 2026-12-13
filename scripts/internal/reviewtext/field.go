// Package reviewtext 解析審查報告中可公開的單行文字與狀態欄位。
package reviewtext

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const Private = "需在本機確認"

var (
	findingID      = regexp.MustCompile(`^F[1-9][0-9]*$`)
	quotedText     = regexp.MustCompile(`^(?:"((?:[^"\\]|\\.)*)"|'((?:[^']|'')*)')(?:\s+#.*)?$`)
	controlOrBreak = regexp.MustCompile(`[\p{Cc}\p{Zl}\p{Zp}]`)
)

// ValidFindingID 只接受 F 加上不含前導零的正整數。
func ValidFindingID(id string) bool {
	return findingID.MatchString(id)
}

// TextField 只接受單行文字，保留引號內的 #，去掉行尾註解。
func TextField(line, prefix string) string {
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
		s = FieldValue(s, "")
		if strings.IndexAny(s, "|>!&*[{") == 0 || s == "~" || strings.EqualFold(s, "null") {
			return ""
		}
	}
	if !utf8.ValidString(s) || controlOrBreak.MatchString(s) {
		return ""
	}
	return strings.TrimSpace(s)
}

// FieldValue 回傳欄位的值，去掉前綴、前後空白與行尾的 # 註解（模型可能照抄提示裡的註解）。
func FieldValue(line, prefix string) string {
	value := strings.TrimPrefix(line, prefix)
	if i := strings.Index(value, " #"); i >= 0 {
		value = value[:i]
	}
	return strings.TrimSpace(value)
}
