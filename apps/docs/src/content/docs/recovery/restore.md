---
title: "Restore procedures"
description: "Which restore path to use for files, images, Proxmox and VMware VMs, databases and the control plane itself, including break-glass without the server."
sidebar:
  order: 3
---

A restore is a product operation, not a manual rescue: the panel runs a
preflight, asks for confirmation when the action is destructive, streams the
data back with verification and records the result in the audit log. The right
procedure depends on what you are recovering, so start from the matrix and then
follow the workload page for the step-by-step detail.

The one rule that applies everywhere: **never restore over production to test a
backup**. Test restores go to a temporary VM, an isolated network or a different
instance, with a clearly different name and identifier.

## The restore matrix

| Workload | Where you start | Modes | Detail |
|---|---|---|---|
| Files | **Restore points** → file browser | Single file or folder, original or alternate path | [Windows files & VSS](/bdr/docs/workloads/files-vss/) |
| Full image | **Restore points** → **Restore computer** | Bare metal to the same or new hardware | [Bare metal & rescue ISO](/bdr/docs/workloads/bare-metal/) |
| Image → Proxmox | **Restore points** → **Restore computer** | P2V: new VM from a physical/VSS image | [Proxmox VE & PBS](/bdr/docs/workloads/proxmox/) |
| Proxmox VM / LXC | **Proxmox** → **Points** | `in_place` or `new` | [Proxmox VE & PBS](/bdr/docs/workloads/proxmox/) |
| VMware VM | **VMware** → restore wizard | New, in place with rollback, cross-instance | [VMware ESXi/vCenter](/bdr/docs/workloads/vmware/) |
| SQL Server | **SQL Server** → **Restore** | FULL → DIFF → LOG chain, PITR with `STOPAT` | [SQL Server](/bdr/docs/workloads/sql-server/) |
| PostgreSQL | **PostgreSQL** → **Restore** | Clean (`createdb`) or replace (`--clean`) | [PostgreSQL](/bdr/docs/workloads/postgresql/) |
| Control plane | Server shell + `pg_dump`/`pg_restore` | Database plus data volume | [Upgrades](/bdr/docs/deployment/upgrades/) |

## Before any restore

- **Pick the point, not the newest one by reflex.** If the incident is silent
  corruption or ransomware, the newest point may already be compromised.
- **Read the preflight.** It checks space, firmware, TPM, Secure Boot, BitLocker,
  VMID availability and chain integrity before anything is written.
- **Confirm destructive actions.** In-place restores overwrite guest disks and
  require explicit confirmation.
- **Restore to an isolated target first** when the point is suspect, then verify
  before promoting it.
- **Keep the failed target for diagnosis** if a boot fails; do not delete it in
  the heat of the moment.

## Files

1. Open **Restore points** and choose the file point.
2. Browse the snapshot or type the path directly.
3. Select the files or folders and choose the destination: the original
   location or an alternate path on the machine.
4. Confirm; the agent checks free space and permissions before writing.
5. On Linux, ownership, permissions, ACLs and extended attributes are preserved
   where the filesystem supports them.

For a single configuration file or a deleted document this is the fastest path.
It is also the recommended weekly drill: restore a random file and compare its
hash.

## Full image and bare metal

Boot the target machine from `bdr-rescue-amd64.iso` and choose a mode:

- **Assisted**: generate a single-use `BDR-XXXX-XXXX-XXXX` code in the panel
  (**Restore points → Restore computer → Generate rescue code**), enter the
  server URL and the code on the target, map each backed-up disk to a physical
  disk and confirm by typing `RESTAURAR`.
- **Break-glass**: no control plane at all — see below.

The engine streams each 64 MiB segment straight to its offset (no intermediate
space), writes zero regions locally, and re-reads the disk to verify the SHA-256
of every segment and of the whole disk. Pressing **ESC** during the restore
skips that re-read on very large disks; unattended runs use `--no-verify` for
the same effect, and the final summary says so.

After writing, it relocates the secondary GPT header if the new disk is larger,
registers a UEFI NVRAM entry pointing at the real loader inside the restored ESP,
and prunes excluded folders. Then:

- Boot the new machine in the **same firmware mode** as the origin (`UEFI` or
  `BIOS`); the assistant warns if they differ.
- Each target disk must be **at least as large** as the original; extend the
  volume afterwards with `diskpart`, `growpart` + `resize2fs`/`xfs_growfs`.
- With BitLocker or LUKS, block-level capture keeps the ciphertext: have the
  recovery key at hand.

Full detail, including the `bdr-agent rescue` CLI and PXE parameters, is in
[Bare metal & rescue ISO](/bdr/docs/workloads/bare-metal/).

## P2V into Proxmox

A physical or VSS image becomes a new, bootable VM. The preflight validates the
manifest schema, that every disk and segment is present, staging and destination
space, a free VMID, `import-from` support on the storage, and the firmware/TPM
combination. It also blocks on Storage Spaces or dynamic volumes and on a VMID
that already belongs to a production VM.

- **Linux**: the VM is created with VirtIO (`scsi0`, `net0`); if the initramfs
  lacks `virtio_pci`, `virtio_blk` or `virtio_scsi`, the first boot fails with
  `ALERT! /dev/... does not exist`. Fix it from a chroot with
  `update-initramfs -u -k all`, or boot with `console=ttyS0` to see what happens.
- **Windows**: phase A uses SATA + e1000 to avoid `0x7B
  INACCESSIBLE_BOOT_DEVICE`, then phase B installs VirtIO and switches the bus.
  This phase is assisted by design; a fully unattended Windows P2V is not
  promised.
- **Windows 11**: OVMF, `machine=q35`, vTPM 2.0 and Secure Boot if the origin used
  it. A new vTPM invalidates Hello/PIN credentials bound to the old one.
- **Boot repair**: if Windows does not start, boot WinPE and run
  `bootrec /rebuildbcd` and `bcdboot C:\Windows /s S: /f UEFI`. If Linux does not
  start, `grub-install` and `update-grub` from a chroot.

## Proxmox VMs and LXC

| Mode | What happens |
|---|---|
| `in_place` | The VM is stopped, volumes are reconnected read-write over NBD and every segment is rewritten verifying its SHA-256; the VM starts again. LXC is destroyed and restored with the same VMID |
| `new` | A VM is created with `qm create` from the manifest (cores, memory, BIOS/machine, network, `scsihw`, disks, `efidisk`, TPM state) and data is written into the new volumes |

:::caution[In-place restore is destructive by design]
`in_place` overwrites the guest's disks. It requires explicit confirmation in
the panel, and there is no undo other than another restore point. Prefer `new`
when you have the space and the VMID to spare.
:::

## VMware

- **New VM**: verifies the chain against the destination, uploads disks through
  the Datastore HTTP API (streaming, no temp files) and creates the VM with the
  manifest's real topology — controllers, units, firmware, NICs with their MACs.
  Optional `verify_after_restore` re-computes SHA-256 per disk.
- **In place**: requires a target VMID and destructive confirmation, no
  snapshots on the target and the same backupable disk topology. New disks are
  attached in a single atomic `ReconfigVM_Task`; success deletes the old VMDKs,
  any failure rolls back and leaves the VM intact.
- **Cross-instance**: another vCenter or standalone ESXi, with separate
  credentials delivered over mTLS for the `target` role.

Cross-hypervisor restores always create a new VM: the operator picks controller,
bus and destination storage. See [VMware ESXi/vCenter](/bdr/docs/workloads/vmware/).

## SQL Server

The panel calculates the chain by LSN continuity for the point you choose and
runs it: last full `WITH NORECOVERY`, the differential, then the log backups in
order, finishing with `WITH RECOVERY` and `STOPAT` for point-in-time recovery.
The destination can be another instance, with `WITH REPLACE` and `MOVE` to
relocate data and log files, and the restored database can have a different
name.

`master` is the exception: restoring it needs manual single-user mode, and the
engine refuses to do it automatically. Use the `master` runbook in
[SQL Server](/bdr/docs/workloads/sql-server/).

## PostgreSQL

| Mode | Use when |
|---|---|
| Clean restore (`createdb` + restore) | The destination database does not exist or must be new |
| Replace in place (`--clean --if-exists`) | You recreate an existing database over itself |

The destination can be the same instance, another instance or another machine.
Remember that a logical dump restores the database **as of the dump**: anything
committed after it is lost. Physical PITR with `pg_basebackup` plus WAL is a
roadmap item, so your finest granularity today is the dump schedule — see
[PostgreSQL](/bdr/docs/workloads/postgresql/).

## The control plane itself

Losing the control plane does not lose the backups, but it loses the catalog
that makes them usable. Recover it from two pieces:

1. **The database.** The production stack writes daily `bdr-<date>.dump` files
   with a retention of 14 through the `db-backup` service. Restore with the
   helper script while `control` is stopped:

   ```bash
   ./scripts/backup-control-db.sh restore bdr-<fecha>.dump
   ```

   Manually, it is a standard pair:

   ```bash
   pg_dump -Fc bdr > bdr.dump
   pg_restore -d bdr bdr.dump
   ```

2. **The data volume.** `bdr-control-data` holds the Kopia repository, the PKI
   (agent CA) and the secret material. **Without it, the database alone is not
   enough**: the CA cannot reissue agent identities and the repository cannot be
   opened.

With a `state.json` deployment instead of PostgreSQL, the file is the database;
import it once into an empty PostgreSQL instance with `--import-state` if you
are migrating.

Practice this before you need it: restore the last dump into a scratch database
and start an ephemeral control plane against it. The procedure and its
pre-upgrade variant are in [Upgrades](/bdr/docs/deployment/upgrades/).

## Break-glass without the control plane

When the server is gone too, the rescue ISO works on its own:

1. Boot the target from `bdr-rescue-amd64.iso`.
2. Choose **[2] Autonomous break-glass mode**.
3. Select the destination that holds the copies — **S3**, **SMB**
   (`//server/share`) or a **local folder/USB** — and enter the credentials.
4. The assistant scans the available `manifest-*.json` files, ordered by date.
5. Pick the machine and the restore point, map the physical disks and type
   `RESTAURAR`.

This path needs no panel, no database and no KRS, which is exactly why the
destination credentials must be available outside the control plane. Keep them
in the same custody as the repository key — see
[Deployment & security](/bdr/docs/deployment/security/).

## After the restore

- **Verify** the result before declaring success: hashes for files, uptime and
  console for booted machines, the calculated chain for databases. See
  [Recoverability verification](/bdr/docs/recovery/verification/).
- **Record evidence**: what was restored, from which point, how long it took and
  what intervention was needed. The audit log records the operation; the
  operator records the context.
- **Rotate credentials** if the restore followed a compromise.
- **Review the cause**: a restore that was needed is also a signal about
  exclusions, retention or monitoring.
