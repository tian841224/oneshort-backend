// Package clock 是 main 以外唯一取得「現在時間」的地方。
//
// 用途：domain 與 app 層不能直接呼叫 time.Now()，要透過注入的 Clock（或 now 參數）取得時間。
// 這樣測試時可以換成假時鐘，精準控制「現在幾點」。
package clock

import "time"

// Clock 回傳目前的 UTC 時間。
type Clock interface {
	Now() time.Time
}

// System 是正式環境用的時鐘（真實時間）。
type System struct{}

// Now 回傳目前的 UTC 時間。
func (System) Now() time.Time { return time.Now().UTC() }
