# Headless Darwin file backend verification

Implementation: 0085b39; native artifact headless-dev SHA256 568e6a2a77ac179b08a74cfeb53237a4e4e58905f95d1b394e5f49f71e7dffcc. `make ci` passed on macOS with the Linux Docker suite; native CGO release check passed.

Final committed-recipe comparison: ../comparison/m1-headless-file-20260907-final.bundle.json. All three platform metadata comparisons agree. Synthetic unattended create, no-clobber refusal, independent-process exact native readback, audited doctor, insecure-mode refusal, and exact fixture cleanup passed.

Two unsuccessful recorder windows are retained. The first became dirty by recording into the configuration checkout; the second identified an undeclared live APFS backing-pool free-space counter. The recipe was amended and committed before the final run; identities and total capacities remained compared. No comparison uses a real credential.

Keychain admission stays delegated to its native session checks; sealed backing is unavailable on Darwin. The file backing is explicitly prescribed, owner-only, and does not claim encryption or hardware sealing. Native consumer reads are outside hostctl audit; writes and doctor reads are audited.
