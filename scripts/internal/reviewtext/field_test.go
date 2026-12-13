// 用途：核對審查報告的單行文字、狀態與問題編號格式。
package reviewtext

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTextField(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"  一般文字 # 註解", "一般文字"},
		{`"內含 \"引號\" 和 # 字號" # 註解`, `內含 "引號" 和 # 字號`},
		{`'It''s #1' # 註解`, "It's #1"},
		{"路徑#1", "路徑#1"},
		{`"null"`, "null"},
		{"# 只有註解", ""},
		{"|-", ""},
		{">", ""},
		{"NULL", ""},
		{"~", ""},
		{`"沒結束`, ""},
		{`"多行\n文字"`, ""},
		{"控制\x00", ""},
		{"行\u2028隔", ""},
		{"段\u2029隔", ""},
		{"\xff", ""},
	} {
		require.Equal(t, tc.want, TextField("summary: "+tc.input, "summary:"), "%q", tc.input)
	}
}

func TestFieldValue(t *testing.T) {
	require.Equal(t, "pass", FieldValue("verdict:  pass   # 說明", "verdict:"))
	require.Equal(t, "F1#2", FieldValue("- id: F1#2", "- id:"))
}

func TestValidFindingID(t *testing.T) {
	for _, id := range []string{"F1", "F123"} {
		require.True(t, ValidFindingID(id), id)
	}
	for _, id := range []string{"", "F", "F0", "F01", "1", "f1", "F-1", "F1 ", "F1\nF2"} {
		require.False(t, ValidFindingID(id), id)
	}
}
