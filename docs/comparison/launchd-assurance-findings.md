# Native launchd scheduling assurance

The integrated candidate agrees with native `launchctl` on both required
observations in the `20260908T2056` Studio and Omi bundles: the headed Studio
has an available GUI domain and loaded storage job; the logged-out Omi account
has neither. Both windows are complete with stable structural inventories.
The candidate includes upstream reclamation commit `25de63d`.

The remote recipe files are copies outside Git. Their recorded SHA-256 values
match the recipes committed before execution: Studio in `c9a16f5`, Omi in
`a6e444c`. The raw sidecars are retained alongside every bundle.

The earlier Air window is complete but unequal: no storage supervisor is
prescribed there, so native GUI-domain availability is not equivalent to an
available hostctl scheduler. It is not acceptance evidence. The first Studio
window is incomplete because the earlier candidate did not understand a newly
published prescription field, `automatic.selection_order`. The corrected
candidate integrates that published implementation; no prescription was weakened.
The earlier Omi window agreed but predates this integration.

These comparisons establish current native domain and job observation only.
They do not establish reboot persistence. GUI LaunchAgents require login, and
`will_survive_reboot` is conservatively false. The patch does not install
LaunchDaemons or alter scheduling authority. Boot-persistent headless scheduling
remains separate work requiring native installation and verification.
