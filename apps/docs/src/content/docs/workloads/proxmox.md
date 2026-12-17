---
title: "Proxmox VE & PBS"
description: "Back up Proxmox VE VMs and LXC containers with the node agent: qemu-nbd and vzdump+zstd, S3/SMB/local destinations, in-place or new restores."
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

:::note[Application-consistent VM backups]
NBD reads are crash-consistent. Quiescing the guest filesystem through the PVE
guest agent (`fsfreeze`) is on the roadmap and not available yet; until then,
plan database workloads accordingly or back up files inside the guest.
:::
