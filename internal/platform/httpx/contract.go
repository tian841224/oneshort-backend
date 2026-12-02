package httpx

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// Access is the coarse access level of an operation (x-access in api/openapi.yaml).
type Access string

const (
	AccessPublic  Access = "public"
	AccessSession Access = "session"
	AccessMember  Access = "member"
	AccessAdmin   Access = "admin"
)

// Contract enforces api/openapi.yaml at runtime: route matching, x-access and request
// validation. Every operation must declare a valid x-access (checked at startup).
type Contract struct {
	prefix string
	router routers.Router
	ew     ErrorWriter
}

// NewContract builds the contract middleware for the spec served under prefix (e.g. "/api/v3").
func NewContract(doc *openapi3.T, prefix string, ew ErrorWriter) (*Contract, error) {
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			if _, err := accessOf(op); err != nil {
				return nil, fmt.Errorf("contract: %s %s: %w", method, path, err)
			}
		}
	}
	r, err := gorillamux.NewRouter(doc)
	if err != nil {
		return nil, fmt.Errorf("contract: router: %w", err)
	}
	return &Contract{prefix: prefix, router: r, ew: ew}, nil
}

func accessOf(op *openapi3.Operation) (Access, error) {
	raw, ok := op.Extensions["x-access"]
	if !ok {
		return "", errors.New("missing x-access")
	}
	s, _ := raw.(string)
	switch a := Access(s); a {
	case AccessPublic, AccessSession, AccessMember, AccessAdmin:
		return a, nil
	default:
		return "", fmt.Errorf("invalid x-access %q", s)
	}
}

// Middleware applies the contract to requests under the prefix; other paths pass through.
func (c *Contract) Middleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != c.prefix && !strings.HasPrefix(r.URL.Path, c.prefix+"/") {
				next.ServeHTTP(w, r)
				return
			}
			route, params, err := c.router.FindRoute(r)
			switch {
			case errors.Is(err, routers.ErrMethodNotAllowed):
				c.ew.Write(w, r, apperr.ErrMethodNotAllowed)
				return
			case err != nil:
				c.ew.Write(w, r, apperr.ErrRouteNotFound)
				return
			}
			SetRoute(r.Context(), r.Method+" "+c.prefix+route.Path)

			access, _ := accessOf(route.Operation)
			if err := CheckAccess(access, principal.From(r.Context())); err != nil {
				c.ew.Write(w, r, err)
				return
			}

			in := &openapi3filter.RequestValidationInput{
				Request:    r,
				PathParams: params,
				Route:      route,
				Options: &openapi3filter.Options{
					MultiError:         true,
					AuthenticationFunc: openapi3filter.NoopAuthenticationFunc,
				},
			}
			if err := openapi3filter.ValidateRequest(r.Context(), in); err != nil {
				if IsBodyTooLarge(err) {
					c.ew.Write(w, r, apperr.ErrBodyTooLarge)
					return
				}
				c.ew.Write(w, r, validationError(err))
				return
			}
			next.ServeHTTP(w, r)
		})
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

// validationError turns kin-openapi errors into REQUEST_VALIDATION_FAILED with field details.
// Field messages are technical (English); clients rely on codes.
func validationError(err error) *apperr.Error {
	var fields []apperr.FieldError
	var collect func(error)
	collect = func(e error) {
		// Only flatten a top-level MultiError: a RequestError may wrap its own MultiError
		// of schema errors, and descending into it would lose the parameter name.
		if multi, ok := e.(openapi3.MultiError); ok { //nolint:errorlint // only the top level is flattened, see above
			for _, m := range multi {
				collect(m)
			}
			return
		}
		f := apperr.FieldError{Field: "request", Code: apperr.CodeRequestValidationFailed, Message: e.Error()}
		var re *openapi3filter.RequestError
		if errors.As(e, &re) {
			switch {
			case re.Parameter != nil:
				f.Field = re.Parameter.Name
			case re.RequestBody != nil:
				f.Field = "body"
			}
			if re.Err != nil {
				f.Message = re.Err.Error()
			}
		}
		fields = append(fields, f)
	}
	collect(err)
	return apperr.ErrValidation.WithCause(err).WithFields(fields...)
}
