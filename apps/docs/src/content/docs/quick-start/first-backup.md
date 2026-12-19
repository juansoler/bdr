---
title: Add a machine and run your first backup
description: Enroll your first agent from the panel, organize machines into groups and plans, and verify that your first restore point is recoverable.
sidebar:
  order: 3
---

With the server running — [Docker](/bdr/docs/quick-start/docker/) or
[native binary](/bdr/docs/quick-start/binary-install/) — you can protect your first machine. The
flow is the same on every platform: generate a single-use installer from the
panel, run it on the machine, file the machine into groups and plans, and
confirm that the first restore point is actually recoverable.

## 1 · Generate the installer in the panel

In the panel, open **Computers → Add computer**, pick the platform and copy the
one-liner it generates. The enrollment token travels embedded in the command
and is single-use: every installer works exactly once, for one machine.

On the machine to protect — Linux:

```bash
# Two steps: download to a file and run (works with or without sudo)
curl -fsSL "https://bdr.example/api/v1/download/installer/linux-amd64/<TOKEN>" -o /tmp/bdr-install.sh && sudo bash /tmp/bdr-install.sh
```

Windows — PowerShell as administrator:

```powershell
irm "https://bdr.example/api/v1/download/installer/windows-amd64/<TOKEN>.ps1" | iex
```

:::caution[Installers are single-use and not re-runnable]
If the machine already has an enrolled agent, the installer **asks** in an
interactive terminal whether to forget the previous server and enroll the
machine with the new one — confirming deletes the old configuration and mTLS
identity. Without an interactive terminal it aborts instead of creating a
duplicate computer. Force a brand-new enrollment with `BDR_FORCE_REENROLL=1`
only if you really want a second entry for that machine.
:::

The agent installs as a system service on the machine: systemd on Linux,
launchd on macOS, and a Windows service with automatic recovery after failures.

:::tip[Prefer Chocolatey or Homebrew?]
You can also install `bdr-agent` via **Chocolatey** (Windows) or **Homebrew** (macOS/Linux, tap `juansoler/bdr`). Package-managed installs disable self-update (`BDR_NO_SELFUPDATE=1`) so upgrades happen via `choco upgrade` / `brew upgrade` — see [Package managers](/bdr/docs/quick-start/package-managers/).
:::

## 2 · Enrollment and inventory

The agent enrolls over mTLS with the single-use token, publishes its first
heartbeat and appears in the panel seconds later. Right away it reports an
inventory that is refreshed on enrollment, periodically and whenever the
machine changes:

| Group | What you get |
|---|---|
| Host | Hostname, operating system, architecture, uptime, agent version |
| Disks | Model, serial, size, bus, partition layout (GPT/MBR), mount points |
| Security | Firmware (UEFI/BIOS), Secure Boot, TPM presence and version |
| Disk encryption | BitLocker per volume on Windows, LUKS on Linux |
| Network | Interfaces, MAC and IP addresses |

The inventory history is stored by hash, for auditing and for the preflight
checks that restores run before touching a machine.

## 3 · Organize with groups and plans

Protection is configured once and applied everywhere:

- **Groups** organize machines hierarchically; plans are assigned to
  individual machines or to whole groups.
- **Plans** carry the schedule and the policy: cron expression, schedule
  windows, GFS retention of restore points, resource limits and verification.

| Plan setting | What it controls |
|---|---|
| Schedule | Cron expression the plan runs on |
| Schedule windows | Time windows during which the job is allowed to run |
| Retention | GFS policy applied to restore points |
| Limits | Job priority and resource caps |
| Verification | Whether the restore point is verified after the run |

Because plans are reusable and assignable, adding the fiftieth machine costs
the same as adding the first: enroll it and assign the group.

## 4 · Run the first backup

Launch a backup now from the machine's card in the panel and follow the job
progress live. You can also watch the job from a terminal with
`bdrctl jobs watch <job-id>`. When it finishes, open the restore point: the
panel lets you browse its files and download them one by one, and reports
whether the restore point passed verification. Before you rely on the
schedule, confirm the restore point shows as recoverable.

## 5 · If the agent shows offline

An agent with a valid certificate can still show as offline in the panel — the
usual cause is that it can no longer resolve or reach the server. Look at the
agent log on the machine first:

| Platform | Log |
|---|---|
| Windows | `C:\ProgramData\BDR\agent.log` |
| Linux / macOS | `agent.log` inside the agent data directory |

A line like `dial tcp: lookup <host>: no such host` means the server endpoint
stopped resolving (DNS). Fix the DNS resolution, or press **Reconnect** on the
machine's card in the panel: it generates a token that re-links the existing
agent without deleting anything — identity, groups, plans and history are
preserved.

:::tip[Reconnect instead of reinstalling]
Re-running an installer on an enrolled machine either asks to forget the old
server or aborts. To bring back an existing agent that went offline,
**Reconnect** is the safe path: nothing is deleted and the machine keeps its
history.
:::

## What's next

- [Restoring data](/bdr/docs/recovery/restore/) — from single files to full machines.
- [Agent configuration reference](/bdr/docs/reference/agent-config/)
- [Production deployment](/bdr/docs/deployment/production/) — harden the server before scaling out.
