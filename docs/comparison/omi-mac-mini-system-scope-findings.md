# System-scope observer: native absence comparison

The 2026-09-08 22:02 UTC bundle is complete, with both predeclared fields
(`available`, `loaded`) equal to the native launchd observation. The owner ran
the candidate in an isolated config checkout; no installed binary, enrollment,
GUI job or system job changed. Native exit 113 established exact job absence.
The structural inventory was unchanged across the read-only window.

The recipe was committed as d9ef10b before recording. Its staged copy was
outside Git, as the bundle records; its SHA-256 matches the committed recipe:
`b57c0df39698c097d426f006cc40de051d8814673570049f73f291746edf0937`.

This proves readable system-domain absence without GUI login. It does not
prove installation, positive execution, config-source scheduling, Linux native
parity, reversal or reboot persistence. The candidate is unshipped development
code. System apply still refuses and reboot assurance remains false. Those
limits are required graduation work, not waived by the passing comparison.
