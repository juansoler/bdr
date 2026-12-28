package jobs

import (
	"bytes"
	"io"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

func TestResolveDiskResize(t *testing.T) {
	orig := int64(500) << 30
	target, mode, resized := resolveDiskResize(0, orig, nil, "")
	if resized || target != orig || mode != contracts.DiskResizeModeAuto {
		t.Fatalf("unexpected no-op result: target=%d mode=%q resized=%v", target, mode, resized)
	}

	specs := []contracts.DiskResizeSpec{{DiskIndex: 0, SizeGiB: 250}}
	target, mode, resized = resolveDiskResize(0, orig, specs, contracts.DiskResizeModeProportional)
	if !resized || target != int64(250)<<30 || mode != contracts.DiskResizeModeProportional {
		t.Fatalf("unexpected resize result: target=%d mode=%q resized=%v", target, mode, resized)
	}

	// Otro disco no afectado.
	target, _, resized = resolveDiskResize(1, orig, specs, "")
	if resized || target != orig {
		t.Fatalf("disk 1 should not be resized")
	}

	// Mismo tamaño explícito -> resized=false.
	specsSame := []contracts.DiskResizeSpec{{DiskIndex: 0, SizeGiB: 500}}
	_, _, resized = resolveDiskResize(0, orig, specsSame, "")
	if resized {
		t.Fatalf("same size should report resized=false")
	}
}

func TestOverridePVEDiskSizeG(t *testing.T) {
	got := overridePVEDiskSizeG("local-lvm:vm-105-disk-0,size=500G,ssd=1", 250)
	want := "local-lvm:vm-105-disk-0,size=250G,ssd=1"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	got = overridePVEDiskSizeG("local-lvm:vm-105-disk-0,ssd=1", 100)
	want = "local-lvm:vm-105-disk-0,ssd=1,size=100G"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestWrapZeroPadReader(t *testing.T) {
	src := bytes.NewReader([]byte{1, 2, 3, 4})
	r := wrapZeroPadReader(src, 6)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	want := []byte{1, 2, 3, 4, 0, 0, 0, 0, 0, 0}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSynthesizeP2VConfig_WithDiskResize(t *testing.T) {
	m := pkgimg.Manifest{
		Kind: "image",
		Host: pkgimg.Host{Hostname: "winhost", OSFamily: "windows"},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", TotalBytes: int64(500) << 30},
		},
	}
	vm, keyMap, err := synthesizeP2VConfig(m, contracts.RestoreVMJobPayload{
		DiskResizes: []contracts.DiskResizeSpec{{DiskIndex: 0, SizeGiB: 250}},
	}, "local-lvm")
	if err != nil {
		t.Fatalf("synthesizeP2VConfig: %v", err)
	}
	k := keyMap[0]
	if vm.Config[k] != "local-lvm:250" {
		t.Fatalf("expected resized disk spec local-lvm:250, got %q", vm.Config[k])
	}
}
