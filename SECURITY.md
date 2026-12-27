# Security Policy

## Reporting a problem

Do not open a public issue for a security problem.

Use GitHub private vulnerability reporting: open the repository **Security**
tab and click **Report a vulnerability**. You can also go to:

https://github.com/revanth0109/llm-gateway/security/advisories/new

Please include:

- what the problem is and where it is,
- steps to reproduce it,
- the effect, and any fix you suggest.

This is a small project with one maintainer. Expect an answer within 7 days.
Fixes are best effort.

## Supported versions

The latest commit on `main` gets security fixes.

## Scope

In scope:

- auth bypass, key leaks, or Admin API access without the admin key,
- virtual key hash storage and Redis migration problems,
- guardrail bypass or injection in the gateway paths,
- OIDC session or token checks.

Out of scope:

- attacks that need a valid admin key or shell access to the host,
- reports from automated scanners with no working reproduction,
- the `mock` provider and the zero-config mode (local tests only).

## Good to know

- Gateway keys from `config.yaml` and the admin key are kept in plain text in
  the config file or an environment variable. Protect those files.
- Virtual keys are stored as SHA-256 hashes. A new key value is shown once at
  creation and cannot be read again.
- The `mock` provider, the missing-config mode and the authentication-off mode
  are for local tests only. Do not expose them to a network.
