package httpapi

import (
	"github.com/oapi-codegen/nullable"

	"github.com/tian841224/oneshort-server/internal/apigen"
	"github.com/tian841224/oneshort-server/internal/catalog/app"
)

// Naming: <useCase>InputFrom(request) builds app inputs; to<Thing>(view) builds response DTOs.

func listRaidTargetsInputFrom(req apigen.ListRaidTargetsRequestObject) app.ListRaidTargetsInput {
	var in app.ListRaidTargetsInput
	if req.Params.Kind != nil {
		k := string(*req.Params.Kind)
		in.Kind = &k
	}
	return in
}

// noCursor: reference data is returned in one page (docs/framework/05 §4).
func noCursor() nullable.Nullable[string] { return nullable.NewNullNullable[string]() }

func toMapList(maps []app.MapView) apigen.MapList {
	items := make([]apigen.Map, len(maps))
	for i, m := range maps {
		items[i] = apigen.Map{Id: m.ID, Code: m.Code, Region: m.Region, Name: m.Name}
	}
	return apigen.MapList{Items: items, NextCursor: noCursor()}
}

func toRaidTargetList(targets []app.RaidTargetView) apigen.RaidTargetList {
	items := make([]apigen.RaidTarget, len(targets))
	for i, t := range targets {
		items[i] = apigen.RaidTarget{Id: t.ID, Kind: apigen.RaidTargetKind(t.Kind), Name: t.Name, SortOrder: int(t.SortOrder)}
	}
	return apigen.RaidTargetList{Items: items, NextCursor: noCursor()}
}

func toJobClassList(jobs []app.JobClassView) apigen.JobClassList {
	items := make([]apigen.JobClass, len(jobs))
	for i, j := range jobs {
		items[i] = apigen.JobClass{Id: int32(j.ID), Name: j.Name}
	}
	return apigen.JobClassList{Items: items, NextCursor: noCursor()}
}
