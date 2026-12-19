package proxmox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedCall struct {
	Name  string
	Args  []string
	Stdin []byte
}

type fakeRunner struct {
	mu       sync.Mutex
	calls    []recordedCall
	lookPath map[string]string
	runFn    func(ctx context.Context, name string, args ...string) ([]byte, []byte, error)
	streamFn func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{Name: name, Args: append([]string(nil), args...)})
	fn := f.runFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, name, args...)
	}
	return nil, nil, nil
}

func (f *fakeRunner) Stream(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	var inBytes []byte
	if stdin != nil {
		inBytes, _ = io.ReadAll(stdin)
	}
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{Name: name, Args: append([]string(nil), args...), Stdin: inBytes})
	fn := f.streamFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, bytes.NewReader(inBytes), stdout, stderr, name, args...)
	}
	return nil
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if f.lookPath != nil {
		if p, ok := f.lookPath[file]; ok {
			return p, nil
		}
	}
	return "", errors.New("not found: " + file)
}

func (f *fakeRunner) Calls() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func mustReadFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func TestParseStorageCfgAndStatus(t *testing.T) {
	cfg := ParseStorageCfg(mustReadFixture(t, "storage.cfg"))
	if len(cfg) != 5 {
		t.Fatalf("expected 5 storages, got %d", len(cfg))
	}
	status := ParsePVESMStatus(mustReadFixture(t, "pvesm_status.txt"))
	merged := mergeStorages(cfg, status)

	byName := map[string]StorageInfo{}
	for _, s := range merged {
		byName[s.Name] = s
	}
	if byName["USB_2TB"].Status != "inactive" {
		t.Fatalf("expected USB_2TB inactive, got %q", byName["USB_2TB"].Status)
	}
	if byName["DATA1"].Status != "active" || byName["DATA1"].Type != "zfspool" {
		t.Fatalf("unexpected DATA1: %+v", byName["DATA1"])
	}
	if byName["local-lvm"].ThinPool != "data" || byName["local-lvm"].VGName != "pve" {
		t.Fatalf("unexpected local-lvm: %+v", byName["local-lvm"])
	}
	if byName["DATA1"].AvailBytes != 1429217280*1024 {
		t.Fatalf("expected exact KiB->bytes conversion, got %d", byName["DATA1"].AvailBytes)
	}
}

func TestParseZFSListAndRoles(t *testing.T) {
	ds := ParseZFSList(mustReadFixture(t, "zfs_list.txt"))
	if len(ds) != 5 {
		t.Fatalf("expected 5 datasets, got %d", len(ds))
	}
	roles := map[string]ZFSDatasetInfo{}
	for _, d := range ds {
		roles[d.Name] = d
	}
	if roles["DATA1"].Role != "pool_root" {
		t.Fatalf("expected pool_root, got %q", roles["DATA1"].Role)
	}
	if roles["DATA1/immich"].Role != "dataset" || roles["DATA1/immich"].Mountpoint != "/mnt/data-immich" {
		t.Fatalf("unexpected DATA1/immich: %+v", roles["DATA1/immich"])
	}
	if roles["DATA1/subvol-105-disk-0"].Role != "pve_volume" {
		t.Fatalf("expected pve_volume for subvol, got %q", roles["DATA1/subvol-105-disk-0"].Role)
	}
	if roles["DATA1/vm-107-disk-0"].Role != "pve_volume" || roles["DATA1/vm-107-disk-0"].Mountpoint != "" {
		t.Fatalf("unexpected zvol: %+v", roles["DATA1/vm-107-disk-0"])
	}
}

func TestParseGuestConfigIgnoresSnapshotsAndCDROM(t *testing.T) {
	g := ParseGuestConfig(104, "qemu", "/etc/pve/qemu-server/104.conf", mustReadFixture(t, "qemu-104.conf"))
	if g.Name != "lab-vm" {
		t.Fatalf("expected lab-vm, got %q", g.Name)
	}
	if len(g.Volumes) != 3 {
		t.Fatalf("expected 3 active volumes (scsi0, efidisk0, tpmstate0), got %d: %+v", len(g.Volumes), g.Volumes)
	}
	for _, v := range g.Volumes {
		if strings.Contains(v.VolID, "disk-old") {
			t.Fatalf("snapshot section volume leaked into active config: %+v", v)
		}
		if strings.Contains(v.VolID, ".iso") {
			t.Fatalf("cdrom leaked into active volumes: %+v", v)
		}
	}

	ct := ParseGuestConfig(105, "lxc", "/etc/pve/lxc/105.conf", mustReadFixture(t, "lxc-105.conf"))
	if ct.Name != "immich-ct" {
		t.Fatalf("expected immich-ct, got %q", ct.Name)
	}
	if len(ct.Volumes) != 1 || ct.Volumes[0].VolID != "DATA1:subvol-105-disk-0" {
		t.Fatalf("unexpected LXC volumes: %+v", ct.Volumes)
	}
	if len(ct.BindMounts) != 1 || ct.BindMounts[0].HostPath != "/mnt/data-immich" || ct.BindMounts[0].GuestPath != "/photos" {
		t.Fatalf("unexpected LXC bind mounts: %+v", ct.BindMounts)
	}
}

func TestScanFullDiscoveryAndOrphans(t *testing.T) {
	tmp := t.TempDir()
	pveDir := filepath.Join(tmp, "etc", "pve")
	if err := os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pveDir, "storage.cfg"), []byte(mustReadFixture(t, "storage.cfg")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pveDir, "qemu-server", "104.conf"), []byte(mustReadFixture(t, "qemu-104.conf")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pveDir, "lxc", "105.conf"), []byte(mustReadFixture(t, "lxc-105.conf")), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmdLine := name + " " + strings.Join(args, " ")
			switch {
			case name == "pveversion":
				return []byte("pve-manager/8.3.0/abc123\n"), nil, nil
			case cmdLine == "pvesm status":
				return []byte(mustReadFixture(t, "pvesm_status.txt")), nil, nil
			case strings.HasPrefix(cmdLine, "zfs list -H -p"):
				return []byte(mustReadFixture(t, "zfs_list.txt")), nil, nil
			case strings.HasPrefix(cmdLine, "zfs list -H -t snapshot"):
				return []byte("DATA1/immich@bdr-20261218-010000\nDATA1/immich@manual\n"), nil, nil
			case strings.HasPrefix(cmdLine, "lvs "):
				return []byte(mustReadFixture(t, "lvs.txt")), nil, nil
			case cmdLine == "pvesm list USB_2TB":
				t.Fatalf("must not call pvesm list on inactive storage USB_2TB")
			case cmdLine == "pvesm list DATA1":
				return []byte("Volid Format Type Size VMID\nDATA1:subvol-105-disk-0 subvol rootdir 8589934592 105\nDATA1:vm-107-disk-0 raw images 34359738368 107\n"), nil, nil
			case cmdLine == "pvesm list local-lvm":
				return []byte("Volid Format Type Size VMID\nlocal-lvm:vm-104-disk-0 raw images 34359738368 104\nlocal-lvm:vm-104-disk-1 raw images 4194304 104\nlocal-lvm:vm-104-disk-2 raw images 4194304 104\nlocal-lvm:vm-999-orphan raw images 10737418240 999\n"), nil, nil
			case cmdLine == "pvesm list backup2":
				return []byte("Volid Format Type Size VMID\nbackup2:vzdump-qemu-104.vma.zst vma backup 104857600 104\n"), nil, nil
			case cmdLine == "pvesm list local":
				return []byte("Volid Format Type Size VMID\nlocal:iso/proxmox-ve_9.3-1.iso iso iso 1572864000 0\n"), nil, nil
			}
			return nil, nil, nil
		},
	}

	env := Env{
		PVEDir:   pveDir,
		Runner:   runner,
		Now:      func() time.Time { return time.Date(2026, 12, 19, 13, 20, 0, 0, time.UTC) },
		Hostname: func() (string, error) { return "pve-lab.local", nil },
	}
	inv, err := Scan(context.Background(), env)
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if inv.Hostname != "pve-lab" || inv.PVEVersion != "8.3.0" {
		t.Fatalf("unexpected node identity: %+v", inv)
	}
	if len(inv.Guests) != 2 {
		t.Fatalf("expected 2 guests, got %d", len(inv.Guests))
	}
	if len(inv.LVMVolumes) != 4 {
		t.Fatalf("expected 4 LVM volumes, got %d", len(inv.LVMVolumes))
	}
	if len(inv.Orphans) != 2 {
		t.Fatalf("expected 2 orphan volumes (DATA1:vm-107-disk-0 and local-lvm:vm-999-orphan), got %d: %+v", len(inv.Orphans), inv.Orphans)
	}
}

func TestFileLockContention(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "bdr-pve.lock")
	l1, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock 1 failed: %v", err)
	}
	defer func() { _ = l1.Release() }()

	if _, err := AcquireLock(lockPath); err == nil {
		t.Fatalf("expected second AcquireLock to fail while lock held")
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}
	l2, err := AcquireLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireLock after Release failed: %v", err)
	}
	_ = l2.Release()
}
