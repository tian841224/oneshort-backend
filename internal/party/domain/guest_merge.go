// 用途：以登入前的會員席位判斷合併時應移出的訪客角色和失效的待審申請。

package domain

import "github.com/google/uuid"

// GuestActivityPlan 保留會員原席位。CancelAt 僅包含有衝突的即時隊伍。
type GuestActivityPlan struct {
	RemoveGuest bool
	CancelAt    []uuid.UUID
}

// PlanGuestActivity 只接收佔用即時席位的隊伍與待審中的即時隊伍。收養的角色 ID 不變，仍保有未衝突的席位。
func PlanGuestActivity(member []uuid.UUID, guest uuid.UUID, adopted bool, pending []uuid.UUID) GuestActivityPlan {
	var plan GuestActivityPlan
	var occupied uuid.UUID
	multiple := false
	for _, id := range member {
		if occupied != uuid.Nil && occupied != id {
			multiple = true
		}
		occupied = id
		if guest != uuid.Nil && guest != id {
			plan.RemoveGuest = true
		}
	}
	if occupied == uuid.Nil && adopted {
		occupied = guest
	}
	if occupied != uuid.Nil {
		for _, id := range pending {
			if multiple || id != occupied {
				plan.CancelAt = append(plan.CancelAt, id)
			}
		}
	}
	return plan
}
