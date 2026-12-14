# Security Policy

> This is the canonical (English) version. Spanish version:
> [`SECURITY.es.md`](SECURITY.es.md) — the English version prevails in case of discrepancy.

## Supported versions

| Version | Support |
|---|---|
| latest stable release (`main` branch) | security fixes |
| older versions | unsupported; upgrade to the latest |

## Reporting a vulnerability

All reports are handled **privately**.

1. **Do not open a public issue** if it describes an exploitable flaw.
2. Use [private Security Advisories](https://github.com/juansoler/bdr/security/advisories/new)
   ("Report a vulnerability") or write to the contact address on the repository profile.
3. Include: affected version, operating system, estimated impact and reproduction
   steps or a PoC. Attach logs with secrets redacted.

We commit to responding within 72 hours and to keeping the reporter informed
throughout the process. We publish the advisory (with credit unless otherwise
requested) once a fixed version exists.

## Scope

In scope: the **bdr-control** server, the **bdr-agent** and the project's **rescue ISO**.

- Admin API and agent endpoints (enrollment, mTLS, sessions, TOTP).
- Generated installers (embedded tokens), self-update and signature verification.
- Web panel (XSS, injection, CSRF, token leakage).
- Encryption at rest of secrets and key custody.

## Out of scope

- Vulnerabilities in upstream Kopia or Proxmox Backup Server (PBS) themselves;
  report those to their respective projects.
- Deployments running `--insecure-agents`, plain HTTP without TLS, or a `.env`
  file without proper permissions.
- Credential exposure in third-party repositories (misconfigured NAS/S3).
- Attacks requiring prior root access to the agent or server host.
- Absence of Authenticode/Apple signing (documented limitation of the project,
  which holds no distribution certificates).

## Deployment good practices (summary)

- Keep `BDR_SECRET_KEY` in external custody; without it, encrypted secrets cannot be recovered.
- Put the panel behind TLS (Caddy or another proxy): the plaintext admin API on localhost only.
- Keep agent mTLS enabled (it is the default); `--insecure-agents` only during a transition.
- Review `deploy/PRODUCTION.md` §8 before going live.
