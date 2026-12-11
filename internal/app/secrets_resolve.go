package app

import (
	"github.com/Git-on-my-level/hostctl/internal/config"
	"github.com/Git-on-my-level/hostctl/internal/contract"
	"github.com/Git-on-my-level/hostctl/internal/secrets"
	secretconfig "github.com/Git-on-my-level/hostctl/internal/secrets/config"
)

func (a *App) runSecretResolve(request Request, source config.Source, envelope contract.Envelope, prescription *secretconfig.Config) (contract.Envelope, int) {
	ref, ok := prescription.References[request.SecretRef]
	if !ok {
		return envelope, envelope.Fail(contract.ExitConfig, "secret_reference_unknown", "secret reference is not prescribed", map[string]any{"reference": request.SecretRef})
	}
	route, err := secrets.ConsumptionRoute(ref)
	if err != nil {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_consumption_unavailable", "backing has no native consumption route", map[string]any{"reference": ref.Name})
	}
	set := secrets.CapabilitiesFor(a.Secrets, ref, a.Now())
	if err := contract.ValidateCapabilities(set, contract.SecretBaselines, a.Now()); err != nil {
		return envelope, envelope.Fail(contract.ExitOperational, "secret_capability_schema_invalid", "invalid native capability projection", nil)
	}
	presence, presenceErr := a.Secrets.Presence(ref)
	capability, exists := set["secret_get"]
	assurance := a.Secrets.Assurance(ref)
	available := exists && (capability.Status == "supported" || capability.Status == "degraded") && capability.Executable && presenceErr == nil && presence.State == "present_unread" && len(unmetRequirements(assurance, ref.Require)) == 0
	if ref.Backing == "hardware_sealed" {
		hardware, ok := assurance["hardware_backed"]
		available = available && ok && hardware.Value == true && (hardware.Basis == "probe" || hardware.Basis == "implementation")
	}
	creation := ref.CreatePolicy
	if creation == "" {
		creation = "attended"
	}
	envelope.Result = map[string]any{
		"reference": ref.Name, "semantic_reference": "hostctl://secrets/" + ref.Name, "backing": ref.Backing,
		"presence": presence.State, "available": available, "value_read": false, "route": route, "assurance": assurance,
		"create_policy": creation, "overwrite_requires_attended_assertion": true,
		"persistence": "host_local", "machine_loss_recovery": "not_managed",
		"contract": "Resolve only returns native selectors. Consume output outside model context. Native reads bypass hostctl access journaling; re-check provider state at execution.",
	}
	if exit, changed := a.confirmConfigUnchanged(&envelope, request, source, "native secret selectors were resolved"); changed {
		return envelope, exit
	}
	if !available {
		return envelope, envelope.Fail(contract.ExitRefusal, "secret_consumption_unavailable", "native credential consumption is absent, unavailable, or lacks required assurance; no value was read", map[string]any{"reference": ref.Name})
	}
	return envelope, contract.ExitOK
}
