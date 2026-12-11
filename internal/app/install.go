package app

import (
	"errors"

	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

func (a *App) runInstallCheck(request Request, source config.Source, envelope contract.Envelope) (contract.Envelope, int) {
	switch source.Identity.State {
	case "absent":
		return installCompatible(envelope, a.Secrets.ID(), nil)
	case "host_mismatch":
		if hasConfigDiagnostic(source.Identity, "config_host_not_enrolled") {
			return installCompatible(envelope, a.Secrets.ID(), nil)
		}
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "install admission refuses a host-mismatched prescription", contract.ConfigStateDetails(source.Identity))
	case "ready":
	default:
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "install admission requires a readable prescription source or an unenrolled host", contract.ConfigStateDetails(source.Identity))
	}
	if source.Identity.Source == nil {
		return envelope, envelope.Fail(contract.ExitConfig, "config_not_ready", "install admission cannot treat a configured source without a path as unenrolled", contract.ConfigStateDetails(source.Identity))
	}
	prescription, _, err := secretconfig.Load(*source.Identity.Source, envelope.Host.ID, a.Now())
	if err != nil {
		var configErr *secretconfig.Error
		if errors.As(err, &configErr) && configErr.Code == "secrets_config_missing" {
			return installCompatible(envelope, a.Secrets.ID(), nil)
		}
		return secretConfigFailure(envelope, err)
	}
	now := a.Now()
	results := make([]map[string]any, 0, len(prescription.References))
	unsupported := make([]map[string]any, 0)
	for _, ref := range secretconfig.SortedReferences(prescription) {
		supported := secrets.SupportsBacking(secrets.CapabilitiesFor(a.Secrets, ref, now), ref.Backing)
		results = append(results, map[string]any{"name": ref.Name, "backing": ref.Backing, "supported": supported})
		if !supported {
			unsupported = append(unsupported, map[string]any{"name": ref.Name, "backing": ref.Backing})
		}
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "install compatibility was evaluated"); changed {
		return envelope, exit
	}
	if len(unsupported) > 0 {
		return envelope, envelope.Fail(contract.ExitRefusal, "install_secret_backing_unsupported", "candidate cannot support one or more prescribed secret backings", map[string]any{"references": unsupported})
	}
	return installCompatible(envelope, a.Secrets.ID(), results)
}

func installCompatible(envelope contract.Envelope, adapter string, references []map[string]any) (contract.Envelope, int) {
	if references == nil {
		references = []map[string]any{}
	}
	envelope.Result = map[string]any{"provenance": provenance(), "compatible": true, "adapter": adapter, "references": references}
	return envelope, contract.ExitOK
}

func hasConfigDiagnostic(identity contract.Config, code string) bool {
	for _, diagnostic := range identity.Diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}
