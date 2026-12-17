---
title: Deploy the server with Docker
description: Stand up the BDR server with Docker Compose — a fast evaluation stack or the hardened production stack with PostgreSQL, TLS and a scheduled database backup.
sidebar:
  order: 1
---

BDR ships as a single `bdr-control` binary with the web panel embedded, and the
repository includes two Compose stacks: a lightweight evaluation stack and a
production stack with PostgreSQL, TLS and a scheduled database backup. In both
cases the control plane, the Kopia repository and TLS termination come up as
one unit that you manage with plain `docker compose` commands.

The agents that protect your machines always install outside Docker, directly
on each machine — this page is only about the server. Once it is running,
continue with [Add a machine and run your first backup](/bdr/docs/quick-start/first-backup/). If
you prefer a native install without containers, see
[Install the server from the binary](/bdr/docs/quick-start/binary-install/).

## Requirements

- A host with Docker and Compose.
- Network reachability between the server, the agents and the storage backend.

| Port | Purpose |
|---|---|
| TCP `8080` | Web panel and REST API, served by `bdr-control` |
| TCP `8443` | Agent listener (mTLS) |
| TCP `51515` | Kopia Repository Server (optional) |
| TCP `80` / `443` | Caddy: panel, API and agent downloads over TLS (Compose stacks) |

## Path A — evaluation stack

The `docker-compose.yml` stack is meant for a lab or a first look at the panel.
It only needs two secrets and keeps state in a file instead of PostgreSQL, so
treat it as disposable: do not use it in production.

```bash
git clone https://github.com/juansoler/bdr.git && cd bdr/deploy
export BDR_ADMIN_TOKEN="$(openssl rand -base64 32)"
export BDR_KOPIA_PASSWORD="$(openssl rand -base64 24)"
# Optional, recommended: fixed encryption key for secrets
export BDR_SECRET_KEY="$(openssl rand -base64 32)"
# Optional: first panel user (in addition to the admin token)
export BDR_ADMIN_EMAIL="admin@example.test"
export BDR_ADMIN_PASSWORD="a-long-password"

docker compose -f docker-compose.yml run --rm kopia-init   # creates the Kopia repository (once)
docker compose -f docker-compose.yml up --build -d
```

`kopia-init` creates the file repository that backups will use, with the
password you just generated. With the stack up, check that the control plane
answers and the repository is registered:

```bash
curl http://127.0.0.1:8080/healthz
curl -H "Authorization: Bearer $BDR_ADMIN_TOKEN" http://127.0.0.1:8080/api/v1/admin/repositories
```

Open `http://<server>:8080`, sign in with the admin token, and create your
personal account under **Settings → Users** (TOTP optional).

## Path B — production stack

`docker-compose.prod.yml` is the reference deployment: PostgreSQL for state and
audit, Caddy terminating TLS on `80`/`443` for the panel, the API and agent
downloads, the agent mTLS listener on `8443`, and a daily backup of the database
already scheduled. Everything is configured through a `.env` file in the same
`deploy/` directory.

### 1 · Create the .env file

```bash
cp .env.example .env && chmod 600 .env
```

Compose reads the `.env` sitting next to the compose file — not your current
working directory — and the shell environment always wins over the file. The
required variables are left empty on purpose: an example value would pass
validation and the stack would start with a known secret.

:::tip[The .env file is not executed]
A `$(...)` written inside `.env` stays literal. Generate every secret outside
the file with the commands below and paste the results in.
:::

### 2 · Generate the secrets

```bash
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
```

| Variable | Generated with | Purpose |
|---|---|---|
| `BDR_ADMIN_TOKEN` | `openssl rand -base64 32` | Bootstrap administration credential — the "panel token" you sign in with the first time |
| `BDR_SECRET_KEY` | `openssl rand -base64 32` | Master key (AES-256-GCM) that encrypts stored secrets: TOTP, webhooks, repository credentials. Without it, encrypted secrets are unrecoverable — keep a copy off the server |
| `BDR_KOPIA_PASSWORD` | `openssl rand -hex 32` | Password of the control-plane Kopia repository; `kopia-init` creates the repository with it |
| `BDR_DB_PASSWORD` | `openssl rand -hex 32` | PostgreSQL password. It travels inside the connection URL (`postgres://…`), so it must not contain `/` — hex only |
| `BDR_DOMAIN` | — | Single domain for the panel, the API and agent downloads (Caddy, `80`/`443`) |
| `BDR_PUBLIC_HOST` | — | Host the agents use to reach the mTLS listener (`8443`): a DNS name or an IP |

:::caution[Secrets are permanent]
The database, the Kopia repository and every encrypted secret are tied to these
passwords. Never regenerate them on a stack that is already initialized, and
keep a copy of `.env` in your secret manager.
:::

### 3 · Recommended and optional settings

| Variable | Purpose |
|---|---|
| `BDR_KOPIA_CONTROL_PASSWORD` | Password of the Kopia Repository Server control API (hex command above) |
| `BDR_KOPIA_SERVER_URL` | URL of the Kopia Repository Server. The stack announces this mode by default (`BDR_KOPIA_KIND=server`), and the URL must be reachable from the agents |
| `BDR_KOPIA_SERVER_FP` | TLS fingerprint of the Kopia Repository Server. It is only known once the certificate has been generated — the step is described in the [production runbook](https://github.com/juansoler/bdr/blob/main/deploy/PRODUCTION.md) |
| `BDR_ADMIN_EMAIL` / `BDR_ADMIN_PASSWORD` | First panel administrator, in addition to the bootstrap token |

Compose applies defaults to everything else; uncomment entries in `.env` only
to change them:

| Variable | Default | Purpose |
|---|---|---|
| `BDR_DB_USER` | `bdr` | PostgreSQL user |
| `BDR_DB_NAME` | `bdr` | PostgreSQL database |
| `BDR_KOPIA_KIND` | `server` | `server` (per-agent isolation) or `filesystem` |
| `BDR_KOPIA_CONTROL_USER` | `bdr-control` | Kopia Repository Server control API user |
| `BDR_AGENT_PORT` | `8443` | Published port of the agent mTLS listener |
| `BDR_KOPIA_PORT` | `51515` | Published port of the Kopia Repository Server |

### 4 · Validate and start

```bash
docker compose -f docker-compose.prod.yml config -q    # validates the variables without starting anything
docker compose -f docker-compose.prod.yml run --rm kopia-init   # creates the repository, once — idempotent
docker compose -f docker-compose.prod.yml up -d
```

If anything required is missing or empty, `config -q` fails and names the first
offending variable, without touching the containers. `kopia-init` creates the
Kopia repository with `BDR_KOPIA_PASSWORD` and is idempotent, so re-running it
is safe. `up -d` starts the stack.

### 5 · First sign-in

Caddy serves the panel on your `BDR_DOMAIN` over TLS (`80`/`443`). Sign in with
the admin token from `.env`, then create personal accounts under
**Settings → Users** (TOTP optional) and work with those day to day.

The stack already schedules a daily backup of the PostgreSQL database. A manual
copy is `pg_dump -Fc bdr`, restored with `pg_restore`; the state document and
the audit trail travel inside the dump.

## What's next

- [Add a machine and run your first backup](/bdr/docs/quick-start/first-backup/) — enroll an agent and protect a real machine.
- [Production deployment](/bdr/docs/deployment/production/) — the full runbook: persistence, Kopia Repository Server, TLS and hardening.
- [Security model](/bdr/docs/deployment/security/) — mTLS, RBAC and key custody.
- [Updates](/bdr/docs/deployment/upgrades/) — how the signed release channel works.
