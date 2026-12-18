package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

type fakeLXCProvisioner struct {
	gotHdr     lxcMigrateHeader
	gotPayload contracts.MigrateLXCRecvJobPayload
	gotSize    int64
}

func (f *fakeLXCProvisioner) RestoreLXCFromArchive(_ context.Context, hdr lxcMigrateHeader, payload contracts.MigrateLXCRecvJobPayload, archivePath string, _ func(int, string, int64)) (int, string, string, bool, error) {
	f.gotHdr = hdr
	f.gotPayload = payload
	if fi, err := os.Stat(archivePath); err == nil {
		f.gotSize = fi.Size()
	}
	return hdr.VMID, hdr.Name, payload.TargetStorage, true, nil
}

func TestMigrateLXCRecvWithProvisioner(t *testing.T) {
	stream := newPipeMigrateStream()
	hdr := lxcMigrateHeader{
		VMID:   105,
		Name:   "ct-web",
		Node:   "pve1",
		Mode:   "snapshot",
		Config: map[string]string{"rootfs": "local-zfs:subvol-105-disk-0,size=8G", "net0": "name=eth0,bridge=vmbr1"},
	}
	hdrBytes, _ := json.Marshal(hdr)
	fakeArchive := bytes.Repeat([]byte("lxc-zstd-payload-"), 1024)

	errCh := make(chan error, 1)
	go func() {
		var wire bytes.Buffer
		if _, err := writeFramedStream(context.Background(), &wire, hdrBytes, bytes.NewReader(fakeArchive), nil); err != nil {
			errCh <- err
			return
		}
		errCh <- stream.PushMigrateStream(context.Background(), "sess-lxc-1", bytes.NewReader(wire.Bytes()))
	}()

	runner := &VMRunner{DataDir: t.TempDir(), Log: logging.New("error")}
	prov := &fakeLXCProvisioner{}
	raw, err := runner.migrateLXCRecvWithProvisioner(context.Background(), stream, contracts.MigrateLXCRecvJobPayload{
		InstanceID:    "pve-2",
		TargetStorage: "local-lvm",
		BridgeMap:     map[string]string{"vmbr1": "vmbr0"},
		VMIDPolicy:    "preserve_or_auto",
		SessionID:     "sess-lxc-1",
	}, prov, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("migrateLXCRecvWithProvisioner: %v", err)
	}
	if serr := <-errCh; serr != nil {
		t.Fatalf("push stream: %v", serr)
	}
	if prov.gotHdr.VMID != 105 || prov.gotSize != int64(len(fakeArchive)) {
		t.Fatalf("unexpected provisioner input: hdr=%+v size=%d", prov.gotHdr, prov.gotSize)
	}
	var res contracts.MigrateLXCRecvJobResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if res.TargetVMID != 105 || res.TargetStorage != "local-lvm" || !res.Verified {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestPVEHelpersVMIDPolicyAndRemaps(t *testing.T) {
	taken := map[int]bool{100: true}
	isTaken := func(id int) bool { return taken[id] }
	nextFree := func() (int, error) { return 101, nil }

	// preserve_or_auto con VMID libre
	if id, err := resolveTargetVMIDWithChecker(105, "preserve_or_auto", isTaken, nextFree); err != nil || id != 105 {
		t.Fatalf("got (%d, %v), want (105, nil)", id, err)
	}
	// preserve_or_auto con conflicto -> fallback a nextFree
	if id, err := resolveTargetVMIDWithChecker(100, "preserve_or_auto", isTaken, nextFree); err != nil || id != 101 {
		t.Fatalf("got (%d, %v), want (101, nil)", id, err)
	}
	// preserve_or_fail con conflicto -> error
	if _, err := resolveTargetVMIDWithChecker(100, "preserve_or_fail", isTaken, nextFree); err == nil {
		t.Fatal("expected conflict error for preserve_or_fail")
	}
	// auto -> siempre nextFree
	if id, err := resolveTargetVMIDWithChecker(105, "auto", isTaken, nextFree); err != nil || id != 101 {
		t.Fatalf("got (%d, %v), want (101, nil)", id, err)
	}
	// error de nextFree propagado
	if _, err := resolveTargetVMIDWithChecker(0, "auto", isTaken, func() (int, error) { return 0, fmt.Errorf("boom") }); err == nil {
		t.Fatal("expected error from nextFree")
	}

	// Remapeo de storage y bridge
	linkDown := true
	cfg := map[string]string{
		"cores":  "4",
		"memory": "4096",
		"scsi0":  "DATA1:vm-105-disk-0,size=32G,discard=on",
		"scsi1":  "local-zfs:vm-105-disk-1,size=64G",
		"net0":   "virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr1,firewall=1",
	}
	args, diskArgs := buildNewVMCreatePlanWithOptions(105, "web01", cfg, "local-lvm",
		map[string]string{"DATA1": "fast-nvme"},
		map[string]string{"vmbr1": "vmbr0"},
		&linkDown,
	)
	joinedArgs := strings.Join(args, " ")
	if !strings.Contains(joinedArgs, "bridge=vmbr0") || !strings.Contains(joinedArgs, "link_down=1") {
		t.Fatalf("expected remapped bridge=vmbr0 and link_down=1 in args: %s", joinedArgs)
	}
	joinedDisks := strings.Join(diskArgs, " ")
	if !strings.Contains(joinedDisks, "--scsi0=fast-nvme:32,discard=on") || !strings.Contains(joinedDisks, "--scsi1=local-lvm:64") {
		t.Fatalf("expected remapped storages in diskArgs: %s", joinedDisks)
	}
}
