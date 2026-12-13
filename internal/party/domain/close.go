// 用途：依關閉原因與隊伍種類決定關團通知的收件者。

package domain

// CloseReason 是隊伍關閉後留在隊伍與事件上的原因。
type CloseReason string

const (
	CloseByLeader      CloseReason = "LEADER_CLOSED"
	CloseIdleTimeout   CloseReason = "IDLE_TIMEOUT"
	CloseLeaderExpired CloseReason = "LEADER_EXPIRED"
	CloseEmpty         CloseReason = "EMPTY"
)

// LeaderOnlyIdle 回報閒置提醒與逾時關閉是否只通知房主。
func (p Policy) LeaderOnlyIdle() bool { return p.Kind == KindQuick }

// NotifyOnClose 依關團前的帳號身分決定是否送個人通知。
func (p Policy) NotifyOnClose(reason CloseReason, leader bool) bool {
	switch reason {
	case CloseIdleTimeout:
		return leader || !p.LeaderOnlyIdle()
	case CloseByLeader, CloseLeaderExpired, CloseEmpty:
		return !leader
	default:
		return false
	}
}
