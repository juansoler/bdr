---
title: Windows files & VSS
description: File-level backup with Kopia on Windows, Linux and macOS — incremental, deduplicated, zstd-compressed and encrypted before leaving the machine.
sidebar:
  order: 1
---

The file engine protects **folders and files** on any machine that runs the
BDR agent — Windows, Linux or macOS. Use it when you need previous versions of
specific paths: documents, configurations, code, shared folders. It is a
different tool from the full-image engine: it does not capture disks, the
boot layout or installed applications, and it is not meant to.

Under the hood it is **real Kopia**, not a wrapper around a tarball. Every run
produces an incremental snapshot of the selected paths: only the blocks that
changed since the previous snapshot are read and uploaded, identical blocks
are stored once in the repository (content-defined deduplication), data is
compressed with zstd and **encrypted on the client before it leaves the
machine**. The server stores ciphertext — it can move your bytes, but it
cannot read them.

## What a file plan covers

A file plan is attached to a **computer or a group** of computers and defines
which paths to protect. Each execution captures the state of those paths at
that moment and registers a new restore point in the catalog, where you can
browse it and restore from it.

Plans support cron scheduling, schedule windows and GFS retention, and
on-demand runs (**Backup now**) from the computer's card in the panel. Because
plans can target groups with hierarchy, one plan can protect an entire tier —
for example every web server at a branch office — without creating it machine
by machine.

New machines are onboarded from **Computers → Add computer**: the generated
installer enrolls the agent over mTLS with a single-use token, and the machine
immediately becomes eligible for file plans.

## The engine: incremental, dedup, compression, encryption

| Property | What it means for you |
|---|---|
| Incremental | After the first run, only changed blocks travel to the repository |
| Content-defined dedup | Identical blocks are stored once, so repeated data costs nothing extra |
| zstd compression | Data is compressed by the agent before upload |
| Client-side encryption | Data is encrypted before it leaves the machine; the server never sees plaintext |

The repository can live on S3 (with optional GOVERNANCE Object Lock), an SMB
share, a local path, or a Kopia Repository Server.

## Consistency

A file backup reads files while the machine is running, so BDR freezes a
consistent view first:

| Platform | Mechanism | Effect |
|---|---|---|
| Windows | VSS shadow copy | Open files are read from a point-in-time view, so a file being written during the run is captured consistently |
| Linux with LVM | LVM snapshot (thin or classic) | Frozen volume view; requires free space in the volume group |
| Linux with Btrfs | Read-only subvolume snapshot | Frozen subvolume view |
| Linux with ZFS | Dataset snapshot | Frozen dataset view |
| Linux ext4/XFS without LVM | Brief `fsfreeze` + direct read | Crash-consistent capture, labeled as such |

On Linux the agent reports the filesystem and volume layout in its inventory
and picks the best available mechanism for each machine.

## Exclusions

Every plan can exclude paths that make no sense to protect. Typical examples
documented for each platform:

| Platform | Typical exclusions |
|---|---|
| Windows | `C:\Windows\Temp`, `pagefile.sys` |
| Linux | `/proc`, `/sys`, `/dev`, `/tmp`, `/run`, caches, `/var/lib/docker/overlay2` (depending on the plan) |

:::tip[Review exclusions before the first run]
Temporary folders, caches and swap files inflate the repository without adding
recoverability. Check the plan's exclusions when you onboard a machine, not
after the first month of retention.
:::

## Long runs, interruptions and performance

The agent runs backups with low process and I/O priority, so a file plan does
not starve the workloads on the machine. Long runs write periodic checkpoints:
if the backup is interrupted — a reboot, a network cut — it resumes from the
last checkpoint instead of starting over, and deduplication means nothing
already uploaded is uploaded twice.

If the machine loses connectivity with the server, jobs in progress keep
running (the repository is usually reachable over the LAN) and results are
queued locally and retried with backoff until the connection returns.

## Restoring files

Restore points for file plans open in the panel's **file browser**: browse the
content of the snapshot, select files or folders, and restore them to the
original location or to an alternative path on the machine. The agent checks
space and permissions before writing anything, and on Linux it preserves
owner, permissions, ACLs and extended attributes where possible.

From the CLI you can browse a restore point without the panel:

```bash
bdrctl rp files <rp-id> --path /etc
```

The full restore procedures, including validation, live in
[Restoration procedures](/bdr/docs/recovery/restore/). To prove that restore points
are actually recoverable, see [Verification](/bdr/docs/recovery/verification/).

## Limits: when files are not enough

- **A file backup is not a server backup.** It does not capture the operating
  system, the boot layout, drivers or installed applications. To recover a
  complete Windows or Linux machine — or to convert a physical server into a
  VM — use the full-image engine: see
  [Bare metal & full images](/bdr/docs/workloads/bare-metal/).
- **Hot database files do not belong here.** Copying `.mdf`/`.ldf` or
  PostgreSQL data files while the engine is running produces inconsistent
  copies and cannot restore a single database or a point in time. Protect
  databases with their native engines: [SQL Server](/bdr/docs/workloads/sql-server/) and
  [PostgreSQL](/bdr/docs/workloads/postgresql/).
- Retention is GFS-based, configurable per plan: the most recent copy is
  always kept, and restore points pending verification or pinned are never
  deleted. The details live in [Retention](/bdr/docs/recovery/retention/).

:::caution[Do not point a file plan at live database directories]
Use the dedicated database engines instead. They produce consistent,
verifiable backups with the metadata needed to restore one database or an
exact point in time; a file-level copy of a running database does none of
that.
:::
