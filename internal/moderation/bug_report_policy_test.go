// 用途：檢查問題回報的原文字數與空白處理。

package moderation

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBugReportInput(t *testing.T) {
	contact := " " + strings.Repeat("聯", 126) + "\n"
	in := bugReportInput{
		Title: strings.Repeat("題", 128), Description: strings.Repeat("文", 2000), Contact: &contact,
	}
	got, err := in.normalized()
	require.NoError(t, err)
	require.Equal(t, in, got)
	for _, blank := range []string{"", "\t　\n\u0085\u00a0"} {
		in.Contact = &blank
		got, err := in.normalized()
		require.NoError(t, err)
		require.Nil(t, got.Contact)
	}
	in.Contact = nil
	for _, invalid := range []string{"", "\u3000\t", "\xff", "a\x00b"} {
		_, err = (bugReportInput{Title: invalid, Description: in.Description}).normalized()
		require.ErrorIs(t, err, ErrBugReportInvalid)
		_, err = (bugReportInput{Title: in.Title, Description: invalid}).normalized()
		require.ErrorIs(t, err, ErrBugReportInvalid)
	}
	for _, invalid := range []string{"\xff", "a\x00b", contact + " ", strings.Repeat(" ", 129)} {
		in.Contact = &invalid
		_, err := in.normalized()
		require.ErrorIs(t, err, ErrBugReportInvalid)
	}
	_, err = (bugReportInput{Title: in.Title + " ", Description: "文"}).normalized()
	require.ErrorIs(t, err, ErrBugReportInvalid)
	_, err = (bugReportInput{Title: "題", Description: in.Description + " "}).normalized()
	require.ErrorIs(t, err, ErrBugReportInvalid)
}
