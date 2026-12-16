// 用途：線上角色名單無法讀取時，讓前端區分服務暫停與無人在線。

package stats

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var errPresenceUnavailable = apperr.Unavailable("STATS_PRESENCE_UNAVAILABLE", "暫時無法取得線上角色名單")
