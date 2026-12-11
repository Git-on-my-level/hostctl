package app

import (
	"os"
	"sort"
	"time"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/lock"
	"github.com/Git-on-my-level/hostctl/internal/workspace"
)

func (a *App) runWorkspace(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	if request.Command != "workspace.status" {
		envelope.SideEffectClass = "local_operational_write"
	}
	if source.Identity.State != "ready" || source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "workspace operations require a ready prescription source", contract.ConfigStateDetails(source.Identity))
	}
	policy, err := workspace.LoadPolicy(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		return envelope, envelope.Fail(contract.ExitConfig, "workspace_config_invalid", "workspace prescription is missing or invalid", map[string]any{"error": err.Error()})
	}
	store, err := workspace.DefaultStore()
	if err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "workspace_state_unavailable", "workspace state path cannot be resolved", nil)
	}
	if request.Command == "workspace.status" {
		state, err := store.Read()
		enrolled := true
		if os.IsNotExist(err) {
			state = workspace.State{SchemaVersion: workspace.SchemaVersion, Records: map[string]workspace.Record{}}
			err = workspace.CanInitialize(policy.Root)
			enrolled = false
		}
		if err != nil {
			return envelope, envelope.Fail(contract.ExitRefusal, "workspace_state_unavailable", "workspace ownership cannot be verified", map[string]any{"error": err.Error()})
		}
		ids := make([]string, 0, len(state.Records))
		for id := range state.Records {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		records := []workspace.Record{}
		expired := 0
		var reserved int64
		for _, id := range ids {
			r := state.Records[id]
			if r.State == "active" {
				reserved += r.ReservedBytes
				expiry, _ := time.Parse(time.RFC3339Nano, r.ExpiresAt)
				if !a.Now().Before(expiry) {
					expired++
				}
			}
			if request.WorkspaceRef == "" || request.WorkspaceRef == id {
				records = append(records, r)
			}
		}
		if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "workspace ownership was inspected"); changed {
			return envelope, exit
		}
		envelope.Result = map[string]any{"enforcement": "cooperative_accounting", "hard_quota": false, "enrolled": enrolled, "root": policy.Root, "records": records, "reserved_bytes": reserved, "expired_active_leases": expired, "expiry_releases_ownership": false}
		return envelope, contract.ExitOK
	}
	held, err := lock.AcquireExclusive("storage")
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "workspace_lock_unavailable", "workspace admission shares the storage lock with reclamation", map[string]any{"error": err.Error()})
	}
	defer held.Close()
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "workspace policy was checked under the storage lock"); changed {
		return envelope, exit
	}
	var record workspace.Record
	switch request.Command {
	case "workspace.acquire":
		record, err = store.Acquire(held, policy, request.WorkspaceRef, request.Owner, request.WorkspaceBytes, a.Now())
	case "workspace.renew":
		record, err = store.Renew(held, policy, request.WorkspaceRef, request.Owner, a.Now())
	case "workspace.release":
		record, err = store.Release(held, request.WorkspaceRef, request.Owner, a.Now())
	default:
		return envelope, envelope.Fail(contract.ExitUsage, "usage_error", "unknown workspace operation", nil)
	}
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "workspace_operation_refused", "workspace operation could not safely complete", map[string]any{"error": err.Error(), "reference": request.WorkspaceRef})
	}
	envelope.Result = map[string]any{"workspace": record, "enforcement": "cooperative_accounting", "hard_quota": false, "expiry_releases_ownership": false, "cleanup": "release permits policy-governed cleanup after retention; it never deletes data"}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "workspace ownership was updated"); changed {
		return envelope, exit
	}
	return envelope, contract.ExitOK
}
