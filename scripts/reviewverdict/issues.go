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

	"github.com/tian841224/oneshort-backend/scripts/internal/reviewtext"
)

var (
	findingID = regexp.MustCompile(`^F[1-9][0-9]*$`)
	prNumber  = regexp.MustCompile(`^[1-9][0-9]*$`)
	wwwPrefix = regexp.MustCompile(`(?i)\b(www)\.`)
	issueText = strings.NewReplacer("@", "＠", "#", "＃", "<", "＜", ">", "＞", "`", "ˋ", "[", "［", "]", "］")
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
		description, err := f.issueDescription()
		if err != nil {
			return err
		}
		counts[level]++
		key := fmt.Sprintf("<!-- review-issue pr=%s id=%s -->", pr, f.ID)
		if issued[key] {
			continue
		}
		summary := plainText(f.Summary)
		title := fmt.Sprintf("[%s] %s（PR #%s %s）", f.Severity, summary, pr, f.ID)
		body := fmt.Sprintf("%s\n\n%s\n\n位置 `%s:%s`\n\n[PR #%s 的審查報告 · %s](https://github.com/%s/pull/%s#issuecomment-%d) · 提交 `%s`\n",
			key, summary+"\n\n"+description, issueText.Replace(f.File), f.Line, pr, f.ID, repo, pr, r.CommentID, head)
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

func (f reportFinding) issueDescription() (string, error) {
	const private = reviewtext.Private
	for _, value := range []string{f.Background, f.Impact, f.Recommendation, f.Verification} {
		if value == "" || utf8.RuneCountInString(value) > 300 || (value == private && f.Summary != private) {
			return "", fmt.Errorf("審查問題 %s 的公開說明不完整或格式不符", f.ID)
		}
	}
	if f.Summary == private {
		return "這項審查涉及安全性。請在本機核對下方位置並完成驗證，避免在公開討論中張貼敏感細節。", nil
	}
	return fmt.Sprintf("## 背景\n\n%s\n\n## 問題與影響\n\n%s\n\n## 建議作法\n\n%s\n\n## 驗收條件\n\n%s",
		plainText(f.Background), plainText(f.Impact), plainText(f.Recommendation), plainText(f.Verification)), nil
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

// 標題和說明中的裸網址會被 GitHub 自動連結。檔案位置已用行內程式碼包住，保留原本的句點。
func plainText(value string) string {
	value = strings.ReplaceAll(issueText.Replace(value), "://", "：//")
	return wwwPrefix.ReplaceAllString(value, "${1}．")
}
