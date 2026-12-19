package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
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
	case "backup":
		cmdPVEBackup(ctx, args[1:])
	case "move":
		cmdPVEMove(ctx, args[1:])
	case "restore":
		cmdPVERestore(ctx, args[1:])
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

func cmdPVEBackup(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("pve backup", flag.ExitOnError)
	dest := fs.String("dest", "", "backup destination directory or s3:// / smb:// URI")
	jobID := fs.String("job-id", "", "optional job id (defaults to UTC timestamp)")
	pveDir := fs.String("pve-dir", "/etc/pve", "path to Proxmox /etc/pve")
	hostOnly := fs.Bool("host-only", false, "backup only host config via ProxSave")
	includeHost := fs.Bool("include-host", false, "include host config via ProxSave")
	datasets := fs.String("datasets", "", "comma-separated ZFS datasets to backup")
	guests := fs.String("guests", "", "comma-separated VMIDs to backup")
	dirStorages := fs.String("dir-storages", "", "comma-separated directory storage names")
	incremental := fs.Bool("incremental", false, "enable incremental ZFS send when @bdr-* base exists")
	full := fs.Bool("full", false, "force full ZFS send even if @bdr-* base exists")
	keepSnaps := fs.Int("keep-snapshots", 2, "number of @bdr-* snapshots to retain per dataset")
	zfsNative := fs.Bool("zfs-native", false, "use native zfs send for guests whose disks reside on zfspool")
	fallbackStop := fs.Bool("fallback-stop", false, "retry vzdump with --mode stop if snapshot mode fails early")
	proxsaveBin := fs.String("proxsave-bin", "", "optional external proxsave binary path")
	proxsaveCfg := fs.String("proxsave-config", "", "optional external proxsave config file")
	includeSecrets := fs.Bool("include-secrets", false, "include SSH/API secrets in embedded ProxSave")
	ageKey := fs.String("age-key", "", "optional age public key or passphrase for host config encryption")
	asJSON := fs.Bool("json", false, "output manifest as JSON")
	_ = fs.Parse(args)

	guestIDs, err := parseCSVInts(*guests)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pve backup: invalid --guests: %v\n", err)
		os.Exit(2)
	}

	env := proxmox.DefaultEnv()
	env.PVEDir = *pveDir

	manifest, manifestPath, err := proxmox.RunBackup(ctx, env, proxmox.BackupOptions{
		Dest:            *dest,
		JobID:           *jobID,
		HostOnly:        *hostOnly,
		IncludeHost:     *includeHost,
		Datasets:        splitCSV(*datasets),
		Guests:          guestIDs,
		DirStorages:     splitCSV(*dirStorages),
		Incremental:     *incremental,
		ForceFull:       *full,
		KeepSnapshots:   *keepSnaps,
		ZFSNativeGuests: *zfsNative,
		FallbackStop:    *fallbackStop,
		ProxSave: proxmox.ProxSaveOptions{
			BinaryPath:     *proxsaveBin,
			ConfigPath:     *proxsaveCfg,
			IncludeSecrets: *includeSecrets,
			AgePublicKey:   *ageKey,
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pve backup: %v\n", err)
		os.Exit(1)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(manifest)
		return
	}
	fmt.Printf("Backup complete: job=%s manifest=%s\n", manifest.JobID, manifestPath)
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseCSVInts(s string) ([]int, error) {
	var out []int
	for _, p := range splitCSV(s) {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("%q is not a valid VMID", p)
		}
		out = append(out, n)
	}
	return out, nil
}

func cmdPVEMove(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("pve move", flag.ExitOnError)
	source := fs.String("source", "", "source dataset, storage, or path")
	target := fs.String("target", "", "target dataset, storage, or path")
	remote := fs.String("remote", "", "optional SSH target user@host")
	vmid := fs.Int("vmid", 0, "guest VMID when moving a guest disk")
	diskKey := fs.String("disk", "", "guest disk key (e.g. scsi0, rootfs)")
	dryRun := fs.Bool("dry-run", false, "plan move and validate space without making changes")
	deleteSource := fs.Bool("delete-source", false, "delete source only after verified move")
	skipSpaceCheck := fs.Bool("skip-space-check", false, "skip 1.15x target free-space check")
	pveDir := fs.String("pve-dir", "/etc/pve", "path to Proxmox /etc/pve")
	asJSON := fs.Bool("json", false, "output result as JSON")
	_ = fs.Parse(args)

	env := proxmox.DefaultEnv()
	env.PVEDir = *pveDir

	res, err := proxmox.ExecuteMove(ctx, env, proxmox.MoveOptions{
		Source:         *source,
		Target:         *target,
		Remote:         *remote,
		VMID:           *vmid,
		DiskKey:        *diskKey,
		DryRun:         *dryRun,
		DeleteSource:   *deleteSource,
		SkipSpaceCheck: *skipSpaceCheck,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pve move: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return
	}
	fmt.Printf("Move method=%s executed=%v verified=%v source_deleted=%v\n",
		res.Plan.Method, res.Executed, res.Verified, res.SourceDeleted)
	for _, s := range res.Plan.Steps {
		fmt.Printf("  - %s\n", s)
	}
}

func cmdPVERestore(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("pve restore", flag.ExitOnError)
	manifestPath := fs.String("manifest", "", "path to backup manifest.json")
	dryRun := fs.Bool("dry-run", false, "validate manifest and plan restore without mutating the node")
	skipNetwork := fs.Bool("skip-network", false, "skip restoring /etc/network/interfaces and corosync.conf")
	stages := fs.String("stages", "host,datasets,guests,verify", "comma-separated restore stages")
	poolMapStr := fs.String("pool-map", "", "comma-separated ZFS pool remaps (src=dst,...)")
	storageMapStr := fs.String("storage-map", "", "comma-separated PVE storage remaps (src=dst,...)")
	targetStorage := fs.String("target-storage", "", "fallback target storage for guest restores")
	ageKey := fs.String("age-key", "", "age secret key or passphrase if host archive is encrypted")
	force := fs.Bool("force", false, "overwrite existing datasets or VMIDs")
	pveDir := fs.String("pve-dir", "/etc/pve", "path to Proxmox /etc/pve")
	asJSON := fs.Bool("json", false, "output restore report as JSON")
	_ = fs.Parse(args)

	env := proxmox.DefaultEnv()
	env.PVEDir = *pveDir

	rep, err := proxmox.RunRestore(ctx, env, proxmox.RestoreOptions{
		ManifestPath:  *manifestPath,
		DryRun:        *dryRun,
		SkipNetwork:   *skipNetwork,
		Stages:        splitCSV(*stages),
		PoolMap:       parseKVMap(*poolMapStr),
		StorageMap:    parseKVMap(*storageMapStr),
		TargetStorage: *targetStorage,
		AgeSecretKey:  *ageKey,
		Force:         *force,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "pve restore: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return
	}
	fmt.Printf("Restore job=%s status=%s dry_run=%v\n", rep.JobID, rep.Status, rep.DryRun)
	for _, st := range rep.Stages {
		fmt.Printf("  stage %-8s status=%-8s applied=%d skipped=%d\n", st.Stage, st.Status, len(st.Applied), len(st.Skipped))
	}
}

func parseKVMap(s string) map[string]string {
	out := map[string]string{}
	for _, pair := range splitCSV(s) {
		k, v, ok := strings.Cut(pair, "=")
		if ok && strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}
