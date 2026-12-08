# Security policy

## Supported versions

Only the latest minor release receives security fixes while Clepsydra is on v0.x.

## Reporting a vulnerability

Please do not open a public issue. Report vulnerabilities privately through [GitHub Security Advisories](https://github.com/faiqunnabil/clepsydra/security/advisories/new).

Include the affected module and version, a description of the impact, and steps or code to reproduce. You can expect an acknowledgement within 7 days. Once a fix is available, the advisory is published with credit to the reporter unless you prefer to stay anonymous.

## Scope

Issues of particular interest include:

- Client IP spoofing that bypasses trusted proxy handling in `httpgate`
- Ways to make rate limit keys collide or to exhaust memory through key cardinality
- Incorrect admission decisions that let traffic exceed a configured quota
