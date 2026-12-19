---
title: bdrctl CLI
description: Cross-platform CLI for terminals, scripts and CI/CD — token or interactive login, profiles, live job tracking and generic API calls.
sidebar:
  order: 4
---

`bdrctl` is the official CLI to operate the BDR control plane from the
console, scripts and CI/CD pipelines, reusing the REST API `/api/v1` and
the Go SDK. It ships for Linux, macOS and Windows with every release
(checksummed in `SHA256SUMS`), and it covers the same operations as the
web panel — including the [REST API](/bdr/docs/reference/api/) groups it does not
wrap with dedicated commands.

## Installation

Install on macOS or Linux via Homebrew (see [Package managers](/bdr/docs/quick-start/package-managers/)):

```bash
brew install juansoler/bdr/bdrctl
```

Or download the binary for your platform from the
[releases page](https://github.com/juansoler/bdr/releases)
(`bdrctl-<os>-<arch>`) or build it locally:

```bash
make build
# binary generated at ./bin/bdrctl
./bin/bdrctl version
```

## Login and profiles

Two authentication modes:

```bash
# API token (created in Settings → API & CLI)
bdrctl login --url https://bdr.example --token bdt_REPLACE_ME

# Interactive: email + password + TOTP (no echo)
bdrctl login --url https://bdr.example --email operator@example
```

The interactive mode issues a personal token for your user
(`POST /api/v1/auth/tokens`) and stores the profile in
`~/.config/bdr/config.json` (Windows: `%APPDATA%\bdr\config.json`) with
`0600` permissions. `bdrctl whoami` prints the current identity and
`bdrctl logout --revoke` revokes the token on the server and cleans the
profile.

Multiple environments are handled with profiles:

```bash
bdrctl --profile prod login --url https://bdr-prod.example --token bdt_REPLACE_ME
bdrctl context list
bdrctl context use prod
bdrctl whoami
```

:::note
Configuration precedence: flags (`--url`, `--token`, `--profile`,
`--ca-file`, `--insecure`) over environment variables (`BDR_URL`,
`BDR_TOKEN`, `BDR_PROFILE`, `BDR_CA_FILE`, `BDR_INSECURE`) over the active
profile. A custom configuration file is selected with the global
`--config` flag.
:::

## Output formats and exit codes

Every query command accepts:

- `-o table` (default): human-readable table.
- `-o wide`: extended columns with full IDs.
- `-o json` / `-o yaml`: structured output for `jq`, `yq` or scripts.
- `-q` / `--quiet`: prints only the IDs, one per line.

```bash
bdrctl agents list -o json | jq .   # structured output for scripts
bdrctl agents list -q               # only IDs, one per line
```

Exit codes: `0` success · `1` general error or failed job · `2` usage
error · `3` authentication/permissions (`401`/`403`) · `4` not found
(`404`).

## Command reference

| Command | Purpose |
|---|---|
| `bdrctl status` | Global server status. |
| `bdrctl version` | CLI version. |
| `bdrctl agents list` | Machines and their state. |
| `bdrctl agents get srv-web01` | One machine (accepts ID, unique prefix or hostname). |
| `bdrctl agents backup srv-web01 --watch` | On-demand backup with live tracking. |
| `bdrctl agents maintenance srv-web01 --minutes 60 --reason "patching"` | Maintenance window. |
| `bdrctl agents installer --os linux --arch amd64` | Prints the installer one-liner for a new machine. |
| `bdrctl groups list` | Machine groups. |
| `bdrctl plans list` / `plans create -f plan.yaml` / `plans assign diario-etc --group linux-prod` | Backup plans and assignment. |
| `bdrctl jobs list --state running` | Jobs with filters. |
| `bdrctl jobs watch <job-id>` | Live tracking of one job (SSE). |
| `bdrctl jobs cancel <job-id>` / `jobs retry <job-id>` | Cooperative cancellation and retry. |
| `bdrctl rp list --agent srv-web01` | Restore points of a machine. |
| `bdrctl rp files <rp-id> --path /etc` | Browse files of a restore point. |
| `bdrctl rp search <rp-id> nginx.conf` | Locate a file. |
| `bdrctl rp verify <rp-id> --files-percent 10 --watch` | Recoverability verification. |
| `bdrctl rp restore-files <rp-id> --agent srv-web01 --dest /tmp/restore --watch` | File restore. |
| `bdrctl alerts list --state open` / `alerts ack <alert-id>` | Alerts. |
| `bdrctl storage list` | Storage targets. |
| `bdrctl tokens list --mine` | API tokens. |
| `bdrctl audit verify` | Audit chain verification. |
| `bdrctl config export > bdr-config.json` | Export the configuration. |
| `bdrctl shell srv-win01 --shell powershell` | Interactive remote terminal. |
| `bdrctl terminal sessions` | Remote terminal sessions. |
| `bdrctl api GET <path>` | Generic call to any endpoint. |
| `bdrctl completion bash` | Shell completion. |

## Live job tracking

`bdrctl jobs watch` consumes the same SSE event stream as the panel
(`progress`, `state`, `log`, `done`), so you follow a backup or restore
from the terminal while it runs. The `--watch` flag on commands such as
`agents backup` and `rp restore-files` does the same for the job they
launch.

## Remote shell

`bdrctl shell <agent>` opens an interactive PTY over the outbound agent
channel, with automatic window resize; `--shell` selects the remote shell
(for example `powershell` on Windows). `bdrctl terminal sessions` lists
the active remote terminal sessions.

## Generic API calls

`bdrctl api METHOD <path>` reaches any REST endpoint — including the
Proxmox, VMware, SQL Server and PostgreSQL groups — without leaving the
shell:

```bash
bdrctl api GET /api/v1/admin/proxmox/instances
bdrctl api GET /api/v1/admin/vmware/plans
bdrctl api POST /api/v1/admin/sql/discover -d '{"agent_id":"..."}'
```

:::tip
For scripts, prefer `-o json` piped through `jq` and `-q` when you only
need IDs; check the exit code (`3` for expired tokens) before retrying.
:::

## Shell completion

```bash
source <(bdrctl completion bash)                                # Bash
bdrctl completion zsh > "${fpath[1]}/_bdrctl"                   # Zsh
bdrctl completion fish | source                                 # Fish
bdrctl completion powershell | Out-String | Invoke-Expression   # PowerShell
```
