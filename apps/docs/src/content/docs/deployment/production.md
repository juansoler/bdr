---
title: Production deployment
description: Run the single-node BDR production stack with Docker Compose — secrets, TLS, PostgreSQL, Kopia, Caddy and control-plane backups.
sidebar:
  order: 1
---

The production deployment of BDR Self-Hosted is a single-node Docker Compose stack defined in `deploy/docker-compose.prod.yml`. It runs the control plane over a durable PostgreSQL database, the Kopia repository that holds your file backups, an optional Kopia Repository Server that isolates every agent, the bilingual panel and Caddy in front for TLS. Agents are installed on the protected machines themselves, outside Docker, and reach the control plane over mTLS.

The current scope is **file backup** with a durable control plane, mTLS agents, per-agent isolation, panel and TLS on one node — there is no multi-node HA. Image/P2V workloads and 3-2-1 S3 replication with Object Lock are later roadmap phases. Every variable and its default is listed in [Environment variables](/bdr/docs/reference/environment/); the properties this setup relies on are explained in [Security model](/bdr/docs/deployment/security/). If you only want to try the platform locally, [Docker Compose](/bdr/docs/quick-start/docker/) is the shorter walkthrough.

## Topology

| Service | Image | Role | Published ports |
|---|---|---|---|
| `db` | `postgres:16-alpine` | Control-plane database on the `bdr-db-data` volume, with a `pg_isready` healthcheck | — |
| `control` | Built from `deploy/Dockerfile.server` | `bdr-control`: REST API, embedded panel and the agent mTLS listener. Persists state in PostgreSQL (`--store postgres`) and keeps its data in `bdr-control-data` (internal CA, Kopia repository, keys) | `8443` (agents) |
| `kopia-init` | `kopia/kopia:0.23.1` | One-shot (profile `init`): creates the Kopia repository at `/data/repo` and `kopia.config`, and hands ownership to the control user (UID 10001) | — |
| `kopia-server` | `kopia/kopia:0.23.1` | Optional (profile `server`): Kopia Repository Server with TLS, giving each agent its own username and password | `51515` (agents) |
| `caddy` | `caddy:2-alpine` | TLS front for the panel, the API and the agent downloads; reads `./Caddyfile` | `80`, `443` |
| `db-backup` | `postgres:16-alpine` | Daily `pg_dump` of the control database into the `bdr-db-backups` volume, keeping the 14 most recent dumps | — |

The stack declares five volumes: `bdr-control-data` (CA, Kopia repository, keys), `bdr-db-data`, `bdr-db-backups`, `caddy-data` and `caddy-config`. The published surface is Caddy on 80/443 plus the agent-facing listeners — 8443 and, only if you enable the `server` profile, 51515. The full exposure matrix is in the network surface section of [Security model](/bdr/docs/deployment/security/).

## Requirements

| Component | Notes |
|---|---|
| Docker 24+ and Compose v2 | Linux host with a recent kernel |
| 2 vCPU / 4 GB RAM | Plus disk for `/data`, with room to spare for the Kopia repository |
| DNS | One name, `bdr.<domain>`, pointing at the host: panel, API and agent downloads share the same origin |
| Firewall | 80/443 (panel and API) open to the management network; 8443 (agent mTLS) open to the agents |

## Prepare the `.env`

Compose reads the `.env` file that sits **next to the compose file** (`deploy/`), not the one in your working directory, and it does **not** execute commands inside it: a `$(openssl …)` typed into the file stays as literal text. Start from the template, generate each secret and paste the output into its key:

```bash
cd deploy
cp .env.example .env && chmod 600 .env
# Secrets, generated once (paste each output into its key in .env):
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
${EDITOR:-vi} .env
```

The required variables are left empty in `deploy/.env.example` on purpose:

:::caution[Empty keys are deliberate]
Without a value Compose aborts with `required variable … is missing a value` and names the missing one. An example value in the template would pass validation and start the stack with a known secret. Keep `.env` out of Git with `chmod 600` and copy the values to your corporate secrets manager.
:::

| Variable | Format | Purpose |
|---|---|---|
| `BDR_ADMIN_TOKEN` | base64, 32 bytes | Bootstrap administration token (the "panel token"). It stays as a service token for automation; humans log in with sessions + TOTP |
| `BDR_SECRET_KEY` | base64, 32 bytes | Master key that encrypts secrets (TOTP, webhooks, SMTP, repository credentials) with AES-256-GCM. Without it those secrets are unrecoverable: copy it to the company secrets manager |
| `BDR_KOPIA_PASSWORD` | hex, 32 bytes | Password of the control-plane Kopia repository. `kopia-init` creates the repository with it |
| `BDR_DB_PASSWORD` | hex, 32 bytes | PostgreSQL password. It travels inside the `postgres://user:password@db:5432/bdr` URL, so it must be hex: a `/` from base64 breaks the URL |
| `BDR_DOMAIN` | text | Single domain for the panel, the API and agent downloads (Caddy, 80/443) |
| `BDR_PUBLIC_HOST` | text | Host the agents reach on the mTLS listener (8443): DNS name or IP. Compose builds `--agent-url https://<host>:8443` and `--agent-tls-names <host>,localhost` from it |
| `BDR_KOPIA_SERVER_URL` | URL | KRS URL announced to the agents, `https://bdr.<domain>:51515`. It must be reachable **from the agents**, not only from the server |
| `BDR_KOPIA_SERVER_FP` | `sha256:<hex>` | TLS fingerprint of the KRS certificate — only known after generating the certificate (§ Kopia Repository Server) |
| `BDR_ADMIN_EMAIL` | text | First panel administrator (in addition to the token) |
| `BDR_ADMIN_PASSWORD` | text | Password of that first administrator: long, 12+ characters |

The optional variables keep their Compose defaults: `BDR_DB_USER=bdr`, `BDR_DB_NAME=bdr`, `BDR_KOPIA_KIND=server` (per-agent isolation; `filesystem` is the shared-password lab mode), `BDR_KOPIA_CONTROL_USER=bdr-control`, `BDR_AGENT_PORT=8443` and `BDR_KOPIA_PORT=51515`. Uncomment them in `.env` only to change a default; the complete annotated list is in `deploy/.env.example`.

:::caution[Never regenerate the secrets of an initialized stack]
The database, the Kopia repository and the encrypted secrets stay bound to the values they were created with. Changing `BDR_SECRET_KEY` or `BDR_KOPIA_PASSWORD` afterwards makes the encrypted secrets and the repository unrecoverable. The same applies to rotating a key in place — see [Security model](/bdr/docs/deployment/security/).
:::

## Validate and first start

```bash
docker compose -f docker-compose.prod.yml config -q              # validates the variables without starting anything
docker compose -f docker-compose.prod.yml run --rm kopia-init   # creates the repository (once)
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

`config -q` is the only local check you can run safely before the stack exists: the project is called `bdr`, so a `run` or `up` would create the real volumes and containers. Run `kopia-init` **once** per stack; it is idempotent over the repository but not meant as a repeatable task.

Verify the result:

```bash
curl -k https://bdr.<domain>/healthz            # {"status":"ok",...}
curl -kL https://bdr.<domain>/                  # panel (login)
docker compose -f docker-compose.prod.yml logs control | grep migraciones
```

The control applies its PostgreSQL migrations when it starts, and the `db-backup` service produces `bdr-YYYYMMDD-HHMM.dump` daily (14 copies retained) inside the `bdr-db-backups` volume. Caddy uses its internal CA (`tls internal`), so a browser warning and `curl -k` are expected; for real public domains remove `tls internal` from the `Caddyfile` (ACME / Let's Encrypt) or put a corporate proxy in front.

## Optional: per-agent isolation with Kopia Repository Server

The production stack announces Kopia Repository Server mode (`BDR_KOPIA_KIND=server`) by default, so every agent receives its own username and password and only sees its own snapshots. Generate the KRS certificate and fingerprint once, then start the `server` profile:

```bash
docker run --rm -v bdr_bdr-control-data:/data alpine sh -c '
  apk add --no-cache openssl >/dev/null 2>&1
  openssl req -x509 -newkey rsa:2048 -nodes -keyout /data/krs.key -out /data/krs.crt \
    -days 825 -subj "/CN=kopia" -addext "subjectAltName=DNS:kopia-server,IP:127.0.0.1"
  chown -R 10001:10001 /data
  echo "BDR_KOPIA_SERVER_FP=sha256:$(openssl x509 -in /data/krs.crt -outform DER | sha256sum | cut -d" " -f1)"'
docker compose -f docker-compose.prod.yml --profile server up -d kopia-server
# paste BDR_KOPIA_SERVER_FP=<the printed fingerprint> into .env, then:
docker compose -f docker-compose.prod.yml up -d control
```

The control plane talks to the KRS control API with `BDR_KOPIA_CONTROL_USER` / `BDR_KOPIA_CONTROL_PASSWORD` to refresh the user catalogue after provisioning or rotation. The announced `BDR_KOPIA_SERVER_URL` must resolve and be reachable **from the agents**; publish port 51515 only to the agent network. If you prefer the shared-password lab mode, set `BDR_KOPIA_KIND=filesystem` in `.env` — every agent then shares the repository password and isolation is off.

## Enrolling agents

Agents are installed on the protected machines, not in this stack. Generate a single-use enrollment token in the panel (**Agents → Install agent**) or through the API, then run the installer one-liner on the target machine. After enrollment the agent switches to the control's mTLS listener on port 8443 and pins the internal CA of the control, so `BDR_PUBLIC_HOST` must be the name or address agents can reach there. The full first-run walkthrough is in [Docker Compose](/bdr/docs/quick-start/docker/).

## Backing up and restoring the control plane

Two layers protect the control plane:

- `db-backup` writes a daily `pg_dump -Fc` dump to the `bdr-db-backups` volume (14 dumps retained).
- `./scripts/backup-control-db.sh` takes the same kind of dump on demand (default directory `./data/db-backups`, 14 copies retained) and also restores it:

```bash
./scripts/backup-control-db.sh                    # back up the database now
./scripts/backup-control-db.sh restore <FILE>     # restore a dump (stops control first)
```

Restoring replaces the whole database, so stop `control` first; the script drops and recreates `bdr`, runs `pg_restore --no-owner`, asks you to confirm by typing `restaurar`, and then reminds you to start `control` again:

```bash
docker compose -f deploy/docker-compose.prod.yml stop control
./scripts/backup-control-db.sh restore ./data/db-backups/bdr-YYYYMMDD-HHMM.dump
docker compose -f deploy/docker-compose.prod.yml up -d control
```

Both the state document and the audit trail travel inside the dump. To import an existing `state.json` into an empty PostgreSQL database, add `--import-state /data/state.json` to the `control` command **once** — the database must be empty.

A database dump alone is not a full control-plane backup: the `bdr-control-data` volume holds the internal CA, `kopia.config` and the keys, and without it the database is not enough. Back up both volumes externally, and remember that `BDR_SECRET_KEY` is held outside the server (see [Security model](/bdr/docs/deployment/security/)). Restoring the dump into a scratch database and starting a throwaway control against it is a recommended weekly exercise.

## Daily operation

| Task | Where / command |
|---|---|
| Status | `docker compose -f docker-compose.prod.yml ps` |
| Logs | `docker compose -f docker-compose.prod.yml logs -f control` |
| Back up the database now | `./scripts/backup-control-db.sh` |
| Restore the database | Stop `control`, run `./scripts/backup-control-db.sh restore <FILE>`, start `control` |
| Verify the audit chain | Panel **System → SHA-256 audit → Verify SHA-256**, or `GET /api/v1/admin/audit/verify` |
| Offline agents / failed jobs | Panel **Alerts**; configure webhook or email in **System → Alerts and channels** (with retries) |
| Verify restore points | Panel **Restore points → Verify** (Kopia level 1/2) |
| Export the configuration | Panel **System → Configuration backup** |

Before exposing the stack to real production traffic, work through the checklist in the source runbook: `.env` with mode 600 outside Git and secrets in the corporate vault, `BDR_SECRET_KEY` copied to external custody, first panel user created with TOTP enabled, `BDR_ADMIN_TOKEN` restricted to the automation that needs it, firewall allowing 80/443 from the management network and 8443 only from agents, valid TLS certificates for the panel and API, `db-backup` producing dumps with a test restore done, the audit verification green and one end-to-end file backup and restore per critical OS.

When you are ready to move to a newer release, see [Updates and the release channel](/bdr/docs/deployment/upgrades/). To understand what each credential and key protects, read [Security model](/bdr/docs/deployment/security/).
