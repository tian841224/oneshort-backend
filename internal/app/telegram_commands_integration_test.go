//go:build integration

// 用途：驗證 Telegram 指令和網站管理共用的文字、狀態、作者及事件規則。

package app_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTelegram_AnnouncementAndNoticeCommands(t *testing.T) {
	s := newBotServer(t)
	ctx := t.Context()
	banner := "  **原文**\n第二段  "
	reply := s.command(t, 1, "/announce "+banner)
	var id string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT id::text FROM moderation.announcements
		WHERE content=$1 AND active AND NOT pinned AND created_by=$2`, banner, botAuthor).Scan(&id))
	require.Contains(t, reply, id)
	for i, cmd := range []string{"/delete " + id[:8], "/delete abc", "/clear extra", "/announce   ", "/announce " + strings.Repeat("長", 4001)} {
		require.Contains(t, s.command(t, int64(i+2), cmd), "用法")
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	require.Contains(t, s.command(t, 7, "/delete "+id), id)
	require.Contains(t, s.command(t, 8, "/delete "+id), "找不到")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
	s.command(t, 9, "/announce 再次刊登")
	_, err := s.pool.Exec(ctx, `INSERT INTO moderation.announcements(id, content, active, pinned, created_at)
		VALUES($1, '下架', false, true, $2)`, uuid.New(), s.clk.Now())
	require.NoError(t, err)
	require.Contains(t, s.command(t, 10, "/clear"), "清空")
	s.command(t, 11, "/clear")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")

	notice := strings.Repeat("字", 240)
	s.command(t, 12, "/notice "+notice)
	require.Contains(t, s.command(t, 13, "/notice "+notice+"字"), "用法")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active AND created_by=$1 AND content=$2", botAuthor, notice)
	s.command(t, 14, "/notice 第二則")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active AND content='第二則'")
	s.command(t, 15, "/notice-clear")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.notices WHERE active")
	s.command(t, 16, "/notice 再次公告")
	s.command(t, 17, "/notice_clear")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.notices WHERE active")
	s.requireModerationEvents(t, 4, 5)
}

func TestTelegram_ReportsListAndUniquePrefix(t *testing.T) {
	s := newBotServer(t)
	ctx := t.Context()
	owner := s.membershipAccount(t, s.member(t, "TGBUG", 90))
	for i := 1; i <= 25; i++ {
		status := "OPEN"
		if i%2 == 0 {
			status = "COMPLETED"
		} else if i%3 == 0 {
			status = "IN_PROGRESS"
		}
		id := fmt.Sprintf("aabb%04x-0000-7000-8000-000000000001", i)
		// 最小的兩個 ID 較新，其餘同一秒建立，必須同時依時間和 ID 取前十筆。
		created := s.clk.Now()
		if i > 2 {
			created = created.Add(-time.Second)
		}
		_, err := s.pool.Exec(ctx, `INSERT INTO moderation.bug_reports
			(id,title,description,contact,status,developer_reply,reporter_account_id,created_at,updated_at)
			VALUES ($1,$2,'完整描述','雪人@example.test',$3,'多行回覆',$4,$5,$5)`,
			id, fmt.Sprintf("回報[%02d]", i), status, owner, created)
		require.NoError(t, err)
	}
	require.Empty(t, s.out.Messages())
	for j, tc := range []struct {
		command string
		ids     []int
	}{
		{"/bugs", []int{1, 25, 23, 21, 19, 17, 15, 13, 11, 9}},
		{"/bugs all", []int{2, 1, 25, 24, 23, 22, 21, 20, 19, 18}},
		{"/bugs done", []int{2, 24, 22, 20, 18, 16, 14, 12, 10, 8}},
	} {
		list := s.command(t, int64(j+1), tc.command)
		require.NotContains(t, list, owner.String())
		require.NotContains(t, list, "完整描述")
		require.NotContains(t, list, "多行回覆")
		require.Equal(t, 10, strings.Count(list, "雪人@example.test"))
		require.Equal(t, 10, strings.Count(list, "回報["))
		entries := strings.Split(list, "\n\n")
		require.Len(t, entries, 10)
		for pos, i := range tc.ids {
			status := "OPEN"
			switch i {
			case 2, 8, 10, 12, 14, 16, 18, 20, 22, 24:
				status = "COMPLETED"
			case 9, 15, 21:
				status = "IN_PROGRESS"
			}
			wantTime := "2026-12-07T13:59:59+08:00"
			if i == 1 || i == 2 {
				wantTime = "2026-12-07T14:00:00+08:00"
			}
			want := fmt.Sprintf("aabb%04x-0000-7000-8000-000000000001  %s\n回報[%02d]\n建立時間：%s\n聯絡方式：雪人@example.test", i, status, i, wantTime)
			require.Equal(t, want, entries[pos])
		}
	}
	require.Contains(t, s.command(t, 4, "/bug aab"), "用法")
	require.Contains(t, s.command(t, 5, "/bug aabb"), "多筆")
	require.Contains(t, s.command(t, 6, "/bug ffff"), "找不到")
	detail := s.command(t, 7, "/bug AABB0019")
	require.NotContains(t, detail, owner.String())
	for _, part := range []string{"aabb0019-0000-7000-8000-000000000001", "OPEN", "回報[25]", "完整描述", "雪人@example.test", "多行回覆", "建立", "更新"} {
		require.Contains(t, detail, part)
	}
	require.Equal(t, detail, s.command(t, 8, "/bug aabb0019-0000-7000-8000-000000000001"))
	require.Contains(t, s.command(t, 9, "/bugs unexpected"), "用法")
}

func TestTelegram_ReportEdits(t *testing.T) {
	s := newBotServer(t)
	require.Contains(t, s.command(t, 1, "/bugs"), "沒有")
	id := s.submitReport(t, `{"title":"回報","description":"說明"}`)
	require.Len(t, s.out.Messages(), 1)
	reply := "  第一行\n第二行  "
	require.Contains(t, s.command(t, 2, "/bug_reply "+id+" "+reply), id)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND status='OPEN' AND developer_reply=$2", id, reply)
	s.clk.Advance(time.Minute)
	require.Contains(t, s.command(t, 3, "/bug-status "+id+" in_progress"), "IN_PROGRESS")
	require.Contains(t, s.command(t, 4, "/bug_status "+id+" completed"), "COMPLETED")
	s.command(t, 5, "/bug-reply "+id+" 完成後重開")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND status='COMPLETED' AND developer_reply='完成後重開'", id)
	require.Contains(t, s.command(t, 6, "/bug_status "+id+" open"), "OPEN")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND status='OPEN' AND developer_reply='完成後重開'", id)
	s.clk.Advance(time.Minute)
	s.command(t, 7, "/bug_reply "+id+" 完成後重開")
	for i, cmd := range []string{"/bug_status " + id[:8] + " completed", "/bug_reply " + id[:8] + " 錯誤", "/bug_reply " + id + "   ", "/bug_status " + id + " other", "/bug_reply " + id + " " + strings.Repeat("回", 2001)} {
		require.Contains(t, s.command(t, int64(8+i), cmd), "用法")
	}
	s.requireGuildCount(t, 1, `SELECT count(*) FROM moderation.bug_reports
		WHERE id=$1 AND status='OPEN' AND developer_reply='完成後重開' AND updated_at=$2`, id, s.clk.Now().Add(-time.Minute))
	require.Contains(t, s.command(t, 13, "/bug_status "+uuid.NewString()+" open"), "找不到")
	require.Contains(t, s.command(t, 14, "/bug_reply "+uuid.NewString()+" 不存在"), "找不到")
	s.requireGuildCount(t, 14, "SELECT count(*) FROM moderation.telegram_updates")
}
