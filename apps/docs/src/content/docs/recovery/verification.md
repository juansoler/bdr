---
title: "Recoverability verification"
description: "Why an unverified copy is not a copy: SHA-256 verification of restore points, scheduled checks for databases, rescue ISO verification and audit chain checks."
sidebar:
  order: 4
---

A backup is not finished because the job exited zero. It is finished when you
have **shown that it can be restored**. Verification is part of the product, not
an optional chore: every restore point carries a verification state, every
database engine runs its own consistency check, and the rescue ISO re-reads what
it writes.

The same principle drives the operating rhythm: a repository full of snapshots
nobody ever restored is a hypothesis, not a recovery plan.

## What verification does today

| Area | What is checked | Where you see it |
|---|---|---|
| File restore points | Structure and content of Kopia snapshots: segments, metadata and, with content verification, download + decrypt + decompress | **Restore points → Verify** |
| Image, VM and LXC restore points | SHA-256 of every segment written back; full disk linear SHA-256 on restore | Restore result and evidence |
| VM restore to a new VM | Optional `verify_after_restore` re-computes SHA-256 per disk | VMware restore summary |
| SQL Server | `VERIFYONLY` after backup, `DBCC CHECKDB` and scheduled `verify_cron` on plans | SQL Server page and plan status |
| PostgreSQL | `pg_restore --list` on every custom-format dump | PostgreSQL page |
| Rescue ISO restore | Re-reads the physical disk and checks the SHA-256 of each segment and the complete disk | Final summary on screen |
| Audit log | Hash chain over audit events | **Audit → Verify** or `GET /admin/audit/verify` |

### Kopia snapshot verification

Kopia offers two depths, and the panel exposes both:

- **Structural** (`kopia snapshot verify`): validates indexes, blobs and
  metadata against the repository. It is cheap and answers "are all the pieces
  present?" without downloading data.
- **Content** (`--verify-files-percent=100` with `--file-parallelism=10`):
  downloads, decrypts and decompresses the files, which is almost a test
  restore. For large repositories, run a sample (around 1 %) routinely and a
  full 100 % pass on a wide maintenance window.
- For a random file, the strongest quick check is restoring it and comparing its
  hash with the original stored alongside.

Structural verification alone does not detect bit rot that appeared after the
upload; only reading the content back does. For the model behind this, see
[Storage engines](/bdr/docs/recovery/storage-engines/).

### SQL Server and PostgreSQL

Both database engines verify their own backups:

- **SQL Server** runs `VERIFYONLY` when the backup completes, plans carry a
  `verify_cron` that re-checks on a schedule, and `DBCC CHECKDB` is available
  from the panel with an alert on corruption. Native encryption certificate
  custody also raises an alert if the certificate is missing.
- **PostgreSQL** validates every custom-format dump with `pg_restore --list`
  right after it is written, so a truncated dump is detected at backup time and
  not at restore time.

See [SQL Server](/bdr/docs/workloads/sql-server/) and
[PostgreSQL](/bdr/docs/workloads/postgresql/) for the panel steps.

### Physical verification in the rescue ISO

The bare-metal restore is the one path where verification happens on the real
hardware. After writing each 64 MiB segment at its offset, the assistant drops
the kernel page cache, re-reads the written sectors from the physical disk and
checks the **SHA-256 of the segment** and the **linear `Disk.SHA256`** of the
whole disk. If a sector does not match, the summary says so.

On very large disks the re-read takes time; pressing **ESC** during the restore
skips physical verification, and unattended runs use `--no-verify`. The final
summary states that verification was skipped, so the evidence remains honest.
This is documented in [Bare metal & rescue ISO](/bdr/docs/workloads/bare-metal/).

### The audit chain

Security-relevant actions — restores, deletions, credential rotations,
revocations, failed logins — are appended to a hash-chained audit log: each
event includes the hash of the previous one, so removing or editing an event
breaks the chain.

- In the panel: **Audit → Verify**.
- From the API: `GET /admin/audit/verify`.
- With PostgreSQL storage, the events live in the `audit_events` table and the
  check reads from it; they travel inside the database dump.

A green result means the log was not tampered with since the last check. A red
result is a security incident, not a database bug: preserve the log and follow
the incident runbook in [Deployment & security](/bdr/docs/deployment/security/).

## The verification ladder (roadmap included)

The full target model defines five levels. Only the first ones are shipped as
automation; the rest are **roadmap**, and must not be planned as available:

| Level | What it does | Cadence | Status |
|---|---|---|---|
| 1 — Structural | Kopia `snapshot verify`: indexes, blobs, metadata | Daily in maintenance | Available; triggered from the panel |
| 2 — Content | Download + decrypt + decompress a sample or 100 % | Weekly / monthly | Available; triggered from the panel |
| 3 — Image | Rebuild the image and compare layout, size and hashes | Monthly | Roadmap (Phase 2–3): restore-time hash checks exist, scheduled rebuild does not |
| 4 — Boot | Create a temporary VM in an isolated network and boot it | Monthly | Roadmap (Phase 3) |
| 5 — Full DR | Lose the control plane and restore from S3 with the ISO | Quarterly | Roadmap (Phase 3) — the ISO path exists, the automated exercise does not |

:::tip[Restore is the only test that counts]
Levels 1 and 2 catch missing and corrupt pieces early. They do not prove that
the machine boots or that the database starts. Until levels 4–5 ship, schedule
manual drills: boot a test VM from a point and restore a dump into a scratch
instance.
:::

## Recommended operating rhythm

| Frequency | Check |
|---|---|
| Daily | Failed jobs, alerts, repository capacity, replication lag |
| Weekly | Restore a random file from a random plan; review content verification results |
| Monthly | Image/VM restore to a temporary target; SQL `DBCC CHECKDB` and `verify_cron` review; access review |
| Quarterly | Full DR exercise (restore the control plane and one service from the destination); secret rotation |
| Annually | Key ceremony rehearsal and architecture review |

Choose frequency by criticality, not uniformly: a critical plan can demand a
monthly boot test while a standard one is covered by level 2. Record the choice
per plan so the gap is visible instead of accidental.

## Reading results and evidence

Every verification should leave more than a colour:

| Item | Why it matters |
|---|---|
| Case, date and point verified | Proves which copy was tested |
| Commands or panel action | Makes the result reproducible |
| Result (`pass` / `fail`) and duration | Shows the test actually ran |
| Evidence (console, screenshot, hash, log excerpt) | What an auditor accepts |
| Failure and follow-up | Turns a red result into an action |

Keep evidence in the ticket or the operations log, not only in the panel: the
restore point can age out of retention while the evidence is still required.

## What verification does not prove

- A structural check does not prove the application starts: only a boot or a
  restore into a scratch database does.
- A successful backup does not prove the **destination** is restorable: verify
  from the place you would actually restore from, including S3.
- A verification done before a retention change or a lock expiry does not cover
  the copy that expires later.
- A green hash chain proves the log is intact; it does not prove the events it
  records were authorised.

To act on a failed result, go to [Restore procedures](/bdr/docs/recovery/restore/). To adjust how
long verified copies survive, see [Schedules and GFS retention](/bdr/docs/recovery/retention/).
