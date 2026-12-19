package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/juansoler/bdr/internal/proxmox"
)

func cmdPVE(args []string) {
	if len(args) < 1 {
		pveUsage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch args[0] {
	case "scan":
		cmdPVEScan(ctx, args[1:])
	case "backup", "move", "restore":
		fmt.Fprintf(os.Stderr, "pve %s: not yet implemented in this phase\n", args[0])
		os.Exit(2)
	case "-h", "--help", "help":
		pveUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown pve subcommand: %s\n", args[0])
		pveUsage()
		os.Exit(2)
	}
}

func pveUsage() {
	fmt.Fprintf(os.Stderr, `Usage:
  bdr-agent pve scan [--json] [--pve-dir /etc/pve]
  bdr-agent pve backup [flags]
  bdr-agent pve move [flags]
  bdr-agent pve restore [flags]
`)
}

func cmdPVEScan(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("pve scan", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output inventory as JSON")
	pveDir := fs.String("pve-dir", "/etc/pve", "path to Proxmox /etc/pve")
	_ = fs.Parse(args)

	env := proxmox.DefaultEnv()
	env.PVEDir = *pveDir

	inv, err := proxmox.Scan(ctx, env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pve scan: %v\n", err)
		os.Exit(1)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(inv)
		return
	}

	fmt.Printf("Node: %s (PVE %s)\n", inv.Hostname, inv.PVEVersion)
	fmt.Printf("Storages: %d  ZFS Datasets: %d  LVM Volumes: %d  Guests: %d  Orphans: %d\n",
		len(inv.Storages), len(inv.ZFSDatasets), len(inv.LVMVolumes), len(inv.Guests), len(inv.Orphans))
	for _, st := range inv.Storages {
		fmt.Printf("  storage %-12s type=%-8s status=%-8s avail=%d\n", st.Name, st.Type, st.Status, st.AvailBytes)
	}
	for _, o := range inv.Orphans {
		fmt.Printf("  orphan  %s (%d bytes)\n", o.VolID, o.SizeBytes)
	}
}
