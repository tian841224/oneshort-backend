// 用途：開發環境專用 HTTP 端點（POST /dev/sessions），僅在允許的本機環境掛載。

package identity

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// DevRoutes 回傳開發環境專用路由；組裝根只在 local 環境掛載。
func (m *Module) DevRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodPost, Path: "/dev/sessions", Access: httpx.AccessPublic, Handler: m.handleCreateDevSession,
			Request: devSessionRequest{}, Response: devSessionResponse{}, SessionChanged: true,
		},
	}
}

type devSessionRequest struct {
	Code       *string `json:"code" binding:"required" contract:"minLength=1,maxLength=8" doc:"伺服器去掉前後空白後必須是 1 到 8 個半形英數字，小寫字母會轉成大寫。"`
	Name       *string `json:"name" contract:"minLength=1,maxLength=20" doc:"省略時用預設值，有給時依訪客規則檢查。名稱長度以原始輸入的字元數計算，上限 20 字；去掉前後空白後不能是空的，儲存的是去掉前後空白後的值。"`
	JobClassID *int16  `json:"job_class_id" contract:"minimum=0" doc:"省略時用預設值，有給時依訪客規則檢查。必須是存在的職業。"`
	Level      *int    `json:"level" contract:"minimum=1,maximum=200" doc:"省略時用預設值，有給時依訪客規則檢查。"`
	IsAdmin    *bool   `json:"is_admin"`
}

type devSessionResponse struct {
	Account   meAccount               `json:"account"`
	Character quickLoginCharacterItem `json:"character"`
}

// handleCreateDevSession 處理 POST /dev/sessions：免 PIN 核發測試會員 session cookie。
func (m *Module) handleCreateDevSession(c *gin.Context) error {
	var req devSessionRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.CreateDevSession(ctx, principal.From(ctx), CreateDevSessionInput{
		Code:       *req.Code,
		Name:       req.Name,
		JobClassID: req.JobClassID,
		Level:      req.Level,
		IsAdmin:    req.IsAdmin,
		UserAgent:  c.Request.UserAgent(),
		IP:         httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	httpx.SetSessionCookie(c, out.Token, out.CookieMaxAge)
	c.Header(httpx.SessionChangedHeader, "changed")
	c.JSON(http.StatusOK, devSessionResponse{
		Account: meAccount{ID: out.AccountID, Kind: AccountKind(out.Kind), IsAdmin: out.IsAdmin},
		Character: quickLoginCharacterItem{
			characterItem: characterItem{
				ID: out.Character.ID, Name: out.Character.Name,
				JobClassID: out.Character.JobClassID, Level: out.Character.Level,
			},
			Code: out.Character.Code,
		},
	})
	return nil
}
