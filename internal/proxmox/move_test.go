package proxmox

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanMoveSpaceMarginAndLXCBindMountWarning(t *testing.T) {
	tmp := t.TempDir()
	pveDir := filepath.Join(tmp, "etc", "pve")
	_ = os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755)
	_ = os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755)
	_ = os.WriteFile(filepath.Join(pveDir, "storage.cfg"), []byte(mustReadFixture(t, "storage.cfg")), 0o644)
	_ = os.WriteFile(filepath.Join(pveDir, "lxc", "105.conf"), []byte(mustReadFixture(t, "lxc-105.conf")), 0o644)

	// Source DATA1/immich used = 1000 bytes, required = 1150 bytes.
	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.HasPrefix(cmd, "zfs list -H -p"):
				return []byte("DATA1\tfilesystem\t1000\t5000\t1000\t/DATA1\nDATA1/immich\tfilesystem\t1000\t5000\t1000\t/mnt/data-immich\nDATA2\tfilesystem\t100\t1100\t100\t/DATA2\n"), nil, nil
			case strings.HasPrefix(cmd, "findmnt "):
				return []byte("/mnt/data-immich\n"), nil, nil
			case strings.HasPrefix(cmd, "fuser "):
				return nil, nil, errors.New("no procs")
			}
			return nil, nil, nil
		},
	}
	env := Env{PVEDir: pveDir, Runner: runner, Now: time.Now}

	// 1. Target avail 1100 <= 1150 required -> must fail.
	_, err := PlanMove(context.Background(), env, MoveOptions{
		Source: "DATA1/immich",
		Target: "DATA2/immich",
	})
	if err == nil || !strings.Contains(err.Error(), "insufficient space") {
		t.Fatalf("expected insufficient space error, got %v", err)
	}

	// 2. DryRun with sufficient space succeeds and warns about LXC 105 bind-mount.
	runner.runFn = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		cmd := name + " " + strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmd, "zfs list -H -p"):
			return []byte("DATA1\tfilesystem\t1000\t5000\t1000\t/DATA1\nDATA1/immich\tfilesystem\t1000\t5000\t1000\t/mnt/data-immich\nDATA2\tfilesystem\t100\t5000\t100\t/DATA2\n"), nil, nil
		case strings.HasPrefix(cmd, "findmnt "):
			return []byte("/mnt/data-immich\n"), nil, nil
		case strings.HasPrefix(cmd, "fuser "):
			return nil, nil, errors.New("no procs")
		}
		return nil, nil, nil
	}
	res, err := ExecuteMove(context.Background(), env, MoveOptions{
		Source: "DATA1/immich",
		Target: "DATA2/immich",
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("ExecuteMove dry-run failed: %v", err)
	}
	if res.Executed || res.Plan.Method != "zfs_send_recv" || !res.Plan.InUse {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	if len(res.Plan.Warnings) == 0 || !strings.Contains(res.Plan.Warnings[0], "LXC 105") {
		t.Fatalf("expected LXC 105 bind-mount warning, got %+v", res.Plan.Warnings)
	}
}

func TestExecuteMoveTwoPhaseZFSAndMountpointRollback(t *testing.T) {
	tmp := t.TempDir()
	pveDir := filepath.Join(tmp, "etc", "pve")
	_ = os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755)
	_ = os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755)
	_ = os.WriteFile(filepath.Join(pveDir, "storage.cfg"), []byte(""), 0o644)

	var cmds []string
	failTargetMount := false
	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			cmds = append(cmds, cmd)
			switch {
			case strings.HasPrefix(cmd, "zfs list -H -p"):
				return []byte("DATA1\tfilesystem\t1000\t5000\t1000\t/DATA1\nDATA1/immich\tfilesystem\t1000\t5000\t1000\t/mnt/data-immich\nDATA2\tfilesystem\t100\t5000\t100\t/DATA2\n"), nil, nil
			case cmd == "zfs mount DATA2/immich" && failTargetMount:
				return nil, []byte("mount busy"), errors.New("exit 1")
			}
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			cmds = append(cmds, name+" "+strings.Join(args, " "))
			if name == "zfs" && len(args) > 0 && args[0] == "send" {
				_, _ = stdout.Write([]byte("ZFS-DATA"))
			}
			return nil
		},
	}

	env := Env{
		PVEDir:   pveDir,
		LockPath: filepath.Join(tmp, "bdr-pve.lock"),
		Runner:   runner,
		Now:      time.Now,
	}

	// 1. Successful two-phase move without --delete-source preserves source.
	res, err := ExecuteMove(context.Background(), env, MoveOptions{
		Source: "DATA1/immich",
		Target: "DATA2/immich",
	})
	if err != nil {
		t.Fatalf("ExecuteMove failed: %v", err)
	}
	if !res.Executed || !res.Verified || res.SourceDeleted {
		t.Fatalf("unexpected move result: %+v", res)
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range []string{
		"zfs snapshot DATA1/immich@bdr-move-1",
		"zfs send DATA1/immich@bdr-move-1",
		"zfs snapshot DATA1/immich@bdr-move-2",
		"zfs send -i DATA1/immich@bdr-move-1 DATA1/immich@bdr-move-2",
		"zfs set mountpoint=none DATA1/immich",
		"zfs set mountpoint=/mnt/data-immich DATA2/immich",
		"zfs mount DATA2/immich",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected command %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "zfs destroy -r DATA1/immich") {
		t.Fatalf("must not destroy source without --delete-source")
	}

	// 2. Mount failure on target rolls back source mountpoint.
	cmds = nil
	failTargetMount = true
	_, err = ExecuteMove(context.Background(), env, MoveOptions{
		Source:       "DATA1/immich",
		Target:       "DATA2/immich",
		DeleteSource: true,
	})
	if err == nil || !strings.Contains(err.Error(), "rolled back to source") {
		t.Fatalf("expected rollback error, got %v", err)
	}
	joined = strings.Join(cmds, "\n")
	if !strings.Contains(joined, "zfs set mountpoint=/mnt/data-immich DATA1/immich") || !strings.Contains(joined, "zfs mount DATA1/immich") {
		t.Fatalf("expected source mountpoint rollback, got:\n%s", joined)
	}
	if strings.Contains(joined, "zfs destroy -r DATA1/immich") {
		t.Fatalf("must not destroy source when target mount failed")
	}
}

func TestExecuteMoveRemoteSSHAndQMDiskMove(t *testing.T) {
	tmp := t.TempDir()
	pveDir := filepath.Join(tmp, "etc", "pve")
	_ = os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755)
	_ = os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755)
	_ = os.WriteFile(filepath.Join(pveDir, "storage.cfg"), []byte(mustReadFixture(t, "storage.cfg")), 0o644)
	_ = os.WriteFile(filepath.Join(pveDir, "qemu-server", "104.conf"), []byte(mustReadFixture(t, "qemu-104.conf")), 0o644)

	var cmds []string
	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			cmds = append(cmds, cmd)
			switch {
			case cmd == "ssh root@pve2 zfs list -H -p -o avail DATA2":
				return []byte("50000\n"), nil, nil
			case cmd == "pvesm status":
				return []byte(mustReadFixture(t, "pvesm_status.txt")), nil, nil
			case strings.HasPrefix(cmd, "zfs list -H -p"):
				return []byte("DATA1\tfilesystem\t1000\t5000\t1000\t/DATA1\nDATA1/immich\tfilesystem\t1000\t5000\t1000\t/mnt/data-immich\n"), nil, nil
			}
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			cmds = append(cmds, name+" "+strings.Join(args, " "))
			if name == "zfs" && len(args) > 0 && args[0] == "send" {
				_, _ = stdout.Write([]byte("ZFS-SSH-DATA"))
			}
			return nil
		},
	}

	env := Env{
		PVEDir:   pveDir,
		LockPath: filepath.Join(tmp, "bdr-pve.lock"),
		Runner:   runner,
		Now:      time.Now,
	}

	// 1. Remote SSH ZFS move.
	res, err := ExecuteMove(context.Background(), env, MoveOptions{
		Source: "DATA1/immich",
		Target: "DATA2/immich",
		Remote: "root@pve2",
	})
	if err != nil {
		t.Fatalf("remote ExecuteMove failed: %v", err)
	}
	if res.Plan.Method != "zfs_send_ssh" || !res.Verified {
		t.Fatalf("unexpected remote move result: %+v", res)
	}
	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, "ssh root@pve2 zfs receive -F DATA2/immich") {
		t.Fatalf("expected ssh zfs receive -F, got:\n%s", joined)
	}

	// 2. qm disk move without DeleteSource omits --delete 1; with DeleteSource includes --delete 1.
	cmds = nil
	_, err = ExecuteMove(context.Background(), env, MoveOptions{
		Source:  "local-lvm",
		Target:  "DATA1",
		VMID:    104,
		DiskKey: "scsi0",
	})
	if err != nil {
		t.Fatalf("qm disk move failed: %v", err)
	}
	if !strings.Contains(strings.Join(cmds, "\n"), "qm disk move 104 scsi0 DATA1") || strings.Contains(strings.Join(cmds, "\n"), "--delete 1") {
		t.Fatalf("unexpected qm disk move commands (should omit --delete 1): %+v", cmds)
	}

	cmds = nil
	_, err = ExecuteMove(context.Background(), env, MoveOptions{
		Source:       "local-lvm",
		Target:       "DATA1",
		VMID:         104,
		DiskKey:      "scsi0",
		DeleteSource: true,
	})
	if err != nil {
		t.Fatalf("qm disk move with DeleteSource failed: %v", err)
	}
	if !strings.Contains(strings.Join(cmds, "\n"), "qm disk move 104 scsi0 DATA1 --delete 1") {
		t.Fatalf("expected --delete 1 when DeleteSource=true, got: %+v", cmds)
	}
}
