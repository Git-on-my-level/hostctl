# m5 managed-files mutation and reversal findings

The second recorded headed-Darwin mutation window is complete and qualifying.
It supersedes the first window only in evidence detail; the first bundle is
retained and also ended safely.

- The committed external driver froze one 15-minute plan for a synthetic target
  under `/tmp`; none of the 11 active user links was changed.
- The dry run reported one `would_apply` action and explicitly reported no
  mutation.
- The first forward run installed the exact prescribed absolute symlink and
  durably recorded `applied`.
- Reverse restored exact prior absence and durably recorded `reversed`.
- The same frozen plan then moved forward a second time only from that recorded
  reversed state, and the cleanup reverse restored absence again.
- The raw evidence sidecar carries selected result objects for all five calls,
  including plan digest, direction, mutation boolean, action, operation, and
  result. It records zero observed secret values.
- After cleanup the target was absent, the durable receipt was `reversed`, all
  nine direct status fields agreed with independent filesystem observation, and
  the structural storage-inventory digest was unchanged.
- The first bundle used a compact lifecycle summary. It remains committed so an
  earlier successful window is not erased merely because the later evidence is
  stronger.

This accepts M9's bounded mutation mechanism on the headed reference host. It
does not extend the class to credential loaders, hooks, workspace routing,
directories, copies, templating, packages, or supervisor units.
