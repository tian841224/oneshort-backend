// 用途：登記即時事件與通知 payload 中以 string 表示的列舉欄位，契約改引用業務模組的列舉型別。
// events 與 messaging 不能引用業務模組，所以列舉值的來源在這裡對應；欄位或型別改名時匯出失敗。

package main

import (
	"reflect"

	"github.com/tian841224/oneshort-backend/internal/events"
	guilddomain "github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	partydomain "github.com/tian841224/oneshort-backend/internal/party/domain"
)

func payloadFieldEnums() map[fieldRef]reflect.Type {
	return map[fieldRef]reflect.Type{
		{reflect.TypeFor[events.NotificationCreated](), "Type"}:        reflect.TypeFor[messaging.NotificationType](),
		{reflect.TypeFor[events.PartyStatusChanged](), "Status"}:       reflect.TypeFor[partydomain.Status](),
		{reflect.TypeFor[events.PartyIdleWarning](), "Stage"}:          reflect.TypeFor[partydomain.IdleStage](),
		{reflect.TypeFor[events.PartyClosed](), "CloseReason"}:         reflect.TypeFor[partydomain.CloseReason](),
		{reflect.TypeFor[events.GuildMemberRoleChanged](), "Role"}:     reflect.TypeFor[guilddomain.Role](),
		{reflect.TypeFor[events.GuildJoinRequestReviewed](), "Status"}: reflect.TypeFor[guilddomain.JoinRequestDecision](),

		{reflect.TypeFor[messaging.PartyApplicationCancelledData](), "Reason"}: reflect.TypeFor[partydomain.AutoCancelReason](),
		{reflect.TypeFor[messaging.PartyMemberLeftData](), "Reason"}:           reflect.TypeFor[partydomain.LeaveReason](),
		{reflect.TypeFor[messaging.PartyClosedData](), "CloseReason"}:          reflect.TypeFor[partydomain.CloseReason](),
		{reflect.TypeFor[messaging.PartyIdleWarningData](), "Stage"}:           reflect.TypeFor[partydomain.IdleStage](),
		{reflect.TypeFor[messaging.GuildJoinRequestReviewedData](), "Status"}:  reflect.TypeFor[guilddomain.JoinRequestDecision](),
	}
}
