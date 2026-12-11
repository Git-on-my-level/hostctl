package app

import "github.com/Git-on-my-level/hostctl/internal/contract"

func (a *App) storageHumanGate() map[string]any {
	status, reason := "unavailable", "class_apply is unavailable or its capability proof could not be validated"
	observation, err := a.Storage.Observe()
	if err == nil {
		set := a.Storage.Capabilities(&observation, nil, a.Now())
		if contract.ValidateCapabilities(set, contract.StorageBaselines, a.Now()) == nil {
			if capability, ok := set["class_apply"]; ok && capability.Status == "supported" && capability.Executable {
				status = "required"
				reason = "class_apply is supported; review-eligible work still requires its prescribed acknowledgement. Auto eligibility is separate; plan digests are integrity bindings, not human signatures."
			}
		}
	}
	return map[string]any{"id": "storage_destructive_approval", "status": status, "reason": reason, "evidence": "class_apply-capability"}
}
