---
title: "Proxmox VE & PBS"
description: "Back up Proxmox VE VMs, LXC containers and full PVE node configurations (PVEBundle), restore onto a new empty PVE with layered safety and storage/bridge remapping, or migrate directly PVE-to-PVE."
sidebar:
  order: 4
---

BDR protects Proxmox VE workloads — `qemu` virtual machines and LXC containers
— with the regular `bdr-agent` installed **on each PVE node itself**. The node
talks directly to the backup destination: the control plane only orchestrates
jobs, catalogs restore points and drives restores, so backup data never
funnels through the server.

Two capture mechanisms cover everything the node runs. Virtual machine disks
are read directly through `qemu-nbd` while the VM keeps running; containers
are archived with `vzdump` and compressed with zstd on the fly. Both upload
segmented, SHA-256-verified data to the destination you choose — S3, SMB or a
local path — and nodes with a Proxmox Backup Server datastore can be
orchestrated against PBS instead.

## Backup modes

| Workload | Mechanism | Notes |
|---|---|---|
| qemu VM | `pvesm path` + read-only `qemu-nbd` connect, 64 MiB segments with SHA-256 | The VM stays powered on; the read is snapshot-consistent with the volume at that instant (crash-consistent) |
| LXC container | `vzdump --stdout --mode snapshot` (falls back to `stop` when the storage cannot snapshot), zstd compression in flight | The archive streams straight to the destination; no local dump file |
| PVE host config | `tar.zst` of `/etc/pve`, `/etc/network/interfaces*`, `fstab`, `modprobe.d`, crontabs + `sqlite3 .backup` of `config.db` (`Kind: pve_host`) | Segmented & SHA-256 verified; restored in safe layers with automatic pre-restore rollback |
| PBS datastore | The control plane calls `vzdump` with a PBS storage; catalogs snapshots and runs verify/prune/gc | The data path is node → PBS; the control plane only orchestrates |

### What the agent captures for a VM

- The VM configuration (`qm config`) is stored raw in the manifest: cores,
  memory, BIOS, machine type, network, disks and their sizes.
- Each disk is resolved with `pvesm path`, connected read-only to `/dev/nbdN`
  and captured in 64 MiB segments with SHA-256, uploaded streaming — no local
  staging space needed.
- Entirely zero segments are not uploaded, and segments whose hash is already
  in the destination are not re-uploaded (per VM and destination): repeated
  backups only transfer the segments that changed.
- When the run finishes, `manifest-<id>.json` is uploaded and the restore
  point is registered in the panel.

### What changes for LXC

`vzdump` emits an uncompressed tar to stdout. The agent compresses it with
zstd while segmenting and uploads the archive with SHA-256 per segment.
Restoring re-downloads the archive, verifies every segment and reinstates the
container with `pct restore`.

## Destinations

VM and LXC backups land on any of the [storage engines](/bdr/docs/recovery/storage-engines/)
BDR supports:

- **S3** bucket — Object Lock `GOVERNANCE` recommended, multipart uploads with
  cross-day resume.
- **SMB** share (`//server/share`).
- **Local path** on the node (NAS mount, USB…).

For PBS-orchestrated backups the datastore lives on Proxmox Backup Server;
role-scoped PBS tokens separate backup, catalog/restore and verify/prune/gc,
and live-restore is used when the node supports it.

## Restore

Every VM and container backup registers a restore point. Restores run in two
modes:

### In place (`in_place`)

The VM is stopped, each volume is reconnected read-write via NBD and every
segment is rewritten **verifying its SHA-256**; the VM starts again
afterwards. For LXC, the container is destroyed and restored with the same
VMID.

:::caution[Destructive by design]
`in_place` overwrites the guest's disks. The panel asks for explicit
confirmation before running it.
:::

### New instance (`new`)

The VM is created with `qm create` using the configuration stored in the
manifest — cores, memory, BIOS/machine, network, `scsihw`, disks of the
original size on the storage you pick, including `efidisk` and TPM state —
and the data is written into the new volumes. The VMID is allocated
automatically (`qm nextid`) or the one you indicate, and the result is ready
to boot. For LXC, a new container is created from the same archive.

In the panel: **Proxmox → Points** on the VM row, pick the point, choose mode
and target instance, then **Restore**. The general procedure is documented in
[Restore](/bdr/docs/recovery/restore/).

## Requirements

- The BDR agent installed on the PVE node (Linux installer from
  **Computers → Add computer**), running as a systemd service as root and
  enrolled with the server over mTLS.
- The node must reach both the control plane and the backup destination
  (S3, SMB or NAS).
- The `nbd` kernel module loaded on the node:

```bash
modprobe nbd max_part=8
echo nbd >> /etc/modules-load.d/bdr.conf
```

- Volumes of file or block type managed by PVE (`local-lvm`, `local`, NFS…).
  ZFS works too: ZVOL volumes are exposed over NBD.
- A PVE API token for the instance, least privilege and restricted paths (see
  [Deployment & security](/bdr/docs/deployment/security/)).
- For PBS: a datastore reachable from the node and role-scoped tokens
  (backup, reader for catalog/restore, operator for verify/prune/gc).

## Set it up in the panel

1. **Proxmox → Add instance**: PVE URL and API token, then test the
   connection. The inventory lists nodes, storages, bridges and guests — VMs
   and LXC containers.
2. Install the agent on the node and select it in
   **Proxmox → Edit instance → Node agent**.
3. Pick the **VM backup destination** on the instance card.
4. Press **Backup** on any VM or container; the job appears in **Jobs** with
   per-segment progress (`disk 0: segment N`), and the point shows up under
   **Points**.

Manual backups run from the VM row; recurring backups use the general plan
scheduler (cron, schedule windows, GFS retention). If you are setting up BDR
for the first time, [Your first backup](/bdr/docs/quick-start/first-backup/) walks
through agents and destinations.

## P2V: physical machines into Proxmox VMs

Image manifests (`Kind: image`) and VM manifests (`Kind: vm`) share the same
format, so the tools that write a backup into a VM volume can also deploy a
physical machine into a new one — and the other way around:

- A machine captured live with VSS (Windows) or filesystem snapshots (Linux)
  is restored as a Proxmox VM; the restore creates it with **OVMF or SeaBIOS**
  firmware and a **vTPM 2.0** device when the guest requires it (Windows 11),
  moving `efidisk` and `tpmstate` as complete copies next to the data disks.
- Windows boots first with SATA + e1000 (stock drivers, avoids
  `0x7B INACCESSIBLE_BOOT_DEVICE`) and switches to VirtIO afterwards; Linux is
  created with VirtIO and adjusted via chroot when needed.

The full picture — image capture, the rescue ISO as the universal fallback and
the restore routes — is in [Bare metal & rescue ISO](/bdr/docs/workloads/bare-metal/).

## Full PVE node backup, bundles & PVE → PVE migration

Beyond single-guest backups, BDR can back up, restore and directly migrate an
**entire Proxmox VE node** — its host configuration plus either all guests or a
selection of VMs and LXC containers.

### Full or selective PVE backup (`PVEBundle`)

From **Proxmox**, use the checkboxes on the VM/LXC table (or leave all
selected) and click **Backup PVE…** to create a `PVEBundle` orchestrated
sequentially (`PVEOperation`):

- **Host configuration (`BACKUP_PVE_HOST`):** captures `/etc/pve` (`datacenter.cfg`,
  `user.cfg`, `domains.cfg`, `tfa.cfg`, `storage.cfg`, `firewall/`, `sdn/`,
  `jobs.cfg`, `nodes/<node>/`), optional storage secrets (`/etc/pve/priv/storage/*.pw`),
  system files (`/etc/network/interfaces*`, `hosts`, `fstab`, `modprobe.d`,
  crontabs), and a consistent snapshot of `/var/lib/pve-cluster/config.db` via
  `sqlite3 .backup`.
- **Selected guests:** backs up each selected QEMU VM (`BACKUP_VM`) and LXC
  container (`BACKUP_LXC`) one by one and links all restore points into the
  bundle.

### Restoring onto a new empty PVE (layered & safe)

Overwriting `/etc/network/interfaces` or `config.db` blindly on a new node with
different NICs or hostname would break management connectivity. From **Bundles →
Restore to PVE…**, BDR applies host configuration in **safe layers**:

- **Automatic pre-restore rollback:** before changing `/etc/pve` on the target,
  the agent saves a rollback tarball in `/var/backups/bdr-pve-pre-restore-<ts>.tar.zst`.
- **Selectable portable layers:** users/ACLs (`user.cfg`, `domains.cfg`, `tfa.cfg`),
  firewall (`cluster.fw`, `nodes/<src>/host.fw` adapted to `nodes/<dst>/host.fw`,
  and `<vmid>.fw` remapped if needed), datacenter settings, SDN, and PVE `jobs.cfg`.
- **Safe remote storage merge:** `nfs`, `cifs`, `pbs`, `iscsi`, `cephfs`/`rbd`
  definitions (and their `.pw` secrets) are merged into `/etc/pve/storage.cfg`
  only if absent, leaving destination local storages (`local`, `local-lvm`,
  `local-zfs`) untouched.
- **System & network staging:** `/etc/network/interfaces`, `fstab`, `corosync.conf`
  and `config.db` are placed in `/var/backups/bdr-pve-restore/<op-id>/` for
  manual review without disrupting the target node's management IP.
- **Storage, bridge & VMID remapping:** map source storages (`DATA1 → local-lvm`)
  and bridges (`vmbr1 → vmbr0`), and choose the VMID policy (`preserve_or_auto`
  by default, `preserve_or_fail`, or `auto`). Restored machines stay powered off
  by default (with optional **Start after completion** and **Disconnect NICs (`link_down`)**).

### Direct PVE → PVE migration

From **Proxmox → Migrate PVE…**, you can migrate host configuration layers and
selected QEMU VMs and LXC containers directly from a source PVE to a target PVE
without intermediate backup storage:

- Streams through `bdr-control`'s in-memory `MigrateRelay` (0 bytes written to
  the server disk) with SHA-256 verification for host config
  (`MIGRATE_PVE_HOST_SEND`/`RECV`), QEMU VMs (`MIGRATE_PVE_SEND`/`RECV`) and LXC
  containers (`MIGRATE_LXC_SEND`/`RECV`).
- Executes sequentially step by step (`PVEOperation`), creating each relay
  session on demand, with live progress, **Cancel**, and **Retry failed**
  support.

:::note[Application-consistent VM backups]
NBD reads are crash-consistent. Quiescing the guest filesystem through the PVE
guest agent (`fsfreeze`) is on the roadmap and not available yet; until then,
plan database workloads accordingly or back up files inside the guest.
:::
