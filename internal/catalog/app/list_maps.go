package app

import "context"

// ListMaps returns every visible map in display order (query use case: no transaction).
func (s *Service) ListMaps(ctx context.Context) ([]MapView, error) {
	maps, err := s.store.ListVisibleMaps(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	out := make([]MapView, len(maps))
	for i, m := range maps {
		out[i] = MapView{ID: m.ID, Code: m.Code, Region: m.Region, Name: m.Name}
	}
	return out, nil
}
