package app

import (
	"context"
	"github.com/Git-on-my-level/hostctl/internal/boundedfs"
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	storageeval "github.com/Git-on-my-level/hostctl/internal/storage/eval"
	"time"
)

func (a *App) runStorageCensus(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if source.Identity.State != "ready" || source.Storage == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "census requires a ready prescription", contract.ConfigStateDetails(source.Identity))
	}
	class, ok := source.Storage.Classes[request.Class]
	if !ok {
		return envelope, envelope.Fail(contract.ExitConfig, "storage_class_unknown", "census requires one prescribed class", map[string]any{"class": request.Class})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	roots := []storageeval.CensusRoot{}
	complete := true
	omitted := 0
	for i, root := range class.Roots {
		if i == 128 || ctx.Err() != nil {
			omitted = len(class.Roots) - i
			complete = false
			break
		}
		r := storageeval.CensusRootEntries(ctx, root, boundedfs.MaxEntries)
		roots = append(roots, r)
		complete = complete && r.Complete
	}
	envelope.Result = map[string]any{"class": request.Class, "purpose": "diagnostic_counts_not_reclaim_estimates", "complete": complete, "roots": roots, "omitted_roots": omitted}
	if !complete {
		reason := "census stopped incompletely; per-root counts cover visited entries only"
		envelope.Limits = contract.Limits{Limited: true, Reason: &reason}
		envelope.OK = false
		envelope.Errors = append(envelope.Errors, contract.Message{Code: "storage_census_incomplete", Message: reason, Details: map[string]any{}})
		return envelope, contract.ExitPartial
	}
	return envelope, contract.ExitOK
}
