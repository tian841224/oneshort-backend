// 用途：私訊房間管理與歷史查詢的 HTTP 入口。
package messaging

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type openDirectRequest struct {
	CharacterID string `json:"character_id" binding:"required,uuid"`
}
type directURI struct {
	RoomID string `uri:"roomId" binding:"required,uuid"`
}
type readDirectRequest struct {
	MessageID string `json:"message_id" binding:"required,max=19" contract:"pattern=^[1-9][0-9]{0,18}$" doc:"正整數，不能有前導零。"`
}

func directID(c *gin.Context) (uuid.UUID, error) {
	var uri directURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(uri.RoomID)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, apperr.ErrValidation
	}
	return id, nil
}

func parseDirectPeer(c *gin.Context) (uuid.UUID, error) {
	var req openDirectRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(req.CharacterID)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, apperr.ErrValidation
	}
	return id, nil
}

func (m *Module) handleOpenDirect(c *gin.Context) error {
	peer, err := parseDirectPeer(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	room, err := m.openDirect(ctx, principal.From(ctx), peer)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, room)
	return nil
}

func (m *Module) handleDirectReplay(c *gin.Context) error {
	peer, err := parseDirectPeer(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	return m.authorizeDirectReplay(ctx, principal.From(ctx), peer)
}

func (m *Module) handleLeaveDirect(c *gin.Context) error {
	id, err := directID(c)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.leaveDirect(ctx, principal.From(ctx), id); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleMarkDirectRead(c *gin.Context) error {
	id, err := directID(c)
	if err != nil {
		return err
	}
	var req readDirectRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	mid, err := strconv.ParseInt(req.MessageID, 10, 64)
	if err != nil || mid <= 0 || strconv.FormatInt(mid, 10) != req.MessageID {
		return apperr.ErrValidation
	}
	ctx := c.Request.Context()
	if err := m.markDirectRead(ctx, principal.From(ctx), id, mid); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (m *Module) handleListDirect(c *gin.Context) error {
	var q pageQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[directCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	result, err := m.listDirect(ctx, principal.From(ctx), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, result)
	return nil
}

func (m *Module) handleDirectHistory(c *gin.Context) error {
	id, err := directID(c)
	if err != nil {
		return err
	}
	var q pageQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[directMessageCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	result, err := m.directHistory(ctx, principal.From(ctx), id, req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, result)
	return nil
}
