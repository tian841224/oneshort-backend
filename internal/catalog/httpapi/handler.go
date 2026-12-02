// Package httpapi implements catalog's part of apigen.StrictServerInterface.
// Handlers only convert types and call app: no business decisions, no database access.
package httpapi

import (
	"context"

	"github.com/tian841224/oneshort-server/internal/apigen"
	"github.com/tian841224/oneshort-server/internal/catalog/app"
)

// cacheControl is catalog-only: reference data may be cached publicly for 5 minutes.
// Every other module keeps the default no-store (docs/framework/05 §9).
const cacheControl = "public, max-age=300"

// Handler serves the catalog operations.
type Handler struct {
	svc *app.Service
}

// NewHandler builds the handler.
func NewHandler(svc *app.Service) *Handler { return &Handler{svc: svc} }

// ListMaps implements GET /catalog/maps.
func (h *Handler) ListMaps(ctx context.Context, _ apigen.ListMapsRequestObject) (apigen.ListMapsResponseObject, error) {
	maps, err := h.svc.ListMaps(ctx)
	if err != nil {
		return nil, err
	}
	return apigen.ListMaps200JSONResponse{
		Body:    toMapList(maps),
		Headers: apigen.ListMaps200ResponseHeaders{CacheControl: ptr(cacheControl)},
	}, nil
}

// ListRaidTargets implements GET /catalog/raid-targets.
func (h *Handler) ListRaidTargets(ctx context.Context, req apigen.ListRaidTargetsRequestObject) (apigen.ListRaidTargetsResponseObject, error) {
	targets, err := h.svc.ListRaidTargets(ctx, listRaidTargetsInputFrom(req))
	if err != nil {
		return nil, err
	}
	return apigen.ListRaidTargets200JSONResponse{
		Body:    toRaidTargetList(targets),
		Headers: apigen.ListRaidTargets200ResponseHeaders{CacheControl: ptr(cacheControl)},
	}, nil
}

// ListJobClasses implements GET /catalog/job-classes.
func (h *Handler) ListJobClasses(ctx context.Context, _ apigen.ListJobClassesRequestObject) (apigen.ListJobClassesResponseObject, error) {
	jobs, err := h.svc.ListJobClasses(ctx)
	if err != nil {
		return nil, err
	}
	return apigen.ListJobClasses200JSONResponse{
		Body:    toJobClassList(jobs),
		Headers: apigen.ListJobClasses200ResponseHeaders{CacheControl: ptr(cacheControl)},
	}, nil
}

func ptr[T any](v T) *T { return &v }
