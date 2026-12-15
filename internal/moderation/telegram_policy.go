// 用途：辨識唯一管理員直接送來的私訊，解析指令及可接受的 UUID。

package moderation

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

func (m *telegramMessage) fromOwner(owner int64) bool {
	return m != nil && owner > 0 && m.Chat.Type == "private" && m.Chat.ID == owner &&
		m.From != nil && m.From.ID == owner && m.From.IsBot != nil && !*m.From.IsBot &&
		m.ForwardOrigin == nil && m.ForwardDate == 0 && m.SenderChat == nil &&
		m.ViaBot == nil && m.BusinessConnectionID == "" && m.SenderBusinessBot == nil
}

// 空白只消耗一個分隔字元，其餘都屬於原文。
func splitTelegramArg(s string) (string, string) {
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return s, ""
	}
	_, n := utf8.DecodeRuneInString(s[i:])
	return s[:i], s[i+n:]
}

func telegramCommand(text, username string) (string, string) {
	command, ok := strings.CutPrefix(text, "/")
	if !ok {
		return "", ""
	}
	token, args := splitTelegramArg(command)
	name, target, addressed := strings.Cut(token, "@")
	if addressed && !strings.EqualFold(target, username) {
		return "", ""
	}
	switch name {
	case "bug-reply", "bug-status", "notice-clear":
		name = strings.ReplaceAll(name, "-", "_")
	}
	return name, args
}

func telegramWriteID(s string) (uuid.UUID, bool) {
	if len(s) != 36 {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

// 前綴換成包含頭尾的主鍵區間，避免在每列 UUID 上轉字串比對。
func telegramReportRange(s string) (uuid.UUID, uuid.UUID, bool) {
	if len(s) > 36 || strings.HasSuffix(s, "-") {
		return uuid.Nil, uuid.Nil, false
	}
	if strings.Contains(s, "-") {
		for i, r := range s {
			separator := i == 8 || i == 13 || i == 18 || i == 23
			if separator != (r == '-') {
				return uuid.Nil, uuid.Nil, false
			}
		}
		s = strings.ReplaceAll(s, "-", "")
	}
	if len(s) < 4 || len(s) > 32 {
		return uuid.Nil, uuid.Nil, false
	}
	low, err := uuid.Parse(s + strings.Repeat("0", 32-len(s)))
	if err != nil {
		return uuid.Nil, uuid.Nil, false
	}
	high, err := uuid.Parse(s + strings.Repeat("f", 32-len(s)))
	return low, high, err == nil
}
