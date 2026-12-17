---
title: "Storage engines"
description: "Where BDR keeps backups: a real Kopia repository on a local path, an SMB share or S3 with Object Lock, shared by all agents or isolated per agent."
sidebar:
  order: 1
---

Every backup BDR takes ends up in a **repository**: an encrypted, deduplicated
store that the control plane can browse, verify and restore from. This page
covers how that repository works, the two ways of exposing it to agents, and
the three kinds of destination you can register in the panel.

The repository is not a folder of tarballs. It is a **real Kopia repository**,
written by the pinned Kopia binary that ships with BDR; the control plane
orchestrates it instead of reimplementing it. File plans produce Kopia
snapshots, while image, VM, LXC and database jobs write their own manifests and
segments to the same destinations, so one storage policy covers the whole
estate.

## What the engine guarantees

| Property | What it means for you |
|---|---|
| Content-defined deduplication | Identical blocks are stored once, no matter how many machines or snapshots contain them |
| zstd compression | The agent compresses data before it leaves the machine |
| Client-side encryption | Data is encrypted before upload; the server stores ciphertext and cannot read it |
| Incremental snapshots | After the first run, only changed blocks travel to the repository |
| Immutable manifests | Disk layout, firmware and restore hints are recorded and never rewritten in place |
| Pinned engine | Kopia runs as a version-pinned subprocess, not as a forked library |

Encryption keys are part of the control plane's custody, not of the destination:
whoever holds the repository without the key holds unreadable blobs. That is
why the key ceremony matters — see
[Deployment & security](/bdr/docs/deployment/security/).

## Two ways to expose the repository

### Filesystem mode

In `filesystem` mode every agent opens the repository directly with the same
repository password (`BDR_KOPIA_PASSWORD`). There is no extra service to run and
no certificate to distribute: the agent connects to the local path or S3
destination, writes its snapshots and reads them back for restores.

The trade-off is isolation. Sharing the repository password means any agent can
read any snapshot in that repository, and a revoked machine keeps a working
credential until the password is rotated for everyone. Filesystem mode fits a
lab, a single-tenant deployment or a set of machines that already belong to the
same trust domain.

### Kopia Repository Server

With `BDR_KOPIA_KIND=server`, a **Kopia Repository Server** (KRS) sits in front
of the same repository over HTTPS. Each agent receives its **own username and
password** and only sees its own snapshots. The control plane manages those
users automatically:

| Event in the panel | What happens to the KRS user |
|---|---|
| Credentials delivered to an agent | User created with its own credentials |
| Credential rotation | Password updated, old one stops working |
| Agent revoked | User deleted from the server |

The server needs a TLS certificate and the fingerprint agents pin. Generate the
certificate once, keep it in the data volume, and announce the mode with three
variables:

```bash
export BDR_KOPIA_KIND=server
export BDR_KOPIA_SERVER_URL=https://bdr.example.test:51515
export BDR_KOPIA_SERVER_FP=sha256:...
```

`BDR_KOPIA_SERVER_URL` must be reachable **from the agents**, not only from the
server itself. The full list of variables is in
[Environment variables](/bdr/docs/reference/environment/).

Operational details worth knowing:

- The server refreshes its user catalog periodically, so a job that starts
  immediately after a rotation can fail once and recover on the next attempt.
- Revoking a user takes effect through that refresh; rotating the credentials
  (`POST /admin/agents/{id}/repo-credentials/rotate`) is the immediate way to cut
  an agent off.
- Kopia does not bind the hostname in the handshake: stolen credentials expose
  that agent's data from any host, but nothing else.
- The KRS is a single point of failure for **backups**, not for break-glass
  restores: the rescue ISO reads the destination directly.

:::caution[One repository, one trust domain]
The per-user ACL isolates manifests and policies, not contents. Deduplicated
contents are global by content ID, so an agent that knows an ID could read
another agent's content. Treat every agent of a repository as belonging to the
same trust domain, or run separate repositories per group.
:::

### Which mode fits

| | `filesystem` | `server` (KRS) |
|---|---|---|
| Credentials | One repository password for all agents | One user and password per agent |
| Visibility | Every agent sees every snapshot | Each agent sees only its own snapshots |
| Extra service | None | KRS container or service, port `51515` |
| TLS | Not needed for the repository | Certificate plus pinned fingerprint |
| Revocation | Rotate the shared password | Delete or rotate that agent's user |
| Best for | Lab, single trust domain, smallest footprint | Production with several teams or tenants |

Both modes use the same on-disk repository format, so the choice is about who
can reach the data, not about what is stored.

## Destinations

A destination is where the repository lives. The panel registers three shapes:

| Destination | `kind` | How BDR writes | Object Lock | Typical use |
|---|---|---|---|---|
| Local path / NAS | `filesystem` | Kopia repository directly; image segments as files | No | Fast restores on the LAN |
| SMB share | `filesystem` (`//server/share`) | Native SMB client, no mount | No | Existing Windows file servers |
| S3-compatible | `s3` | Multipart uploads, resumable across days | `GOVERNANCE` (optional) | Off-site copy and ransomware defence |

### Local paths and NAS

A physical path is an absolute directory on a disk, a mounted NFS export or a
NAS volume, optionally with a prefix that becomes a subdirectory. The path must
be reachable both from the control plane (which browses and verifies) and from
the agents that write to it.

This is the lowest-latency destination and the natural home for the main
repository. It has no Object Lock: immutability depends on the repository's own
retention and on NAS snapshots, so protect the volume at the storage layer if
you need a rollback that the backup software cannot undo.

### SMB shares

An SMB destination is written as `//server/share[/sub]` or `smb://…`. BDR uses
a native SMB client with NTLM authentication (user, encrypted password and
optional AD/workgroup domain), so the share is **not mounted** and root is not
required on the host.

- Valid for image, VM and LXC backups, verification and deletion.
- Repository replication over SMB uses `kopia sync-to rclone`, which requires
  `rclone` on the server.
- It does **not** expose a Kopia repository directly, so file plans need S3 or
  a local path. Image and VM plans are unaffected.

### S3 and Object Lock

An S3 destination stores endpoint, bucket, encrypted credentials, prefix and an
optional Object Lock policy. Uploads are multipart and per segment, with a
timeout per attempt instead of a global cap, so a slow link does not abort a
large disk. Ceph RGW and Hetzner-compatible endpoints are the validated
implementations.

Two properties make S3 the off-site leg of a 3-2-1 design:

- **Cross-day resume.** An interrupted upload continues where it stopped,
  reusing already uploaded objects by key and SHA-256. A multi-day transfer over
  a home-grade link does not restart from zero after a cut.
- **Object Lock `GOVERNANCE`.** Once an object is written with a retention
  period, deleting it is denied to normal users until the period expires — even
  for the backup software itself.

The bucket is not created by BDR or by Kopia: it must exist **with Object Lock
enabled and versioning on**. Object Lock cannot be enabled after the fact on
most providers, so create the bucket correctly the first time.

| Mode | Protection | Reversible | When to use |
|---|---|---|---|
| `GOVERNANCE` | Deletion blocked for normal users | Yes, with privileged credentials | Default for ransomware defence |
| `COMPLIANCE` | Nobody can shorten or delete before expiry | No | Only when a legal requirement demands it |

:::tip[Match the lock period to the retention you promise]
A lock that outlives the GFS policy leaves versions nobody can delete, and you
pay for them. A lock shorter than the retention window leaves the oldest copies
deletable. Decide both numbers together, then measure growth in the panel.
:::

Object Lock protects against stolen API credentials and a compromised backup
account. It does not protect against a total compromise of the provider account
itself; document that limit instead of assuming otherwise.

## Virtual machines and databases

VM and database jobs do not use the Kopia snapshot model, but they use the same
destinations:

- **Proxmox VMs and LXC** stream to S3, SMB or a local path — see
  [Proxmox VE & PBS](/bdr/docs/workloads/proxmox/).
- **VMware** disks stream to a datastore destination, with full and CBT
  incremental chains — see [VMware ESXi/vCenter](/bdr/docs/workloads/vmware/).
- **PBS-orchestrated** backups live in the PBS datastore. Its S3 datastore needs
  a persistent local cache of 64–128 GiB, can be used by one PBS instance at a
  time, and does not document Object Lock; immutability there is a bucket
  policy or a second PBS decision.
- **SQL Server and PostgreSQL** write native backups and dumps to S3, SMB or a
  local path — see [SQL Server](/bdr/docs/workloads/sql-server/) and
  [PostgreSQL](/bdr/docs/workloads/postgresql/).

## Replication and 3-2-1: roadmap

The current product writes each plan to the destination you choose. You can
already keep a copy on S3 by making S3 the destination of the jobs that need it,
with Object Lock on the bucket.

**Scheduled replication from the main repository to S3 with Object Lock, chain
verification and the complete 3-2-1 model is Phase 3 roadmap**, not a shipped
feature. Kopia's `sync-to` primitive exists and is what the design builds on,
but the orchestrated job — singleton, exclusive window, lag alerts, delete
propagation aligned with GFS — is not available today. Do not write a runbook
that assumes it.

## Day-to-day operation

| Task | Where |
|---|---|
| See repository size and growth | Panel → repository / destination usage |
| Verify restore points | **Restore points → Verify** (see [Recoverability verification](/bdr/docs/recovery/verification/)) |
| Adjust how long copies live | Plan retention (see [Schedules and GFS retention](/bdr/docs/recovery/retention/)) |
| Rotate credentials | Agent card → rotate repository credentials |
| Restore without the control plane | Rescue ISO (see [Restore procedures](/bdr/docs/recovery/restore/)) |

Alert when a repository approaches its capacity and when a destination stops
accepting writes; a full repository does not corrupt data, but it stops
protecting it.
