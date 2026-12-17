---
title: "VMware ESXi & vCenter"
description: "Agentless ESXi/vCenter backup over the vSphere API: full and CBT incremental, four consistency modes, and new, in-place or cross-instance restore."
sidebar:
  order: 5
---

BDR protects VMware VMs **without installing anything on the host**: everything
runs through the vSphere API via govmomi — NFC streaming for export, the
datastore HTTP API for restore. No VDDK, no proprietary binaries, and BDR
never touches snapshot chains it does not own.

Full and CBT incremental backups work on powered-on and powered-off VMs, with
four declared consistency modes. Restores go to a new VM, swap disks
atomically in place, or target another vCenter/ESXi instance
(cross-instance). Secrets and mTLS fit into the wider
[security model](/bdr/docs/deployment/security/).

## Instances and credentials

- Each instance is a vSphere endpoint `https://<host>/sdk` — a vCenter or a
  standalone ESXi — with username/password sealed in the control plane and a
  **linked agent** that must have network connectivity to ESXi/vCenter.
- Credentials never travel in job payloads: the agent fetches them per active
  job over the mTLS channel, with short-lived validity.
- TLS: either `verify_tls` with a registered CA (PEM), or pinning by the
  **SHA-1 fingerprint** of the host certificate — standalone ESXi issues
  certificates without IP SANs, so by IP the fingerprint is the only option.
- Capabilities are negotiated at heartbeat: `vmware:v1` (inventory, full
  backup, restore) and `vmware:cbt` (incremental). An older agent never
  receives incremental jobs.

## Consistency modes

| Mode | VM state | Mechanism | Declared consistency |
|---|---|---|---|
| `cold` | Powered off | Direct export | `cold_stopped` |
| `snapshot` | Powered on | BDR snapshot without quiesce | `crash_consistent` |
| `quiesce` | Powered on | BDR snapshot with quiescing (VMware Tools) | `filesystem_consistent`; if Tools fails → error, or `crash_consistent` with `on_quiesce_fail=fallback_crash_consistent` |
| `shutdown` | Powered on | Clean Tools shutdown → backup → power on | `cold_shutdown`; on failure, `crash_consistent` with `on_shutdown_fail=poweroff` |

The consistency **declared** in the manifest always reflects what was actually
achieved — never assumed. Temporary BDR snapshots (`bdr-<millis>`) are removed
on exit; if deletion fails they are listed as orphans in the job result and in
the panel. Snapshots that are not BDR's are never touched.

On standalone ESXi `ExportSnapshot` is not supported: the agent falls back to
`ExportVm` with the BDR snapshot active (serving the frozen state through the
delta disk); the declared consistency does not change.

## Full backup

1. VM resolution by MoRef with identity guards (`instance_uuid` /
   `bios_uuid`) so a different VM with the same name is never captured.
2. Optional CBT enablement (`enable_cbt`, idempotent) **before** the snapshot,
   so the stored ChangeId represents the captured state.
3. NFC lease with a per-host semaphore (`max_concurrent_nfc`, 2 by default —
   hostd has a hard NFC session limit).
4. Capture with the common image engine: 16 MiB segments, sparse runs with
   per-run blobs, Zero streams for zeroed ranges, SHA-256 per disk and a
   sealed manifest.
5. ChangeIds are read per disk from the frozen snapshot configuration to seed
   the next incremental.

Disks that cannot be backed up — RDM in any mode, raw device mappings,
independent disks — are preserved in the manifest with `supported=false` and
an `exclude_reason`. Restores recreate them as empty devices and in-place
restores keep the originals. **They are never silently ignored.**

## CBT incremental

- The incremental manifest **covers each disk completely**: unchanged segments
  inherit the stream (and blob) from the parent and changed ones are
  recaptured. Any point restores on its own, without replaying the chain.
- `QueryChangedDiskAreas` runs with the ChangeId persisted in the parent
  manifest and the active BDR snapshot as reference; ranges are aligned to the
  16 MiB segment boundary and merged, so each modified segment replaces whole
  parent segments.
- The chain is explicit (`base`, `parent`, `sequence`), depth-limited to 64
  with cycle detection — also on restore.
- When CBT cannot proceed, the job **degrades to a full and says so**
  (`backup_type=full` with `cbt_fallback=<reason>`): CBT unavailable (license,
  hardware, foreign snapshots), no reference snapshot, missing ChangeIds,
  changed disk topology, identity mismatch or a reset ChangeId. Connection or
  authentication errors abort the job instead of degrading it.

:::note[Honest costs of CBT]
CBT saves upload and occupied space — only modified ranges become new blobs.
There is **no source read saving**: over NFC the disk is read in full (no
VDDK), and the full per-disk SHA-256 is recomputed at every point, so
post-restore verification stays byte-exact.
:::

### Chain retention

- Deleting a point that is the base or parent of descendants is rejected
  (`E_VALIDATION`): delete the dependents first. Deleting an incremental
  removes only its exclusive blobs; when that cannot be guaranteed, only the
  manifest is deleted (blobs stay as safe orphans rather than breaking another
  chain).
- With Object Lock `GOVERNANCE` on the destination, each blob's physical
  retention is fixed at upload time: set destination retention ≥ the chain's
  lifetime, or inherited blobs from the full can expire before their
  incrementals (a restore would then fail on a missing blob — never corrupt
  data). Chain-aware retention is on the roadmap. Object Lock itself is
  described in [Storage engines](/bdr/docs/recovery/storage-engines/).

## Restore

| Mode | What happens |
|---|---|
| `new` | Verifies the chain against the destination, uploads every disk through the Datastore HTTP API (streaming, no temp files) and creates the VM with `CreateVM_Task` from the manifest's real topology: controllers in order, units, firmware, NICs with their MACs, excluded disks as placeholders with the reason. Optional `verify_after_restore` re-computes SHA-256 per disk |
| `in_place` | Requires `target_vmid` and `confirm_destructive=true`; the target VM must have no snapshots and the same backupable disk topology. New disks are attached with a **single atomic `ReconfigVM_Task`**; success deletes the old VMDKs, any failure rolls back leaving the VM intact, then optionally boots (`start_after_restore`) |
| Cross-instance | `target_instance_id` selects another VMware instance (vCenter or standalone ESXi, independent of the origin). It runs with the **`target` role**: separate credentials delivered over mTLS for reading the storage destination and writing the target hypervisor |

Storage manifests under the `vm/` namespace are self-contained, so points stay
recoverable even without the control plane (the break-glass route in
[Bare metal & rescue ISO](/bdr/docs/workloads/bare-metal/)). Cross-hypervisor restores
(VMware ↔ Proxmox ↔ physical) always create a **new VM** — the operator picks
controller/bus and destination storage; see
[Proxmox VE & PBS](/bdr/docs/workloads/proxmox/). The general procedure lives in
[Restore](/bdr/docs/recovery/restore/).

## Scheduled plans and RPO

- Plans combine cron + timezone with an optional schedule window; the panel
  offers **run now** and deletion. Jobs get anti-concurrency locks per VM and
  per agent.
- `rpo_hours` raises an `rpo_breached` alert per VM when no valid point exists
  within the objective, and auto-resolves when a fresh point arrives.
- An incremental plan chains with the VM's last point **in the same
  destination**; the first run of a chain must be a full.

## The panel

The **VMware** page manages the whole lifecycle: instances (add, connection
test, inventory), VMs with power state, guest, disks and CBT flags, manual
backups (full/incremental + consistency + retention), scheduled plans, restore
points with chain badges (`full` / `incremental #n`, consistency,
verification) and a restore wizard — new VM or in place with destructive
confirmation.

## Known limits

| Limitation | Detail |
|---|---|
| Full source read | Every backup (full and incremental) reads the whole disk over NFC — without VDDK there are no range reads |
| RDM / raw disks | Preserved and reported, never backed up (also excluded from CBT in some modes) |
| vTPM / encrypted VMs | Flagged in the manifest; recovery requires the original KMS (BitLocker may ask for its recovery key) |
| Standalone ESXi | `ExportSnapshot` degraded (fallback with active snapshot); `OvfManager` degraded (restore via datastore HTTP) |
| Object Lock + chains | Destination retention must be ≥ the chain lifetime (see above) |
| Foreign snapshots | Export serves the flattened current state; the CBT reconfig can be blocked and the job degrades to a declared full |

:::caution[In-place restore is destructive]
`in_place` detaches and replaces the VM's disks. It needs
`confirm_destructive=true`, a snapshot-free VM and an identical disk topology —
and the atomic swap rolls back on any failure, but plan a maintenance window
anyway.
:::
