---
title: SQL Server
description: Native SQL Server backups orchestrated by the BDR agent — FULL/DIFF/LOG/COPY_ONLY with COMPRESSION+CHECKSUM, LSN chains and point-in-time restore.
sidebar:
  order: 2
---

BDR protects Microsoft SQL Server with the database engine's **own native
backup mechanism**, not with a file-level copy of the data directory. The
engine runs **inside the BDR agent installed on the SQL host**: the agent
executes the T-SQL, SQL Server writes native `.bak`/`.trn` files to a local
staging folder, and the agent transfers them to the destination (S3, SMB or a
local path, with optional GOVERNANCE Object Lock) and registers them in the
catalog with the metadata needed to restore.

This design keeps the database engine in charge of its own consistency. BDR
does not reimplement SQL Server backup — it orchestrates it, schedules it,
verifies it and makes it restorable.

## Why native backups and not file copies

Hot file-level copies of `.mdf`/`.ldf` files are inconsistent and cannot
restore a single database or a point in time. Native backups can:

- restore **one database** without touching the rest of the instance;
- rebuild the **FULL → DIFF → LOG chain** and recover to an exact point in
  time (PITR);
- verify every backup (`VERIFYONLY`) and the database itself
  (`DBCC CHECKDB`).

## Requirements on the host

1. **BDR agent** installed on the SQL host. The service runs as `LocalSystem`,
   so it connects to SQL Server with Windows authentication (SSPI) as
   `NT AUTHORITY\SYSTEM`.
2. **Login and permissions** — the minimum validated set:

```sql
CREATE LOGIN [NT AUTHORITY\SYSTEM] FROM WINDOWS;  -- if not already present
ALTER SERVER ROLE dbcreator     ADD MEMBER [NT AUTHORITY\SYSTEM]; -- VERIFYONLY/RESTORE
-- per database: db_backupoperator (or sysadmin in the lab)
```

3. **Staging folder** — automatic: the agent reads the instance's
   `BackupDirectory` from the registry. To override it, set the service's
   environment variable and grant the SQL service account write access:

```powershell
reg add "HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent" /v Environment /t REG_MULTI_SZ /d "BDR_SQL_STAGING=C:\bdr-sql-staging" /f
icacls C:\bdr-sql-staging /grant "NT Service\MSSQLSERVER:(OI)(CI)M" /t
```

After a successful transfer the agent removes the staging file; if the
transfer fails, the file stays in staging and the job retries without asking
SQL Server to regenerate the backup.

## Discovery and inventory

In the panel, pick the agent and **instances are discovered automatically** —
the database selector fills itself in. Per instance, the inventory records the
version, the edition and every database with its recovery model and state.

System databases (`master`, `model`, `msdb`) are included; `tempdb` is
excluded from the protectable inventory. SQL Server Express is supported:
scheduling never depends on SQL Server Agent.

## Backup types

| Type | Native command | Role in the chain |
|---|---|---|
| FULL | `BACKUP DATABASE` | Base copy of the whole database |
| DIFF | `BACKUP DATABASE ... WITH DIFFERENTIAL` | Changes since the last full |
| LOG | `BACKUP LOG` | Transaction log since the last log backup; enables PITR |
| COPY_ONLY | `WITH COPY_ONLY` | Standalone copy that does not break the chain |

All types run with **COMPRESSION and CHECKSUM** enabled by default. After
every backup, the agent records type, date, size, checksum and the LSN values
that define the chain, so the panel can calculate restore sequences for you.

## Scheduled plans and verification

Plans combine a cron schedule for the backups with a second cron expression
(`verify_cron`) for scheduled verification:

- `RESTORE VERIFYONLY` runs against transferred backups and the result is
  stored with each backup in the catalog.
- **CheckDB** runs `DBCC CHECKDB` from the panel and raises an alert if it
  detects corruption.
- Alerts also cover failed backups, failed verifications and encrypted
  backups whose certificate is not in custody.

:::tip[Verify on a schedule, not on a hunch]
A backup that has never been verified is a hope, not a backup. Give every plan
a `verify_cron` and let the catalog show the verification status of each
restore point.
:::

## Native encryption and certificate custody

Backups can be encrypted natively (`WITH ENCRYPTION`, where the edition
supports it). The encryption certificate is registered as an independent
recovery item: its `.cer`/`.pvk` files are sealed in the control plane's key
custody. The panel alerts if an encrypted backup exists without its
certificate in custody — without that certificate, the backup cannot be
restored.

## Restore chains and point-in-time recovery

For databases in the **Full recovery model**, the chain works like this:

```text
FULL (base) ──► DIFF (changes since full) ──► LOG 1 ──► LOG 2 ──► ... ──► LOG n
              every piece is chained by LSN, validated before restoring
```

To recover a database to, say, 14:30, the engine restores the last full before
that time with `NORECOVERY`, then the differential, then the log backups in
order — applying `STOPAT` at the end and finishing with `WITH RECOVERY`:

```sql
RESTORE DATABASE [MyDatabase]
FROM DISK = N'D:\Staging\MyDatabase_FULL.bak'
WITH
    NORECOVERY,
    MOVE N'MyDatabase' TO N'D:\Data\MyDatabase.mdf',
    MOVE N'MyDatabase_log' TO N'D:\Data\MyDatabase_log.ldf';

RESTORE DATABASE [MyDatabase]
FROM DISK = N'D:\Staging\MyDatabase_LOG.trn'
WITH
    RECOVERY,
    STOPAT = N'2026-11-19T14:30:00';
```

You never run this by hand: the panel calculates the FULL→DIFF→LOG chain with
LSN continuity for the restore point you choose and executes it.

## Restoring a database

From the panel:

1. Pick the origin instance and database.
2. Pick the restore point: the latest one, or an exact date and time (PITR).
3. Pick the destination: the same instance or another one, with `WITH REPLACE`
   and `MOVE` to relocate data and log files. The restored database can have
   a different name.
4. Review the preflight: the chain is validated before executing, the
   destination must run the same or a newer SQL Server version, and space for
   data and log files is checked.
5. Confirm. Every restore requires explicit confirmation and is recorded in
   the audit log.

## The `master` runbook

Restoring the `master` database is deliberately **not** a one-click operation:
it requires starting the instance in single-user mode by hand, and the engine
refuses to do it automatically. The runbook `bdr-sql runbook-master` walks you
through the procedure step by step.

## The `bdr-sql` lab CLI

For hands-on work on the host, the `bdr-sql` helper covers
discover / inventory / backup / chain / restore / health and is published as a
release asset: [github.com/juansoler/bdr/releases](https://github.com/juansoler/bdr/releases).

Logical backups for PostgreSQL are covered in [PostgreSQL](/bdr/docs/workloads/postgresql/). For
file-level protection, see [Windows files & VSS](/bdr/docs/workloads/files-vss/); for complete
machines, see [Bare metal & full images](/bdr/docs/workloads/bare-metal/).
