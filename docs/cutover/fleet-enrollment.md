# Fleet enrollment

Enrollment installs the same `hostctl` binary everywhere and selects one
reviewed prescription for the host. Machine-specific roots belong only in the
private config repository under `hosts/<name>/`; they are never compiled into
the binary.

## 1. Add and review the host prescription

Copy the nearest OS example in the private config repository, then change the
host binding, roots, thresholds, and validity window for the new machine. A Mac
uses a Darwin storage adapter and a Linux host uses the Linux storage adapter,
but both prescriptions use the same storage class schema. Whole-worktree roots
must be that host's actual linked-worktree roots. Do not copy another host's
`host_id`.

Keep new or destructive classes at `review`. Linux `/var/tmp` prescriptions
must retain `systemd-private-*` and in-use paths; do not schedule that class for
unattended apply.

## 2. Prove and install the binary

On a development host, run:

```sh
make ci
make release VERSION=vX.Y.Z
```

Transfer the matching release binary and `scripts/install.sh` to the target.
On the target, preview and then install it:

```sh
scripts/install.sh --binary ./hostctl_vX.Y.Z_<os>_<arch> --plan
scripts/install.sh --binary ./hostctl_vX.Y.Z_<os>_<arch>
hostctl context
```

The installer stages the candidate, runs `hostctl install check` against the
staged inode, then provisions the stable lock inodes and atomically swaps the
symlink. `--plan` runs that check read-only and creates nothing. A candidate that
lacks `install check` cannot prove compatibility and must not be activated.
Do not create an alternate lock path by hand. There is no latest-pull or
bypass flag.

## 3. Initialize the reviewed config source

```sh
hostctl config source init --remote <private-config-git-url> --ref main --plan
hostctl config source init --remote <private-config-git-url> --ref main
hostctl config source status
hostctl config lint --config <checked-out-host-directory>
```

Then run the read-only acceptance sequence:

```sh
hostctl storage doctor
hostctl storage plan
```

The host is enrolled when config status is ready and clean, doctor is healthy,
the plan contains only the reviewed host roots, and the runtime storage lock is
reported provisioned. Scheduling is a separate cutover decision: never enable
`hostctl storage auto` while another cleanup authority is enabled.

Unattended config-source convergence is a second, explicit derived unit. After
enrollment, plan and apply `config source schedule` with `install` then
`enable`. That unit invokes `hostctl config source update` against the already
recorded remote and ref. It does not enroll, pull a binary, or reset a dirty or
non-fast-forward checkout. Do not fold it into the storage-auto cutover.

Do **not** copy Host B's cutover. Another Mac or Linux box needs its own
`hosts/<name>/` file (`host_id`, roots, and if it will self-schedule, a
`supervisor.previous_authority` that names *that* host's incumbent unit and
plist/service path). `m4-air` and `pve1` can install the binary and init the
config source today; they must not apply `supervisor … cutover` until that
block exists and a recorded comparison on that host is honest. Linux
`/var/tmp` stays refused for unattended apply.

For Linux, also run `make ci` in a Linux checkout or the repository's Linux CI
container before enrollment. The existing `pve1` prescription demonstrates the
`var-tmp-aged` shape; its refusal of `systemd-private-*` and `/proc`-observed
in-use paths is part of the adapter contract, not host-specific policy.
