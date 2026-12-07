# Security Policy

## Supported versions

Security fixes are applied to the latest released version. Once formal releases are
published, please run a recent release; until then, build from the default branch or use
the image referenced by the install manifests in this repository.

| Version | Supported |
|---|---|
| latest release (or default branch before the first release) | ✅ |
| older releases | ❌ |

## Reporting a vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report them privately to the maintainers via
[GitHub security advisories](https://github.com/flytiger-eco/device-plugin-for-sail/security/advisories/new)
("Report a vulnerability"). Include:

- A description of the issue and its impact.
- Steps to reproduce or a proof of concept.
- Affected versions and any known mitigations.

We will acknowledge your report promptly and work with you on a fix and coordinated
disclosure. Please give us a reasonable time to address the issue before public disclosure.

## Scope notes

The plugin runs as a privileged DaemonSet and mounts host device nodes; it is intended to run
on trusted SAIL nodes with least-privilege RBAC (read nodes/configmaps, create events). When
evaluating reports, consider this deployment model. Issues in vendored third-party
dependencies should be reported upstream where appropriate.
