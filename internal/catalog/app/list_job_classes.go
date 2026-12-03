// 用途：查詢用例 ListJobClasses，GET /catalog/job-classes 用來列出所有職業。

package app

import "context"

// ListJobClasses 依職業代碼順序回傳所有職業。
func (s *Service) ListJobClasses(ctx context.Context) ([]JobClassView, error) {
	jobs, err := s.store.ListJobClasses(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	out := make([]JobClassView, len(jobs))
	for i, j := range jobs {
		out[i] = JobClassView{ID: j.ID, Name: j.Name}
	}
	return out, nil
}
