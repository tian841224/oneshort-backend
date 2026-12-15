// 用途：驗證指令收件對象、原文保留、舊指令別名及回報前綴的查詢範圍。

package moderation

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTelegramCommand(t *testing.T) {
	for _, tc := range []struct{ input, verb, args string }{
		{"普通文字", "", ""},
		{" /help", "", ""},
		{"/help@", "", ""},
		{"/help@other", "", ""},
		{"/help@mine@mine", "", ""},
		{"/help@Mine", "help", ""},
		{"/announce  \n文字  ", "announce", " \n文字  "},
		{"/notice\u3000 內容", "notice", " 內容"},
		{"/bug-reply@mine a b", "bug_reply", "a b"},
		{"/bug-status a b", "bug_status", "a b"},
		{"/notice-clear", "notice_clear", ""},
		{"/other-name", "other-name", ""},
	} {
		name, args := telegramCommand(tc.input, "mine")
		require.Equal(t, tc.verb, name, tc.input)
		require.Equal(t, tc.args, args, tc.input)
	}
}

func TestTelegramUUIDs(t *testing.T) {
	const full = "abcdef00-1234-7123-8000-000000000001"
	id, ok := telegramWriteID(strings.ToUpper(full))
	require.True(t, ok)
	require.Equal(t, full, id.String())
	for _, bad := range []string{"", full[:8], "{" + full + "}", "urn:uuid:" + full, strings.ReplaceAll(full, "-", ""), "aabb-ccdd0000-0000-0000-000000000001"} {
		_, ok = telegramWriteID(bad)
		require.False(t, ok, bad)
	}
	for _, tc := range []struct{ input, low, high string }{
		{"AbCD", "abcd0000-0000-0000-0000-000000000000", "abcdffff-ffff-ffff-ffff-ffffffffffff"},
		{"abcdef00-12", "abcdef00-1200-0000-0000-000000000000", "abcdef00-12ff-ffff-ffff-ffffffffffff"},
		{full, full, full},
	} {
		low, high, ok := telegramReportRange(tc.input)
		require.True(t, ok)
		require.Equal(t, tc.low, low.String())
		require.Equal(t, tc.high, high.String())
	}
	for _, bad := range []string{"abc", "a-bcde", "abcd-", "-abcd", "abcdef00--a", "abcdg", "abcd%", "abcd_", "abcd abc", full + "a"} {
		_, _, ok = telegramReportRange(bad)
		require.False(t, ok, bad)
	}
}
