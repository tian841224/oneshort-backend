// 用途：解析 WebSocket 客戶端操作並回覆 ack 與錯誤。

package realtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"

	"github.com/coder/websocket"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// ClientFrame 是客戶端操作的外層欄位；subscribe、unsubscribe 只有這些欄位，
// 其他操作（例如 chat.send）在同一層另帶各自的欄位。
type ClientFrame struct {
	Op   string `json:"op"`
	Ref  string `json:"ref"`
	Room string `json:"room"`
}

// AckFrame 是操作成功的回覆，以 Ref 對應客戶端的操作；Data 依操作而定。
type AckFrame struct {
	Op   string          `json:"op"`
	Ref  string          `json:"ref,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// ErrorFrame 是操作失敗的回覆，Code 是錯誤碼，RetryAfter 是限流時的等待秒數。
type ErrorFrame struct {
	Op         string `json:"op"`
	Ref        string `json:"ref,omitempty"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	RetryAfter int    `json:"retry_after,omitempty"`
}

func (g *Gateway) readLoop(c *clientConn) {
	for {
		msgType, raw, err := c.ws.Read(c.ctx)
		if err != nil {
			c.recordCloseFromErr(err)
			return
		}
		if c.closeCode.Load() != 0 {
			return
		}
		var frame ClientFrame
		valid := msgType == websocket.MessageText && json.Unmarshal(raw, &frame) == nil && frame.Op != ""
		if len(raw) > MaxFrameBytes {
			_, guildRoom := ParseGuildRoom(frame.Room)
			if !valid || frame.Op != "chat.send" || !guildRoom || !c.getPrincipal().IsMember() {
				c.closeWith(websocket.StatusMessageTooBig, "訊息超過長度限制")
				return
			}
		}
		if !valid {
			g.sendError(c, frame.Ref, apperr.ErrValidation)
			continue
		}
		switch frame.Op {
		case "subscribe":
			g.handleSubscribe(c, frame)
		case "unsubscribe":
			g.handleUnsubscribe(c, frame)
		default:
			g.handleClientOp(c, frame, raw)
		}
	}
}

func (g *Gateway) handleClientOp(c *clientConn, frame ClientFrame, raw json.RawMessage) {
	handler, ok := g.opHandlers[frame.Op]
	if !ok {
		g.sendError(c, frame.Ref, apperr.ErrValidation)
		return
	}
	p := c.getPrincipal()
	if !p.HasSession() {
		g.sendError(c, frame.Ref, apperr.ErrSessionRequired)
		return
	}

	if class := handler.RateLimitClass(raw); class != "" && g.limiter != nil {
		dec, err := g.limiter.Allow(c.ctx, class, "a:"+p.AccountID.String())
		if err != nil {
			g.sendError(c, frame.Ref, err)
			return
		}
		if !dec.Allowed {
			g.sendError(c, frame.Ref, apperr.ErrRateLimited.WithRetryAfter(dec.RetryAfter))
			return
		}
	}

	p, err := g.verifySession(c, p)
	if err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	opCtx, cancel := context.WithTimeout(c.ctx, clientOpTimeout)
	data, err := handler.Handle(opCtx, p, raw)
	cancel()
	if err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	g.sendAck(c, frame.Ref, data)
}

// verifySession 在執行操作前重新解析 session，撤銷通知漏掉時仍能擋下操作。
// session 已失效就關閉連線；暫時無法驗證時只拒絕這次操作，保留連線供稍後重試。
func (g *Gateway) verifySession(c *clientConn, p principal.Principal) (principal.Principal, error) {
	fresh, err := g.resolver.Resolve(c.ctx, c.sessionToken)
	if err != nil {
		return principal.Principal{}, err
	}
	if fresh.AccountID != p.AccountID || fresh.SessionID != p.SessionID {
		c.closeWith(CloseSessionRevoked, "工作階段已失效")
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	return fresh, nil
}

func (g *Gateway) sendAck(c *clientConn, ref string, data json.RawMessage) {
	b, err := json.Marshal(AckFrame{Op: "ack", Ref: ref, Data: data})
	if err != nil {
		return
	}
	g.enqueueToConn(c, outboundFrame{payload: b})
}

func (g *Gateway) sendError(c *clientConn, ref string, err error) {
	ae, ok := apperr.As(err)
	if !ok || ae.Kind == apperr.KindInternal {
		g.logger.ErrorContext(c.ctx, "WebSocket 操作失敗", slog.Any("error", err))
		ae = apperr.ErrInternal
	}
	frame := ErrorFrame{
		Op:      "error",
		Ref:     ref,
		Code:    ae.Code,
		Message: ae.Message,
	}
	if ae.RetryAfter > 0 {
		frame.RetryAfter = max(1, int(math.Ceil(ae.RetryAfter.Seconds())))
	}
	b, merr := json.Marshal(frame)
	if merr != nil {
		return
	}
	g.enqueueToConn(c, outboundFrame{payload: b})
}
