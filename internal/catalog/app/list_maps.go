// 用途：查詢用例 ListMaps，GET /catalog/maps 用來列出所有地圖。

package app

import "context"

// ListMaps 依顯示順序回傳所有地圖（含隱藏地圖，由 IsHidden 標示）。
func (s *Service) ListMaps(ctx context.Context) ([]MapView, error) {
	maps, err := s.store.ListMaps(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	out := make([]MapView, len(maps))
	for i, m := range maps {
		out[i] = MapView{ID: m.ID, Code: m.Code, Region: m.Region, Name: m.Name, IsHidden: m.IsHidden}
	}
	return out, nil
}
