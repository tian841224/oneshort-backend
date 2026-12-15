// 用途：檢查問題回報的原文字數、空白處理及狀態與開發者回覆的獨立更新。

package moderation

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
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

func TestBugReportEdit(t *testing.T) {
	reply := " 已修正\n請再試一次 "
	current := bugReport{Status: "OPEN", DeveloperReply: &reply}
	full := strings.Repeat("答", 2000)
	for _, tc := range []struct {
		name    string
		edit    bugReportEdit
		status  bugReportStatus
		reply   *string
		changed bool
	}{
		{"相同文字", bugReportEdit{DeveloperReply: opt.Of(reply)}, "OPEN", &reply, false},
		{"只換狀態", bugReportEdit{Status: opt.Of[bugReportStatus]("IN_PROGRESS")}, "IN_PROGRESS", &reply, true},
		{"直接完成並清除回覆", bugReportEdit{Status: opt.Of[bugReportStatus]("COMPLETED"), DeveloperReply: opt.Null[string]()}, "COMPLETED", nil, true},
		{"只回覆", bugReportEdit{DeveloperReply: opt.Of(full)}, "OPEN", &full, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, changed, err := tc.edit.apply(current)
			require.NoError(t, err)
			require.Equal(t, tc.changed, changed)
			require.Equal(t, tc.status, next.Status)
			require.Equal(t, tc.reply, next.DeveloperReply)
		})
	}
	empty := bugReport{Status: "COMPLETED"}
	next, changed, err := (bugReportEdit{Status: opt.Of[bugReportStatus]("OPEN")}).apply(empty)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, bugReportStatus("OPEN"), next.Status)
	_, changed, err = (bugReportEdit{DeveloperReply: opt.Null[string]()}).apply(empty)
	require.NoError(t, err)
	require.False(t, changed)
	for _, edit := range []bugReportEdit{
		{},
		{Status: opt.Null[bugReportStatus]()},
		{Status: opt.Of[bugReportStatus]("open")},
		{Status: opt.Of[bugReportStatus]("CLOSED")},
		{Status: opt.Of[bugReportStatus]("")},
		{DeveloperReply: opt.Of(" \t\u3000\n")},
		{DeveloperReply: opt.Of("\x00")},
		{DeveloperReply: opt.Of("\xff")},
		{Status: opt.Of[bugReportStatus]("COMPLETED"), DeveloperReply: opt.Of(full + " ")},
	} {
		_, _, err := edit.apply(current)
		require.ErrorIs(t, err, ErrBugReportInvalid)
	}
}
