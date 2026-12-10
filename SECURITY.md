# Security policy

## Reporting a vulnerability

Report vulnerabilities privately through GitHub security advisories: open the
repository's **Security** tab and choose **Report a vulnerability**. Do not
open a public issue.

Include the hostctl version (`hostctl version`), the platform, the
prescription or command involved, and the steps that reproduce the problem.

## What counts

Treat any of these as a security issue:

- hostctl deletes, overwrites, or moves data that its gates should have
  retained, or acts on a path outside the frozen plan it was given;
- a gate reports safe after an error, timeout, or ambiguous probe;
- a read-only command changes the filesystem, a supervisor unit, or a
  credential store;
- a secret value appears in an envelope, log, journal, error message, argv,
  environment, or temporary file;
- hostctl adopts, edits, or removes a supervisor unit it did not derive.

Ordinary bugs that cannot lose data or expose a secret belong in a normal
issue.
