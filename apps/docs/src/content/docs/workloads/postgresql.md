---
title: PostgreSQL
description: Logical PostgreSQL backups with compressed custom-format pg_dump, verified with pg_restore --list, and guided restore with createdb or --clean.
sidebar:
  order: 3
---

BDR protects PostgreSQL databases with the **official client tools**, run by
the agent installed on the database host: `pg_dump` for backups, `pg_restore`
and `createdb` for restore. Jobs are orchestrated from the control plane:
dump → transfer to the destination (S3, SMB or a local path, with optional
GOVERNANCE Object Lock) → catalog with restore metadata.

The dumps are **logical, per database**, in custom format and compressed.
Every restore point captures the database as it was when the dump ran, so
your dump schedule defines your recovery point objective.

## Requirements on the host

1. **BDR agent** plus the **PostgreSQL client** on the agent service's PATH
   (`pg_dump`, `pg_restore`, `createdb` — the `postgresql-client` package).
2. **Connection credentials** — they never travel through the API; the agent
   reads them from its own environment (or `.pgpass`):

```bash
# Linux (systemd):
systemctl edit bdr-agent    # [Service] Environment=BDR_PG_PASSWORD=...
systemctl restart bdr-agent
```

```powershell
# Windows:
reg add "HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent" /v Environment /t REG_MULTI_SZ /d "BDR_PG_PASSWORD=..." /f
Restart-Service bdr-agent
```

3. **A role with read permissions**, for example:

```sql
GRANT pg_read_all_data TO bdr_backup;
```

   A superuser role works too, but reserve it for the lab.
4. **Staging folder** — dumps are written to the agent's temporary directory
   by default; point `BDR_PG_STAGING` elsewhere if you need a specific
   location or disk.

## Discovery and inventory

In the panel, pick the agent and **instances are discovered automatically**:
on Windows the agent enumerates the `postgresql-*` services; on Linux it uses
`pg_lsclusters` and `systemctl`. The inventory records each instance and its
databases, and every dump is catalogued as a restore point of that database.

## Dumps: custom format, compressed, verified

| Property | Detail |
|---|---|
| Format | `pg_dump --format=custom` |
| Compression | Applied by the agent |
| Verification | `pg_restore --list` after every dump; the result is stored in the catalog |
| Scheduling | Cron plans with GFS retention |

The `pg_restore --list` check reads back the dump's table of contents after
every run, so a truncated or corrupted dump is caught at backup time — not at
restore time.

## Restore points, retention and verification

Every dump lands in the catalog as a restore point of its database, with its
verification result attached. Retention follows the platform's GFS policy,
configurable per plan: the most recent copy is always kept, and restore points
pending verification or pinned are never deleted — see
[Retention](/bdr/docs/recovery/retention/).

Dumps run as scheduled plans, and you can also run one on demand from the
panel — useful before a migration or a risky upgrade, so you always have a
restore point that predates the change.

## Restoring a database

Two modes, depending on what the destination should be:

| Mode | Engine | Use when |
|---|---|---|
| Clean restore | `createdb` + restore | The destination database does not exist, or must be a new one |
| Replace in place | `--clean --if-exists` | You recreate an existing database over itself |

The destination can be the same instance, another instance, or **another
machine** entirely. From the panel: pick the database, the restore point, the
destination and the mode — then confirm. Restores are recorded in the audit
log like every other operation.

## What is not covered today

Logical dumps restore the database **as of the dump**. Transactions committed
after the last dump are lost until the next one runs — schedule your dumps
according to how much data you can afford to lose.

**Physical point-in-time recovery** (`pg_basebackup` plus WAL archiving) is a
**roadmap item** (Phase 2b extension). It is not available today: there is no
continuous WAL shipping, therefore no second-by-second PITR between dumps. If
you need it, check the current status in the repository before planning
around it: [github.com/juansoler/bdr](https://github.com/juansoler/bdr).

:::caution[PITR is roadmap, not a feature]
Do not build a runbook that assumes second-level recovery for PostgreSQL.
With logical dumps, your finest recovery granularity is the dump schedule.
:::

:::tip[Tighten the schedule instead]
Until physical PITR ships, the practical answer to a tighter RPO is a tighter
cron: more frequent dumps of the databases that change most, with GFS
retention keeping the history manageable — see
[Retention](/bdr/docs/recovery/retention/).
:::

Databases on SQL Server use their own native engine: see
[SQL Server](/bdr/docs/workloads/sql-server/). For files and folders, see
[Windows files & VSS](/bdr/docs/workloads/files-vss/). Restore procedures, including validation,
are described in [Restoration procedures](/bdr/docs/recovery/restore/).
