package app

import "context"

// ListJobClasses returns every job class ordered by id.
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
