---
title: "Schedules and GFS retention"
description: "How BDR decides when a backup runs and how long it lives: cron plans, schedule windows, group inheritance, GFS retention and its interaction with dedup."
sidebar:
  order: 2
---

A backup policy has two halves. The schedule answers **when** a copy runs; the
retention answers **how long** it stays recoverable. Both live in the same plan,
which is why tuning one without the other is the usual cause of a repository
that grows too fast or a history that is too short when you need it.

This page covers cron plans, schedule windows, group inheritance and GFS
retention, and explains why deleting a restore point does not immediately free
space in a deduplicated repository.

## Plans, windows and groups

A plan binds a workload (files, full image, VM, database), a destination, a cron
expression with its timezone, an optional schedule window and a retention
policy. It is assigned to a computer or to a **group**, and every run creates a
restore point in the catalog.

### Cron and windows

- The cron expression decides the cadence: hourly for volatile data, nightly for
  servers, weekly for archives.
- The **schedule window** restricts the hours in which a scheduled run may
  start. Use it to keep backups out of business hours, out of the maintenance
  slot and out of the window reserved for replication.
- Jobs take anti-concurrency locks per agent (and per VM), so a plan cannot
  overlap itself on the same machine.
- **Backup now** runs outside the schedule on purpose: it ignores the window but
  still uses the same destination and retention.

### Groups with hierarchy

Groups can contain other groups, and a plan assigned to a parent applies to
every descendant. This is how a single plan protects a whole layer — every web
server of a delegation, every workstation of a site — without creating one plan
per machine.

| Assignment | Effect |
|---|---|
| Plan on a group | Applies to the group and every nested group |
| Plan on a computer | Applies to that computer only |
| Two plans on the same computer | Both run; each keeps its own restore points and retention |

Because inheritance follows the tree, move a machine between groups and it
picks up the plans of its new parent. Check the effective plan list on the
computer card after reorganizing groups; a machine can end up with more backups
than intended, not fewer.

## GFS retention

GFS (grandfather-father-son) keeps a thinning ladder of copies instead of every
run. BDR applies it per plan and per agent, with these defaults:

| Class | Copies kept | Typical purpose |
|---|---|---|
| Daily | 7 | Undo a bad change from this week |
| Weekly | 4 | Reach back a month |
| Monthly | 6 | Reach back half a year |
| Yearly | 1 | A copy for audits or the tax year |

The policy is configurable per plan. The rules that always hold:

- The **most recent** restore point is kept regardless of the ladder.
- Cleanup runs after each backup and again during repository maintenance.
- A point with a **pending verification** or **pinned** by an operator is never
  deleted by retention.
- A point inside an Object Lock period is not deleted until the lock expires,
  whatever the policy says.
- Image, VM and database points follow their own chains; a point that is the
  base of a chain cannot be removed while dependents exist.

### Configuring it in the panel

1. **Plans → Create plan** (or edit an existing one).
2. Choose the workload type and destination.
3. Set the cron and, if needed, the schedule window.
4. Set the retention classes: daily, weekly, monthly, yearly.
5. Assign the plan to a computer or a group and run a first backup.

Retention changes apply to future cleanup passes. Shortening it does not delete
anything retroactively until the next cleanup; lengthening it does not resurrect
points that were already pruned.

## Retention and deduplication

Deduplication and retention interact in a way that surprises operators: deleting
restore points is cheap, but it does not return space immediately.

| Action | What happens to the data |
|---|---|
| Delete one restore point | Its snapshot or manifest goes away; blocks still referenced by other points stay |
| Delete the oldest points of a plan | Shared blocks remain as long as any surviving point references them |
| Retention prunes automatically | Same as above, on the schedule |
| Repository maintenance (GC) | Reclaims blocks that no snapshot references any more |
| Delete the repository itself | Everything, including the base every snapshot depends on |

Practical consequences:

- A repository that looks oversized after a retention change usually needs a
  maintenance pass, not a manual cleanup.
- Maintenance needs free space of its own; plan capacity for it, not only for
  backups.
- **Never delete repository files by hand** to "make room". The repository is a
  content-addressed store: removing packs breaks every snapshot that references
  them, including ones retention was keeping.

:::caution[Do not clean a repository during an incident]
If ransomware or a compromised account is suspected, do not delete, prune or
"repair" the repository. Isolate the machines, verify the lock and the versions,
identify the last clean point and restore it to an isolated network. Cleanup
comes after the incident, with the evidence preserved.
:::

## Immutability with Object Lock

When the destination is S3 with Object Lock, each object gets a retention period
**at upload time**. Deleting a restore point inside that period is denied; with
`GOVERNANCE` a privileged credential can bypass it, with `COMPLIANCE` nobody
can.

That changes how you plan retention:

- The lock period must be **at least as long as the GFS window** you promise.
  A lock that expires earlier leaves the oldest copies deletable; a lock that
  lasts longer leaves versions you cannot delete and still pay for.
- For image and VM chains, the lock is fixed per blob, not per chain. Set the
  destination retention to the chain's lifetime, or blobs inherited from the
  full can expire before the incrementals that need them — a restore then fails
  cleanly on a missing blob instead of returning bad data.
- Chain-aware retention is on the roadmap; until it ships, the chain lifetime is
  an operator decision, not something the policy computes for you.
- Object Lock protects against stolen API credentials and a compromised backup
  account, not against a fully compromised provider account.

:::tip[Two numbers, one decision]
Decide the GFS ladder and the lock period together, write both down, and review
them when the repository growth crosses a threshold. Most Object Lock cost
problems are a lock that nobody aligned with the retention policy.
:::

## Reading usage from the panel

The panel shows repository size and growth per destination, and alerts when a
repository crosses its capacity threshold. Watch three signals:

| Signal | What it usually means |
|---|---|
| Steady growth after a retention change | Maintenance has not reclaimed blocks yet, or the lock period is longer than the policy |
| Sudden jump after a new plan | A large workload or a low dedup ratio; check what the plan includes |
| Growth that outpaces the data | Exclusions missing (caches, temp, pagefiles) or many small changes in large files |

Sizing follows the same logic as the storage design: unique data, divided by the
dedup ratio, plus repository overhead, plus the retention and lock versions,
plus room for maintenance. Measure the ratio per workload instead of assuming
it; it is the most sensitive variable in the estimate.

## Retention checklist

| Check | Why |
|---|---|
| Every plan has an explicit retention | Defaults are a starting point, not a policy |
| The newest point is always kept | Retention never leaves a machine unprotected |
| Critical workloads keep a monthly copy | Ransomware and silent corruption are found late |
| Lock period aligned with GFS | Avoids undeletable storage and premature expiry |
| Capacity alert configured | A full repository stops protecting, even if it does not corrupt |
| Verification scheduled before pruning | Do not prune the only copy you never tested |

To prove that what retention keeps is actually recoverable, continue with
[Recoverability verification](/bdr/docs/recovery/verification/). To see where the copies live,
see [Storage engines](/bdr/docs/recovery/storage-engines/).
