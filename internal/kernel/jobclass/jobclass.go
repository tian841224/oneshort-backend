// Package jobclass 定義席位職業條件的比對規則，供 party 與 guild 共用。
package jobclass

import "slices"

// Matches 回報職業 job 是否符合席位的職業條件 allowed：條件是 OR 關係，空條件代表不限職業。
func Matches(allowed []int16, job int16) bool {
	return len(allowed) == 0 || slices.Contains(allowed, job)
}
