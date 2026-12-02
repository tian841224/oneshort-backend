// Package principal describes who is making a request. Only the session middleware
// (and the WebSocket gateway) may put a Principal into a context.
package principal

import (
	"context"

	"github.com/google/uuid"
)

// Kind is the account kind of the caller.
type Kind string

const (
	KindAnonymous Kind = ""
	KindGuest     Kind = "GUEST"
	KindMember    Kind = "MEMBER"
)

// Principal is the resolved caller. The zero value is an anonymous caller.
type Principal struct {
	AccountID   uuid.UUID
	Kind        Kind
	CharacterID uuid.UUID // current character; may be zero for a member without characters
	IsAdmin     bool
	SessionID   uuid.UUID
}

func (p Principal) IsAnonymous() bool { return p.Kind == KindAnonymous }
func (p Principal) IsGuest() bool     { return p.Kind == KindGuest }
func (p Principal) IsMember() bool    { return p.Kind == KindMember }

// HasSession reports whether the caller is a guest or a member.
func (p Principal) HasSession() bool { return !p.IsAnonymous() }

type ctxKey struct{}

// With returns a context carrying p.
func With(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// From returns the Principal in ctx, or an anonymous Principal.
func From(ctx context.Context) Principal {
	p, _ := ctx.Value(ctxKey{}).(Principal)
	return p
}

// Resolver turns a session cookie token into a Principal. identity implements it;
// the composition root injects it into platform/httpx and platform/realtime.
type Resolver interface {
	// Resolve returns an anonymous Principal (and no error) for an unknown, expired or revoked token.
	Resolve(ctx context.Context, token string) (Principal, error)
	// Touch records session activity (throttled by the implementation).
	Touch(ctx context.Context, sessionID uuid.UUID) error
}
