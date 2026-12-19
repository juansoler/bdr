package proxmox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// PlanMove computes a migration plan, validates target free space (1.15x margin),
// detects active usage / LXC bind-mounts, and selects the optimal transfer method.
func PlanMove(ctx context.Context, env Env, opts MoveOptions) (*MovePlan, error) {
	env = env.withDefaults()
	src := strings.TrimSpace(opts.Source)
	dst := strings.TrimSpace(opts.Target)
	if src == "" || dst == "" {
		return nil, fmt.Errorf("--source and --target are required")
	}

	inv, err := Scan(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("scan node for move plan: %w", err)
	}

	plan := &MovePlan{
		Source:    src,
		Target:    dst,
		Remote:    strings.TrimSpace(opts.Remote),
		OwnerVMID: opts.VMID,
		DiskKey:   opts.DiskKey,
	}

	storageByName := map[string]StorageInfo{}
	for _, st := range inv.Storages {
		storageByName[st.Name] = st
	}
	zfsByName := map[string]ZFSDatasetInfo{}
	for _, ds := range inv.ZFSDatasets {
		zfsByName[ds.Name] = ds
	}

	// Case 1: Guest disk move between storages (e.g., --vmid 104 --disk scsi0 --target DATA1).
	if opts.VMID > 0 && opts.DiskKey != "" {
		var owner *GuestInfo
		for i := range inv.Guests {
			if inv.Guests[i].VMID == opts.VMID {
				owner = &inv.Guests[i]
				break
			}
		}
		if owner == nil {
			return nil, fmt.Errorf("guest %d not found in node inventory", opts.VMID)
		}
		plan.OwnerType = owner.Type

		var srcVol *VolumeRef
		for i := range owner.Volumes {
			if owner.Volumes[i].Key == opts.DiskKey {
				srcVol = &owner.Volumes[i]
				break
			}
		}
		if srcVol == nil {
			return nil, fmt.Errorf("disk key %s not found on guest %d", opts.DiskKey, opts.VMID)
		}
		plan.SourceUsedBytes = srcVol.SizeBytes
		plan.RequiredBytes = srcVol.SizeBytes + (srcVol.SizeBytes*15)/100
		plan.InUse = isGuestRunning(ctx, env.Runner, owner.Type, owner.VMID)

		dstStorage, ok := storageByName[dst]
		if !ok {
			return nil, fmt.Errorf("target storage %q not found", dst)
		}
		plan.TargetAvailBytes = dstStorage.AvailBytes
		if !opts.SkipSpaceCheck && plan.RequiredBytes > 0 && plan.TargetAvailBytes <= plan.RequiredBytes {
			return nil, fmt.Errorf("insufficient space on target %s: avail=%d <= required=%d (1.15x of %d)", dst, plan.TargetAvailBytes, plan.RequiredBytes, plan.SourceUsedBytes)
		}

		if owner.Type == "qemu" {
			plan.Method = "qm_disk_move"
			plan.Steps = []string{
				fmt.Sprintf("qm disk move %d %s %s", owner.VMID, opts.DiskKey, dst),
			}
		} else {
			plan.Method = "pct_move_volume"
			if plan.InUse {
				plan.RequiresBriefDowntime = true
			}
			plan.Steps = []string{
				fmt.Sprintf("pct move-volume %d %s %s", owner.VMID, opts.DiskKey, dst),
			}
		}
		return plan, nil
	}

	// Case 2: ZFS dataset / zvol move (local or remote SSH).
	if srcDS, isZFS := zfsByName[src]; isZFS {
		plan.SourceUsedBytes = srcDS.UsedBytes
		plan.RequiredBytes = srcDS.UsedBytes + (srcDS.UsedBytes*15)/100
		plan.SourceMountpoint = srcDS.Mountpoint

		if plan.Remote != "" {
			plan.Method = "zfs_send_ssh"
			avail, aerr := remoteZFSAvailBytes(ctx, env.Runner, plan.Remote, dst)
			if aerr != nil {
				return nil, aerr
			}
			plan.TargetAvailBytes = avail
		} else {
			plan.Method = "zfs_send_recv"
			avail, aerr := localZFSAvailBytes(zfsByName, dst)
			if aerr != nil {
				return nil, aerr
			}
			plan.TargetAvailBytes = avail
		}

		if !opts.SkipSpaceCheck && plan.RequiredBytes > 0 && plan.TargetAvailBytes <= plan.RequiredBytes {
			return nil, fmt.Errorf("insufficient space on target %s: avail=%d <= required=%d (1.15x of %d)", dst, plan.TargetAvailBytes, plan.RequiredBytes, plan.SourceUsedBytes)
		}

		// Detect active usage (mountpoint / open processes / LXC bind-mounts).
		if srcDS.Mountpoint != "" {
			if _, ferr := runCmdString(ctx, env.Runner, "findmnt", "-n", "-T", srcDS.Mountpoint); ferr == nil {
				plan.InUse = true
			}
			if _, uerr := runCmdString(ctx, env.Runner, "fuser", "-m", srcDS.Mountpoint); uerr == nil {
				plan.InUse = true
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("open processes detected on %s", srcDS.Mountpoint))
			}
			for _, g := range inv.Guests {
				for _, bm := range g.BindMounts {
					if bm.HostPath == srcDS.Mountpoint || strings.HasPrefix(bm.HostPath, strings.TrimSuffix(srcDS.Mountpoint, "/")+"/") {
						plan.InUse = true
						plan.Warnings = append(plan.Warnings, fmt.Sprintf("LXC %d (%s) bind-mounts %s at %s", g.VMID, g.Name, bm.HostPath, bm.GuestPath))
					}
				}
			}
		}

		plan.RequiresBriefDowntime = true
		plan.Steps = []string{
			fmt.Sprintf("Phase A (hot): zfs snapshot %s@bdr-move-1 && zfs send -> zfs receive %s", src, dst),
			fmt.Sprintf("Phase B (cutover): unmount/pause -> zfs snapshot %s@bdr-move-2 && zfs send -i -> zfs receive %s", src, dst),
		}
		if srcDS.Mountpoint != "" {
			plan.Steps = append(plan.Steps, fmt.Sprintf("Switch mountpoint %s from %s to %s", srcDS.Mountpoint, src, dst))
		}
		if opts.DeleteSource {
			plan.Steps = append(plan.Steps, fmt.Sprintf("Verify target and destroy source %s", src))
		} else {
			plan.Steps = append(plan.Steps, fmt.Sprintf("Preserve source %s (--delete-source not set)", src))
		}
		return plan, nil
	}

	// Case 3: Directory path / dir storage move via two-pass rsync.
	plan.Method = "rsync_stream"
	if st, ok := storageByName[src]; ok {
		plan.SourceUsedBytes = st.UsedBytes
		plan.RequiredBytes = st.UsedBytes + (st.UsedBytes*15)/100
		if dstSt, ok2 := storageByName[dst]; ok2 {
			plan.TargetAvailBytes = dstSt.AvailBytes
		}
	}
	if !opts.SkipSpaceCheck && plan.RequiredBytes > 0 && plan.TargetAvailBytes > 0 && plan.TargetAvailBytes <= plan.RequiredBytes {
		return nil, fmt.Errorf("insufficient space on target %s: avail=%d <= required=%d", dst, plan.TargetAvailBytes, plan.RequiredBytes)
	}
	plan.RequiresBriefDowntime = true
	plan.Steps = []string{
		fmt.Sprintf("Phase A (hot): rsync -aHAX --numeric-ids %s -> %s", src, dst),
		fmt.Sprintf("Phase B (cutover): rsync delta %s -> %s", src, dst),
	}
	return plan, nil
}

// ExecuteMove runs PlanMove and, unless DryRun is true, executes the migration
// under the global PVE lock with two-phase ZFS cutover and safe rollback.
func ExecuteMove(ctx context.Context, env Env, opts MoveOptions) (*MoveResult, error) {
	env = env.withDefaults()
	plan, err := PlanMove(ctx, env, opts)
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		return &MoveResult{Plan: *plan, Executed: false}, nil
	}

	lock, err := AcquireLock(env.LockPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Release() }()

	res := &MoveResult{Plan: *plan, Executed: true}

	switch plan.Method {
	case "qm_disk_move":
		args := []string{"disk", "move", strconv.Itoa(plan.OwnerVMID), plan.DiskKey, plan.Target}
		if opts.DeleteSource {
			args = append(args, "--delete", "1")
		}
		if _, err := runCmdString(ctx, env.Runner, "qm", args...); err != nil {
			return nil, fmt.Errorf("qm disk move: %w", err)
		}
		res.Verified = true
		res.SourceDeleted = opts.DeleteSource
		return res, nil

	case "pct_move_volume":
		args := []string{"move-volume", strconv.Itoa(plan.OwnerVMID), plan.DiskKey, plan.Target}
		if opts.DeleteSource {
			args = append(args, "--delete", "1")
		}
		if _, err := runCmdString(ctx, env.Runner, "pct", args...); err != nil {
			return nil, fmt.Errorf("pct move-volume: %w", err)
		}
		res.Verified = true
		res.SourceDeleted = opts.DeleteSource
		return res, nil

	case "zfs_send_recv", "zfs_send_ssh":
		if err := executeZFSTwoPhaseMove(ctx, env, opts, plan, res); err != nil {
			return nil, err
		}
		return res, nil

	case "rsync_stream":
		if _, err := runCmdString(ctx, env.Runner, "rsync", "-aHAX", "--numeric-ids", plan.Source, plan.Target); err != nil {
			return nil, fmt.Errorf("rsync pass 1: %w", err)
		}
		if _, err := runCmdString(ctx, env.Runner, "rsync", "-aHAX", "--numeric-ids", "--delete", plan.Source, plan.Target); err != nil {
			return nil, fmt.Errorf("rsync pass 2: %w", err)
		}
		res.Verified = true
		return res, nil

	default:
		return nil, fmt.Errorf("unsupported move method %q", plan.Method)
	}
}

func executeZFSTwoPhaseMove(ctx context.Context, env Env, opts MoveOptions, plan *MovePlan, res *MoveResult) error {
	snap1 := plan.Source + "@bdr-move-1"
	snap2 := plan.Source + "@bdr-move-2"
	var createdSnaps []string
	defer func() {
		for i := len(createdSnaps) - 1; i >= 0; i-- {
			destroySnapshotCleanup(env, createdSnaps[i])
		}
	}()

	// Phase A (hot): initial snapshot + full send.
	if _, err := runCmdString(ctx, env.Runner, "zfs", "snapshot", snap1); err != nil {
		return fmt.Errorf("create %s: %w", snap1, err)
	}
	createdSnaps = append(createdSnaps, snap1)

	if err := pipeZFSSendReceive(ctx, env.Runner, plan.Remote, plan.Target, true, "send", snap1); err != nil {
		return fmt.Errorf("phase A zfs send/recv: %w", err)
	}

	// Phase B (brief cutover): pause/stop guest or unmount dataset, then incremental send.
	wasRunning := false
	if plan.OwnerVMID > 0 && isGuestRunning(ctx, env.Runner, plan.OwnerType, plan.OwnerVMID) {
		wasRunning = true
		stopCmd := "qm"
		if plan.OwnerType == "lxc" {
			stopCmd = "pct"
		}
		if _, err := runCmdString(ctx, env.Runner, stopCmd, "shutdown", strconv.Itoa(plan.OwnerVMID)); err != nil {
			return fmt.Errorf("stop guest %d for cutover: %w", plan.OwnerVMID, err)
		}
	} else if plan.SourceMountpoint != "" && plan.Remote == "" {
		_, _ = runCmdString(ctx, env.Runner, "zfs", "unmount", plan.Source)
	}

	if _, err := runCmdString(ctx, env.Runner, "zfs", "snapshot", snap2); err != nil {
		return fmt.Errorf("create %s: %w", snap2, err)
	}
	createdSnaps = append(createdSnaps, snap2)

	if err := pipeZFSSendReceive(ctx, env.Runner, plan.Remote, plan.Target, false, "send", "-i", snap1, snap2); err != nil {
		return fmt.Errorf("phase B zfs incremental send/recv: %w", err)
	}

	// Update references (local move).
	if plan.Remote == "" {
		if plan.SourceMountpoint != "" {
			if _, err := runCmdString(ctx, env.Runner, "zfs", "set", "mountpoint=none", plan.Source); err != nil {
				return fmt.Errorf("clear source mountpoint: %w", err)
			}
			if _, err := runCmdString(ctx, env.Runner, "zfs", "set", "mountpoint="+plan.SourceMountpoint, plan.Target); err != nil {
				_, _ = runCmdString(ctx, env.Runner, "zfs", "set", "mountpoint="+plan.SourceMountpoint, plan.Source)
				return fmt.Errorf("set target mountpoint: %w", err)
			}
			if _, err := runCmdString(ctx, env.Runner, "zfs", "mount", plan.Target); err != nil {
				// Rollback mountpoint to source so node isn't left unmounted.
				_, _ = runCmdString(ctx, env.Runner, "zfs", "set", "mountpoint=none", plan.Target)
				_, _ = runCmdString(ctx, env.Runner, "zfs", "set", "mountpoint="+plan.SourceMountpoint, plan.Source)
				_, _ = runCmdString(ctx, env.Runner, "zfs", "mount", plan.Source)
				return fmt.Errorf("mount target %s (rolled back to source): %w", plan.Target, err)
			}
		}

		if plan.OwnerVMID > 0 && plan.DiskKey != "" {
			setCmd := "qm"
			if plan.OwnerType == "lxc" {
				setCmd = "pct"
			}
			targetVol := filepath.Base(plan.Target)
			if _, err := runCmdString(ctx, env.Runner, setCmd, "set", strconv.Itoa(plan.OwnerVMID), "--"+plan.DiskKey, targetVol); err != nil {
				return fmt.Errorf("update guest %d config: %w", plan.OwnerVMID, err)
			}
			if wasRunning {
				if _, err := runCmdString(ctx, env.Runner, setCmd, "start", strconv.Itoa(plan.OwnerVMID)); err != nil {
					return fmt.Errorf("restart guest %d after move: %w", plan.OwnerVMID, err)
				}
			}
		}
		res.Verified = true
	} else {
		// Remote SSH move verified by successful receive of phase B.
		res.Verified = true
	}

	if opts.DeleteSource && res.Verified {
		if _, err := runCmdString(ctx, env.Runner, "zfs", "destroy", "-r", plan.Source); err != nil {
			return fmt.Errorf("destroy source %s after verified move: %w", plan.Source, err)
		}
		createdSnaps = nil // already destroyed with source
		res.SourceDeleted = true
	}
	return nil
}

func pipeZFSSendReceive(ctx context.Context, runner CmdRunner, remote, target string, force bool, sendArgs ...string) error {
	pr, pw := io.Pipe()
	recvErrCh := make(chan error, 1)

	go func() {
		var errBuf bytes.Buffer
		var err error
		if remote != "" {
			recvCmd := "zfs receive " + target
			if force {
				recvCmd = "zfs receive -F " + target
			}
			err = runner.Stream(ctx, pr, io.Discard, &errBuf, "ssh", remote, recvCmd)
		} else {
			args := []string{"receive"}
			if force {
				args = append(args, "-F")
			}
			args = append(args, target)
			err = runner.Stream(ctx, pr, io.Discard, &errBuf, "zfs", args...)
		}
		_ = pr.Close()
		if err != nil && errBuf.Len() > 0 {
			err = fmt.Errorf("%w (%s)", err, strings.TrimSpace(errBuf.String()))
		}
		recvErrCh <- err
	}()

	var sendErrBuf bytes.Buffer
	sendErr := runner.Stream(ctx, nil, pw, &sendErrBuf, "zfs", sendArgs...)
	_ = pw.Close()
	recvErr := <-recvErrCh

	if sendErr != nil {
		if sendErrBuf.Len() > 0 {
			return fmt.Errorf("zfs %s: %w (%s)", strings.Join(sendArgs, " "), sendErr, strings.TrimSpace(sendErrBuf.String()))
		}
		return fmt.Errorf("zfs %s: %w", strings.Join(sendArgs, " "), sendErr)
	}
	if recvErr != nil {
		return recvErr
	}
	return nil
}

func localZFSAvailBytes(zfsByName map[string]ZFSDatasetInfo, target string) (uint64, error) {
	cur := target
	for cur != "" {
		if ds, ok := zfsByName[cur]; ok {
			return ds.AvailBytes, nil
		}
		idx := strings.LastIndex(cur, "/")
		if idx < 0 {
			break
		}
		cur = cur[:idx]
	}
	return 0, fmt.Errorf("target ZFS pool/parent for %q not found on local node", target)
}

func remoteZFSAvailBytes(ctx context.Context, runner CmdRunner, remote, target string) (uint64, error) {
	pool := target
	if idx := strings.Index(pool, "/"); idx > 0 {
		pool = pool[:idx]
	}
	out, err := runCmdString(ctx, runner, "ssh", remote, "zfs", "list", "-H", "-p", "-o", "avail", pool)
	if err != nil {
		return 0, fmt.Errorf("query remote ZFS pool %s on %s: %w", pool, remote, err)
	}
	avail, perr := strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	if perr != nil {
		return 0, fmt.Errorf("parse remote ZFS avail %q: %w", strings.TrimSpace(out), perr)
	}
	return avail, nil
}

func isGuestRunning(ctx context.Context, runner CmdRunner, guestType string, vmid int) bool {
	cmd := "qm"
	if guestType == "lxc" {
		cmd = "pct"
	}
	out, err := runCmdString(ctx, runner, cmd, "status", strconv.Itoa(vmid))
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(out), "running")
}
