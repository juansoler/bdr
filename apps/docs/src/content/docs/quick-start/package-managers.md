---
title: Package managers (Chocolatey & Homebrew)
description: Install, enroll, upgrade and run bdr-agent and bdrctl on Windows, macOS and Linux using Chocolatey and Homebrew.
sidebar:
  order: 4
---

In addition to the panel's single-use one-liner installers, BDR ships official packages for **Chocolatey** (Windows) and **Homebrew** (macOS and Linux). Package-managed installs keep the package manager as the source of truth for versions.

| Channel | Packages | Platforms | Service manager |
|---|---|---|---|
| Chocolatey (`community.chocolatey.org`) | `bdr-agent` | Windows (`amd64`) | Windows SCM (`bdr-agent`) |
| Homebrew tap (`juansoler/bdr`) | `bdr-agent`, `bdrctl` | macOS (`amd64`, `arm64`) · Linux (`amd64`, `arm64`, `armv7`) | `brew services` (launchd / systemd) |

## Windows — Chocolatey

Run PowerShell **as administrator**.

### Install and enroll in one step

Generate a single-use enrollment token in the panel (**Computers → Add computer**), then pass `/Server` and `/Token` as package parameters:

```powershell
choco install bdr-agent --params "'/Server:https://bdr.example /Token:<TOKEN>'"
```

Optional mTLS server certificate fingerprint pinning:

```powershell
choco install bdr-agent --params "'/Server:https://bdr.example /Token:<TOKEN> /Fingerprint:sha256:<HEX>'"
```

### Install binary only and enroll later

Running `choco install bdr-agent` without parameters downloads `bdr-agent.exe` into `C:\Program Files\BDR\bdr-agent.exe`, creates the `bdr-agent` Windows service (configured with automatic SCM recovery and `BDR_NO_SELFUPDATE=1`), and prints the enrollment instructions:

```powershell
choco install bdr-agent
& "C:\Program Files\BDR\bdr-agent.exe" register --server https://bdr.example --token <TOKEN> --data-dir "C:\ProgramData\BDR"
Start-Service bdr-agent
```

### Upgrades and uninstall

```powershell
# Upgrade: stops the bdr-agent service, replaces the binary, keeps C:\ProgramData\BDR, restarts the service
choco upgrade bdr-agent

# Uninstall: stops and removes the service and binary, preserves C:\ProgramData\BDR
choco uninstall bdr-agent
```

:::caution[Re-running on an already enrolled machine]
If `C:\ProgramData\BDR\agent.json` already exists, the Chocolatey installer preserves the existing enrollment and mTLS identity so upgrades never create duplicate machines in the panel. Use **Reconnect** on the machine's card in the panel to move an existing agent, or set `$env:BDR_FORCE_REENROLL = '1'` only if you intentionally want a brand-new enrollment.
:::

## macOS & Linux — Homebrew

The official tap `juansoler/bdr` provides both `bdr-agent` and `bdrctl` formulas.

### Install `bdrctl` (control plane CLI)

```bash
brew install juansoler/bdr/bdrctl
bdrctl version
```

### Install, enroll and start `bdr-agent`

Generate a single-use token in the panel (**Computers → Add computer**), then:

```bash
brew install juansoler/bdr/bdr-agent
bdr-agent register --server https://bdr.example --token <TOKEN> --data-dir "$(brew --prefix)/var/bdr"
brew services start juansoler/bdr/bdr-agent
```

### Upgrades and uninstall

```bash
# Upgrade agent and CLI
brew update
brew upgrade bdr-agent bdrctl
brew services restart juansoler/bdr/bdr-agent

# Uninstall (preserves $(brew --prefix)/var/bdr)
brew services stop juansoler/bdr/bdr-agent
brew uninstall juansoler/bdr/bdr-agent
```

## Security and version control (`BDR_NO_SELFUPDATE=1`)

- **No embedded binaries:** neither Chocolatey nor Homebrew ships pre-bundled binaries in the package definition. Every install downloads the official binary from the matching GitHub Release and verifies its **SHA-256** against that release's `SHA256SUMS`.
- **Self-update disabled:** the Chocolatey Windows service (`HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent\Environment`) and the Homebrew `service` block both set `BDR_NO_SELFUPDATE=1`. The agent skips self-update offers from the control plane so upgrades happen exclusively via `choco upgrade` or `brew upgrade`.
- **Update notifications stay active:** the panel still shows when an agent's version differs from the server so you know when to run your package manager upgrade.

## Related pages

- [Add a machine and run your first backup](/bdr/docs/quick-start/first-backup/)
- [Agent configuration reference](/bdr/docs/reference/agent-config/)
- [`bdrctl` CLI reference](/bdr/docs/reference/cli/)
- [Updates and the release channel](/bdr/docs/deployment/upgrades/)
