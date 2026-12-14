// 用途：公會用例重新讀取資料時，若原本的判斷已失效，提示呼叫端重試。

package guild

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

// ErrJoinSettingsChanged 表示取得公會鎖後，加入方式或密碼與先前讀取的設定不同。
var ErrJoinSettingsChanged = apperr.Conflict("GUILD_JOIN_SETTINGS_CHANGED", "公會入會設定已變更，請重新申請")
