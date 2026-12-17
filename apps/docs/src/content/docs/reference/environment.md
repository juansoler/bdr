---
title: Environment variables
description: Every environment variable of the BDR production stack — required secrets, recommended values, optional defaults and safe generation.
sidebar:
  order: 1
---

The production stack (`docker-compose.prod.yml`) is configured through the
environment variables declared in `deploy/.env`. The template
[`deploy/.env.example`](https://github.com/juansoler/bdr/blob/main/deploy/.env.example)
lists all of them: copy it, fill the empty keys with freshly generated
secrets and validate before starting anything. The same template serves the
lab stack (`docker-compose.yml`), which only requires `BDR_ADMIN_TOKEN` and
`BDR_KOPIA_PASSWORD`.

Required variables are intentionally left empty in the template: Compose
aborts with `required variable … is missing a value` and points at the one
that is missing. An example value would pass validation and start the
stack with a known secret. Generate every secret exactly once, paste it
into `.env` and keep a copy of the finished file in your secrets manager.

## How the .env file is read

Compose reads the `.env` file that sits **next to the compose file**
(`deploy/`), not the one in your working directory — and it never executes
commands inside it: a `$(openssl …)` typed by hand stays as literal text.
Generate every value with the commands below and paste the output into each
key. Shell environment variables take precedence over the `.env` file.

```bash
cd deploy
cp .env.example .env && chmod 600 .env
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
${EDITOR:-vi} .env
```

:::caution
`BDR_DB_PASSWORD` must be **hexadecimal**: it travels inside the
`postgres://user:password@db:5432` connection URL, and a `/` (which base64
can produce) breaks the URL. Keep `.env` out of Git — the template directory
ignores it — with `chmod 600`, and copy the values to your secrets manager.
:::

:::caution
Never regenerate the passwords of an already initialized stack. The
database, the Kopia repository and the encrypted secrets (TOTP, webhooks,
repository credentials) stay **bound** to the values they were created
with: changing `BDR_SECRET_KEY` or `BDR_KOPIA_PASSWORD` afterwards makes
the encrypted secrets and the repository unrecoverable.
:::

## Variable reference

### Required

| Variable | Format | Purpose |
|---|---|---|
| `BDR_ADMIN_TOKEN` | base64 · 32 bytes | Bootstrap administration token (the "panel token"). It remains as a service token for automation; humans log in with sessions + TOTP. |
| `BDR_SECRET_KEY` | base64 · 32 bytes | Master key that encrypts secrets (TOTP, webhooks, repository credentials) with AES-256-GCM. Without it the encrypted secrets are unrecoverable: keep a copy off the server. |
| `BDR_KOPIA_PASSWORD` | hex · 32 bytes | Password of the control-plane Kopia repository. `kopia-init` creates the repository with it. |
| `BDR_DB_PASSWORD` | hex · 32 bytes | PostgreSQL password. It goes inside the connection URL, so it is generated as hex only. |
| `BDR_DOMAIN` | text | Single domain for the panel, the API and agent downloads (Caddy, 80/443). |
| `BDR_PUBLIC_HOST` | text | Host the agents reach the mTLS listener on (8443): DNS name or IP. |

### Recommended

| Variable | Format | Purpose |
|---|---|---|
| `BDR_KOPIA_CONTROL_PASSWORD` | hex · 32 bytes | Password of the Kopia Repository Server control API (server profile). |
| `BDR_KOPIA_SERVER_URL` | URL | KRS URL announced to the agents. It must be reachable **from the agents**, not only from the server. |
| `BDR_KOPIA_SERVER_FP` | `sha256:<hex>` | Fingerprint of the KRS TLS certificate. It is only known after generating the certificate. |
| `BDR_ADMIN_EMAIL` | text | First panel administrator (in addition to the token). |
| `BDR_ADMIN_PASSWORD` | text | Password of the first administrator (12+ characters). |

### Optional (defaults applied by Compose)

Uncomment only to change the value:

| Variable | Default | Purpose |
|---|---|---|
| `BDR_DB_USER` | `bdr` | PostgreSQL user. |
| `BDR_DB_NAME` | `bdr` | PostgreSQL database name. |
| `BDR_KOPIA_KIND` | `server` | `server` (per-agent isolation) or `filesystem` (all agents share the repository password). |
| `BDR_KOPIA_CONTROL_USER` | `bdr-control` | User of the KRS control API. |
| `BDR_AGENT_PORT` | `8443` | Published port of the agent mTLS listener. |
| `BDR_KOPIA_PORT` | `51515` | Published port of the Kopia Repository Server. |

## Which variables each stack requires

| Stack | Required set |
|---|---|
| `docker-compose.yml` (lab) | `BDR_ADMIN_TOKEN`, `BDR_KOPIA_PASSWORD` |
| `docker-compose.prod.yml` (production) | `BDR_ADMIN_TOKEN`, `BDR_SECRET_KEY`, `BDR_KOPIA_PASSWORD`, `BDR_DB_PASSWORD`, `BDR_DOMAIN`, `BDR_PUBLIC_HOST` |

The recommended set adds `BDR_KOPIA_CONTROL_PASSWORD`,
`BDR_KOPIA_SERVER_URL`, `BDR_KOPIA_SERVER_FP`, `BDR_ADMIN_EMAIL` and
`BDR_ADMIN_PASSWORD` — the first user of the panel and the KRS announced
to the agents.

## Kopia Repository Server (KRS)

The production stack announces the KRS mode by default
(`BDR_KOPIA_KIND=server`): each agent receives its own KRS user and
password and only sees its own snapshots. In `filesystem` mode every agent
shares the repository password — acceptable for a lab, not for production.

Set `BDR_KOPIA_SERVER_URL` to an address the agents can reach (the
production runbook uses `https://bdr.<domain>:51515`), and fill
`BDR_KOPIA_SERVER_FP` with the fingerprint printed when the KRS
certificate is generated. If you prefer the shared lab mode, set
`BDR_KOPIA_KIND=filesystem` in `.env` and skip the `server` profile.

The KRS certificate and its fingerprint are generated once, writing both
files into the control-data volume:

```bash
docker run --rm -v bdr_bdr-control-data:/data alpine sh -c '
  apk add --no-cache openssl >/dev/null 2>&1
  openssl req -x509 -newkey rsa:2048 -nodes -keyout /data/krs.key -out /data/krs.crt \
    -days 825 -subj "/CN=kopia" -addext "subjectAltName=DNS:kopia-server,IP:127.0.0.1"
  chown -R 10001:10001 /data
  echo "BDR_KOPIA_SERVER_FP=sha256:$(openssl x509 -in /data/krs.crt -outform DER | sha256sum | cut -d" " -f1)"'
docker compose -f docker-compose.prod.yml --profile server up -d kopia-server
# paste the printed fingerprint into .env and recreate the control:
docker compose -f docker-compose.prod.yml up -d control
```

## Validation and startup

```bash
docker compose -f docker-compose.prod.yml config -q              # validates the variables without starting anything
docker compose -f docker-compose.prod.yml run --rm kopia-init   # creates the Kopia repository (once)
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

`config -q` is the only safe verification in the working directory: the
project is named `bdr`, so a stray `run`/`up` there could create real
volumes. Once up, the `db-backup` service generates daily
`bdr-<date>.dump` copies of the PostgreSQL database (retention of 14) in
the `bdr-db-backups` volume — restore one into a throwaway database to
prove the copies are usable.

The full runbook — requirements, first user with TOTP, security checklist
and disaster recovery — lives in
[Production deployment](/bdr/docs/deployment/production/).
