// 用途：整合測試用的 Fetcher。測試不連外部圖床，改以 Set 指定每個連結的結果。

package imagefetch

import (
	"context"
	"sync"
)

// Fake 依連結回傳預先設定的結果；沒有設定的連結視為讀不到。仍先檢查連結格式，與正式版一致。
type Fake struct {
	mu      sync.Mutex
	results map[string]fakeResult
	calls   map[string]int
}

type fakeResult struct {
	img Image
	err error
}

// NewFake 建立空的 Fake。
func NewFake() *Fake {
	return &Fake{results: map[string]fakeResult{}, calls: map[string]int{}}
}

// Set 指定連結讀取成功時的圖片。
func (f *Fake) Set(rawURL string, img Image) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[rawURL] = fakeResult{img: img}
}

// Fail 指定連結讀取時回傳的錯誤，例如 ErrTooLarge。
func (f *Fake) Fail(rawURL string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[rawURL] = fakeResult{err: err}
}

// Calls 回傳連結被讀取的次數。
func (f *Fake) Calls(rawURL string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[rawURL]
}

// Fetch 實作 Fetcher。
func (f *Fake) Fetch(_ context.Context, rawURL string) (Image, error) {
	if err := CheckURL(rawURL); err != nil {
		return Image{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[rawURL]++
	r, ok := f.results[rawURL]
	if !ok {
		return Image{}, ErrUnreadable
	}
	return r.img, r.err
}
