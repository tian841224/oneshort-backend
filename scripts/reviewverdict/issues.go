// 用途：在啟用自動合併前，從最新審查報告產生尚未開單的 Low 與 Suggestion，每行一筆 GitHub Issue 請求。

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

var (
	findingID = regexp.MustCompile(`^F[1-9][0-9]*$`)
	prNumber  = regexp.MustCompile(`^[1-9][0-9]*$`)
)

func issueRequests(comments []byte, head, pr string, existing io.Reader, out io.Writer) error {
	r, err := decide(comments, head)
	if err != nil {
		return err
	}
	repo := os.Getenv("GITHUB_REPOSITORY")
	if repo == "" || !prNumber.MatchString(pr) || r.Verdict != verdictPass || r.CommentID <= 0 {
		return errors.New("無法確認 PR 與目前提交的審查報告")
	}
	issued, err := issuedMarkers(existing)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	seen := map[string]bool{}
	var requests bytes.Buffer
	enc := json.NewEncoder(&requests)
	for _, f := range r.Findings {
		if !findingID.MatchString(f.ID) || seen[f.ID] {
			return errors.New("審查問題編號不合法或重複")
		}
		seen[f.ID] = true
		if f.Status == "fixed" || f.Status == "invalid" {
			continue
		}
		level := strings.ToLower(f.Severity)
		line, err := strconv.ParseUint(f.Line, 10, 31)
		if f.Status != "open" || !contains(nonBlockingLevels, level) ||
			err != nil || line == 0 || f.File == "" || f.Summary == "" || utf8.RuneCountInString(f.Summary) > 80 {
			return fmt.Errorf("審查問題 %s 的狀態、位置或摘要不完整", f.ID)
		}
		counts[level]++
		key := fmt.Sprintf("<!-- review-issue pr=%s id=%s -->", pr, f.ID)
		if issued[key] {
			continue
		}
		title := fmt.Sprintf("[%s] %s（PR #%s %s）", f.Severity, plainText(f.Summary), pr, f.ID)
		body := fmt.Sprintf("%s\n\n%s\n\n位置 `%s:%s`\n\n[PR #%s 的審查報告 · %s](https://github.com/%s/pull/%s#issuecomment-%d) · 提交 `%s`\n",
			key, plainText(f.Summary), plainText(f.File), plainText(f.Line), pr, f.ID, repo, pr, r.CommentID, head)
		if err := enc.Encode(map[string]string{"title": title, "body": body}); err != nil {
			return err
		}
	}
	for _, level := range nonBlockingLevels {
		if total, ok := r.Counts[level]; !ok || total != counts[level] {
			return errors.New("審查報告的 Low 或 Suggestion 數量不符")
		}
	}
	_, err = requests.WriteTo(out)
	return err
}

// 只採用 bot 建立的 Issue，包含已關閉的項目。GitHub 的清單也會回傳 PR。
func issuedMarkers(existing io.Reader) (map[string]bool, error) {
	dec := json.NewDecoder(existing)
	keys := map[string]bool{}
	for pages := 0; ; pages++ {
		var page []struct {
			User struct{ Login string }
			Body string
			PR   *struct{} `json:"pull_request"`
		}
		if err := dec.Decode(&page); err != nil {
			if pages > 0 && errors.Is(err, io.EOF) {
				return keys, nil
			}
			return nil, fmt.Errorf("解析 Issue 清單：%w", err)
		}
		if page == nil {
			return nil, errors.New("缺少 Issue 清單")
		}
		for _, item := range page {
			if item.PR == nil && item.User.Login == reportAuthor {
				first, _, _ := strings.Cut(item.Body, "\n")
				keys[strings.TrimSpace(first)] = true
			}
		}
	}
}

// 模型輸出只當成文字，避免使用者提及與 Markdown 連結。
func plainText(value string) string {
	return strings.NewReplacer("@", "＠", "#", "＃", "<", "＜", ">", "＞", "`", "ˋ", "[", "［", "]", "］").Replace(value)
}
