package httpx

import (
	"fmt"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// Access is the coarse access level of a route. Every route declares one; it must match
// x-access of the same operation in api/openapi.yaml (checked by internal/app tests).
type Access string

const (
	AccessPublic  Access = "public"
	AccessSession Access = "session"
	AccessMember  Access = "member"
	AccessAdmin   Access = "admin"
)

// HandlerFunc is a Gin handler that returns its error instead of writing it, so every
// failure is rendered by ErrorWriter as problem+json (AGENTS.md rule 12).
type HandlerFunc func(c *gin.Context) error

// Route is one API operation. Path uses Gin syntax relative to the API prefix,
// e.g. "/parties/:partyId".
type Route struct {
	Method  string
	Path    string
	Access  Access
	Handler HandlerFunc
}

// NewEngine returns a Gin engine with problem+json 404/405 responses and no debug output.
// Middlewares must be added with Use before routes are registered.
func NewEngine(ew ErrorWriter) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	e := gin.New()
	e.HandleMethodNotAllowed = true
	e.RedirectTrailingSlash = false
	e.RedirectFixedPath = false
	// Client addresses come from ClientIP (docs/framework/07 §6), never from Gin.
	_ = e.SetTrustedProxies(nil)
	e.NoRoute(func(c *gin.Context) { ew.Abort(c, apperr.ErrRouteNotFound) })
	e.NoMethod(func(c *gin.Context) { ew.Abort(c, apperr.ErrMethodNotAllowed) })
	return e
}

// Mount registers routes on group. Each route first checks its access level, then runs
// the handler and renders a returned error.
func Mount(group gin.IRoutes, ew ErrorWriter, routes []Route) error {
	for _, rt := range routes {
		if err := validAccess(rt.Access); err != nil {
			return fmt.Errorf("httpx: %s %s: %w", rt.Method, rt.Path, err)
		}
		if rt.Handler == nil {
			return fmt.Errorf("httpx: %s %s: nil handler", rt.Method, rt.Path)
		}
		group.Handle(rt.Method, rt.Path, requireAccess(rt.Access, ew), handle(rt.Handler, ew))
	}
	return nil
}

func validAccess(a Access) error {
	switch a {
	case AccessPublic, AccessSession, AccessMember, AccessAdmin:
		return nil
	default:
		return fmt.Errorf("invalid access %q", a)
	}
}

func requireAccess(a Access, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := CheckAccess(a, principal.From(c.Request.Context())); err != nil {
			ew.Abort(c, err)
			return
		}
		c.Next()
	}
}

func handle(h HandlerFunc, ew ErrorWriter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := h(c); err != nil {
			ew.Abort(c, err)
		}
	}
}

// CheckAccess applies the coarse access level. Resource-level authorization stays in
// each module's domain policy (docs/framework/07 §1).
func CheckAccess(a Access, p principal.Principal) error {
	switch a {
	case AccessPublic:
		return nil
	case AccessSession:
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
	case AccessMember:
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
		if !p.IsMember() {
			return apperr.ErrMemberRequired
		}
	case AccessAdmin:
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
		if !p.IsAdmin {
			return apperr.ErrAdminRequired
		}
	default:
		return apperr.ErrInternal.WithCause(fmt.Errorf("unknown access %q", a))
	}
	return nil
}
