---
title: "Bare metal & rescue ISO"
description: "Full image capture of physical machines and recovery with the official rescue ISO: bare-metal restore, P2V to Proxmox and break-glass without the server."
sidebar:
  order: 6
---

The image engine captures whole machines — boot partitions included — and the
official rescue ISO (`bdr-rescue-amd64.iso`) puts them back: onto the same or
different physical hardware, into a Proxmox VM, or without any control plane
at all when everything else is gone (break-glass).

## Image capture

The agent captures a full image in a plan of type **Full image**
(**Plans → Create plan**), choosing the destination (**S3**, **SMB** or a
physical path/NAS) and optionally which disks to capture (e.g. `0` or `0, 1`;
empty = all fixed disks).

| Mode | Platform | What it captures | Consistency |
|---|---|---|---|
| `vss_volumes` | Windows | Raw disk layout + every volume from a VSS snapshot (incl. ESP and recovery partitions) | Application |
| `raw_disk` | Windows | The entire physical disk, incl. unallocated space and ciphertext (BitLocker) | Crash |
| `lvm_volumes` | Linux | Layout + every logical volume from an LVM snapshot | Application |
| `btrfs_volumes` | Linux | Layout + subvolumes from a snapshot | Application |
| `zfs_volumes` | Linux | Layout + datasets from a snapshot | Application |
| `crash_direct` | Linux ext4/XFS without LVM | Layout + direct read | Crash (explicit warning) |

The plan picks the mode; the agent can degrade when the plan allows it. The
Windows default (`vss_volumes`) preserves **GPT/MBR/ESP/MSR/WinRE**: the
partition table, GUIDs and every boot-critical partition travel in the
manifest.

### Streams, exclusion and verification

- Data is captured as **sparse 4/16 MiB streams with SHA-256**: zero regions
  are not transferred (written as zeros on restore) and each segment is
  verified before being written back.
- Folder exclusion uses the **NTFS bitmap**: excluded folders (e.g.
  `C:\DATA`) are zeroed at upload — together with `pagefile.sys`,
  `hiberfil.sys`, `swapfile.sys` and NTFS free space — and pruned on restore,
  where the root folder survives with its original permissions.
- The immutable manifest records the disk layout, the security posture (boot
  mode, Secure Boot, TPM, BitLocker/LUKS with custody state) and restore hints
  (expected firmware, VirtIO needs, first-boot bus/NIC). Interrupted runs
  resume per segment.

File-level restore from these machines is covered in
[Windows files & VSS](/bdr/docs/workloads/files-vss/); storage options in
[Storage engines](/bdr/docs/recovery/storage-engines/).

## The rescue ISO

`bdr-rescue-amd64.iso` is a **single-session hybrid BIOS+UEFI** image
(~230 MB): the same ISO restores Windows and Linux machines. Download it from:

1. **Restore points → Restore computer → Step 1: Download rescue ISO**, when
   restoring an image point.
2. **Computers → Rescue media (ISO)** or
   **Settings → Backup → Bare-metal boot media**, to prepare a USB in
   advance.
3. Air-gapped networks: drop the ISO into the server's `--downloads-dir`;
   `bdr-control` serves it on the LAN with HTTP `Range` resume. Otherwise the
   download endpoint redirects to the matching GitHub release.
4. Directly from GitHub Releases:
   [bdr-rescue-amd64.iso](https://github.com/juansoler/bdr/releases/latest/download/bdr-rescue-amd64.iso)
   (verifiable with `SHA256SUMS`).

Write it to a ≥1 GB USB with Balena Etcher, Ventoy, Rufus (DD mode) or plain
`dd`:

```bash
sudo dd if=bdr-rescue-amd64.iso of=/dev/sdX bs=4M status=progress oflag=sync
```

On servers with out-of-band management, mount it as a virtual CD/DVD in iDRAC,
iLO, IPMI — or attach it to a VM in Proxmox, VMware or Hyper-V.

## Restoring with the TUI

Boot the target machine from the ISO: the network comes up by DHCP and the
**BDR Rescue** assistant (`bdr-agent rescue`) opens on `tty1`, with two modes.

### Assisted mode (recommended)

1. In the panel (**Restore points → Restore computer**), press
   **Generate rescue code**: a single-use `BDR-XXXX-XXXX-XXXX` code, valid for
   2 hours by default.
2. Choose **[1] With rescue code from the BDR panel**, enter the server URL
   and the code.
3. Review the origin summary (disks, sizes, `UEFI`/`BIOS` boot mode), map
   every backed-up disk to a physical target disk — the rescue USB shows as
   protected — and confirm by typing `RESTAURAR`.

### What the engine does

- **Direct streaming, no intermediate space**: each 64 MiB segment is
  downloaded (7 automatic retries on network cuts) and written at its exact
  offset; `Zero` regions are written locally without transferring data.
- **Physical bit-for-bit verification**: the kernel page cache is dropped, the
  written sectors are re-read and the SHA-256 of every segment plus the linear
  disk SHA-256 is checked. **ESC** during the restore skips the re-read (the
  final summary says so); unattended runs use `--no-verify`.
- **Pruning and boot repair**: excluded folders are pruned inside, the
  secondary GPT header is relocated to the end of a larger disk
  (`sgdisk -e`), and on UEFI a NVRAM entry is registered pointing at the
  **real loader inside the restored ESP** (`shimx64.efi`, `grubx64.efi`,
  `systemd-bootx64.efi` or `bootmgfw.efi`; the shim is preferred to keep
  Secure Boot intact). With no prior entries the new one goes first in
  `BootOrder`; otherwise the order is respected.
- **Audit**: assisted mode reports the result to the server, recorded as
  `baremetal.restored`.

### Network: NetBird and the clock

- If the server lives on a NetBird mesh, option **4** of the assistant joins
  the live environment to the mesh with a **setup key** before redeeming the
  code. The key is passed only to the process (`NB_SETUP_KEY`) and never
  written to disk; the hostname `bdr-rescue-<4 hex>` avoids replacing the
  original machine's peer.
- S3 rejects requests whose clock is more than 15 minutes off: the live
  syncs time at boot (against `bdr.ntp` or `pool.ntp.org`), before redeeming
  the code (using the server's `Date` header — works on isolated networks) and
  manually with option **5**.

### CLI automation

The assistant accepts kernel cmdline parameters (`bdr.server=…`,
`bdr.code=…`, `bdr.disk_map=0=/dev/nvme0n1`, `bdr.yes=1`) for PXE flows, or
runs directly from any live Linux:

```bash
curl -fsSL "https://bdr.example/api/v1/download/agent/linux-amd64" -o /tmp/bdr-agent
chmod 0755 /tmp/bdr-agent
sudo /tmp/bdr-agent rescue \
  --server "https://bdr.example" \
  --code "BDR-XXXX-XXXX-XXXX" \
  --disk-map "0=/dev/nvme0n1" --yes
```

Fully offline flows can pre-download with `bdr-agent image-fetch` and write
with `bdr-agent image-write --segments-dir DIR --target /dev/sda [--disk 0]
--yes`.

## Restore routes

| Route | When | How |
|---|---|---|
| Bare metal | Same or replacement hardware | Rescue ISO → TUI → disk mapping → streaming restore + boot repair |
| P2V to Proxmox | Move the machine into a VM | Restore the image point as a VM from the panel (OVMF/SeaBIOS, vTPM) — see [Proxmox VE & PBS](/bdr/docs/workloads/proxmox/) |
| Rescue ISO inside a VM | The PVE agent is unavailable | Create an empty VM, boot the ISO, restore inside onto `/dev/sda` or `/dev/vda` |
| Break-glass | The control plane is down | TUI option **[2]** against NAS/S3 — see below |

## Break-glass: restoring without the control plane (RF-23)

If the server, its database or the repository front-end are gone, the ISO
reaches the destination directly:

1. Choose **[2] Autonomous break-glass mode** in the assistant.
2. Pick the destination type where the backups live — **S3**, **SMB**
   (`//server/share`) or a **local folder/USB** — and enter its credentials.
3. The assistant scans every `manifest-*.json` found, ordered by date; choose
   the machine and restore point, map the disks and type `RESTAURAR`.

The ISO embeds **no secrets**: the custodied key material is entered at
runtime (the master key can be reconstructed from Shamir shares, 3 of 5). Key
custody is described in [Deployment & security](/bdr/docs/deployment/security/).
After a break-glass, record the incident and rotate the key — re-splitting
the shares.

:::caution[Disk mapping is final]
The restore overwrites the physical disks you map. The assistant shows each
disk's identity and protects the rescue USB, but double-check the mapping
before typing `RESTAURAR`.
:::

## First boot

- Remove the USB (or unmount the virtual ISO) before rebooting.
- Boot in the **same firmware mode** as the origin (`UEFI`/`BIOS`); the
  assistant warns about mismatches.
- Each target disk must be **at least as large** as the captured one; if it is
  larger, the original partition sizes are kept and you can grow volumes
  afterwards (`diskpart` on Windows, `growpart` + `resize2fs`/`xfs_growfs` on
  Linux).
- Block-level capture preserves BitLocker/LUKS ciphertext: keep the recovery
  key at hand when booting on different hardware.

:::tip[Verify before you need it]
Drill a restore of a small machine — or a boot test in an isolated VM — while
everything works. Recoverability verification is described in
[Restore](/bdr/docs/recovery/restore/).
:::
