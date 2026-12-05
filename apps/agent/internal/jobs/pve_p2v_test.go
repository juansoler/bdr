package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

func boolPtr(v bool) *bool { return &v }

func TestSynthesizeP2VConfigWindowsVSS(t *testing.T) {
	manifest := pkgimg.Manifest{
		SchemaVersion: 1,
		ManifestID:    "img-win-1",
		Kind:          "image",
		ImageMode:     pkgimg.ModeVSSVolumes,
		Host: pkgimg.Host{
			Hostname:  "SRV_WIN11",
			OSFamily:  "windows",
			OSVersion: "Windows 11 Pro",
		},
		Security: pkgimg.Security{
			BootMode:   "uefi",
			SecureBoot: true,
			TPM:        true,
		},
		RestoreHints: pkgimg.RestoreHints{
			SystemDisk:       0,
			ExpectedFirmware: "uefi",
		},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", TotalBytes: (50 << 30) + 1234},
			{Index: 2, Table: "gpt", TotalBytes: 100 << 30},
		},
	}

	payload := contracts.RestoreVMJobPayload{
		Mode:        "new",
		Cores:       4,
		MemoryMiB:   8192,
		NetLinkDown: boolPtr(true),
	}

	vm, keyMap, err := synthesizeP2VConfig(manifest, payload, "local-zfs")
	if err != nil {
		t.Fatalf("synthesizeP2VConfig: %v", err)
	}
	if vm.Name != "srv-win11-pve" {
		t.Fatalf("Name = %q, esperaba srv-win11-pve", vm.Name)
	}
	cfg := vm.Config
	if cfg["ostype"] != "win11" || cfg["bios"] != "ovmf" || cfg["machine"] != "q35" {
		t.Fatalf("config base inesperada: %+v", cfg)
	}
	if cfg["efidisk0"] != "local-zfs:1,efitype=4m,pre-enrolled-keys=1" {
		t.Fatalf("efidisk0 = %q", cfg["efidisk0"])
	}
	if cfg["tpmstate0"] != "local-zfs:1,version=v2.0" {
		t.Fatalf("tpmstate0 = %q", cfg["tpmstate0"])
	}
	if cfg["net0"] != "e1000,bridge=vmbr0,link_down=1" {
		t.Fatalf("net0 = %q", cfg["net0"])
	}
	if cfg["sata0"] != "local-zfs:51" || cfg["sata1"] != "local-zfs:100" {
		t.Fatalf("discos SATA inesperados: sata0=%q sata1=%q", cfg["sata0"], cfg["sata1"])
	}
	if cfg["boot"] != "order=sata0" {
		t.Fatalf("boot = %q", cfg["boot"])
	}
	// Mapeo de índices no contiguos (0 y 2) sin tocar efidisk0/tpmstate0.
	if keyMap[0] != "sata0" || keyMap[2] != "sata1" || len(keyMap) != 2 {
		t.Fatalf("keyMap = %+v", keyMap)
	}
}

func TestSynthesizeP2VConfigLinuxAndBIOS(t *testing.T) {
	manifest := pkgimg.Manifest{
		SchemaVersion: 1,
		Kind:          "image",
		Host:          pkgimg.Host{Hostname: "deb-app", OSFamily: "linux"},
		Security:      pkgimg.Security{BootMode: "bios"},
		Disks:         []pkgimg.Disk{{Index: 0, Table: "mbr", TotalBytes: 20 << 30}},
	}
	vm, keyMap, err := synthesizeP2VConfig(manifest, contracts.RestoreVMJobPayload{
		TargetName: "deb-restored",
		NetBridge:  "vmbr1",
	}, "local-lvm")
	if err != nil {
		t.Fatalf("synthesizeP2VConfig: %v", err)
	}
	if vm.Config["ostype"] != "l26" || vm.Config["bios"] != "seabios" {
		t.Fatalf("config Linux BIOS inesperada: %+v", vm.Config)
	}
	if _, hasEFI := vm.Config["efidisk0"]; hasEFI {
		t.Fatal("BIOS no debe llevar efidisk0")
	}
	if _, hasTPM := vm.Config["tpmstate0"]; hasTPM {
		t.Fatal("Linux BIOS no debe llevar tpmstate0 por defecto")
	}
	if vm.Config["net0"] != "virtio,bridge=vmbr1" {
		t.Fatalf("net0 = %q", vm.Config["net0"])
	}
	if keyMap[0] != "scsi0" {
		t.Fatalf("keyMap = %+v", keyMap)
	}
}

func TestEnsureESPFallbackLoader(t *testing.T) {
	esp := t.TempDir()
	msDir := filepath.Join(esp, "EFI", "Microsoft", "Boot")
	if err := os.MkdirAll(msDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte("EFI-WINDOWS-BOOTMGFW")
	if err := os.WriteFile(filepath.Join(msDir, "bootmgfw.efi"), want, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := ensureESPFallbackLoader(esp); err != nil {
		t.Fatalf("ensureESPFallbackLoader: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(esp, "EFI", "Boot", "bootx64.efi"))
	if err != nil {
		t.Fatalf("bootx64.efi no creado: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("contenido bootx64.efi = %q, esperaba %q", got, want)
	}
}

// Regresión P2V: synthesizeP2VConfig genera specs "storage:<GiB>" sin parámetro
// "size=..."; buildNewVMCreatePlan debe preservar los GiB reales (51G, 100G) en
// qm set en lugar de degradarlos a 1 GiB.
func TestBuildNewVMCreatePlanPreservesP2VDiskSizes(t *testing.T) {
	manifest := pkgimg.Manifest{
		SchemaVersion: 1,
		Kind:          "image",
		Host:          pkgimg.Host{Hostname: "win-srv", OSFamily: "windows"},
		Security:      pkgimg.Security{BootMode: "uefi"},
		Disks: []pkgimg.Disk{
			{
				Index: 0, Table: "gpt", TotalBytes: 60 << 30,
				Partitions: []pkgimg.Partition{{Index: 1, Offset: 1 << 20, Size: 100 << 20, Role: pkgimg.RoleESP}},
			},
			{Index: 1, Table: "gpt", TotalBytes: 200 << 30},
		},
	}
	vm, _, err := synthesizeP2VConfig(manifest, contracts.RestoreVMJobPayload{Mode: "new"}, "local-lvm")
	if err != nil {
		t.Fatal(err)
	}
	_, diskArgs := buildNewVMCreatePlan(120, vm.Name, vm.Config, "local-lvm")
	joined := strings.Join(diskArgs, " ")
	for _, want := range []string{
		"--efidisk0=local-lvm:1,efitype=4m,pre-enrolled-keys=0",
		"--sata0=local-lvm:60",
		"--sata1=local-lvm:200",
		"--tpmstate0=local-lvm:1,version=v2.0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("diskArgs = %v; falta %q", diskArgs, want)
		}
	}
}

func TestSynthesizeP2VConfigMBRWithoutESPForcesBIOS(t *testing.T) {
	manifest := pkgimg.Manifest{
		SchemaVersion: 1,
		Kind:          "image",
		Host:          pkgimg.Host{Hostname: "legacy-win", OSFamily: "windows"},
		Security:      pkgimg.Security{BootMode: "uefi"},
		Disks: []pkgimg.Disk{
			{
				Index: 0, Table: "mbr", TotalBytes: 80 << 30,
				Partitions: []pkgimg.Partition{{Index: 1, Offset: 1 << 20, Size: 79 << 30, Role: pkgimg.RoleData}},
			},
		},
	}
	vm, _, err := synthesizeP2VConfig(manifest, contracts.RestoreVMJobPayload{
		Mode: "new", Firmware: "uefi",
	}, "local-lvm")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Config["bios"] != "seabios" {
		t.Fatalf("bios = %q; esperaba seabios para imagen MBR sin ESP", vm.Config["bios"])
	}
	if _, hasEFI := vm.Config["efidisk0"]; hasEFI {
		t.Fatal("imagen MBR forzada a BIOS no debe adjuntar efidisk0")
	}
}

func TestFinalizeESPForVMRefreshesStaleBootX64AndCopiesGrubCfg(t *testing.T) {
	esp := t.TempDir()
	// EFI/BOOT ya existe con un binario viejo y sin grubx64.efi ni grub.cfg.
	if err := os.MkdirAll(filepath.Join(esp, "EFI", "BOOT"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(esp, "EFI", "BOOT", "BOOTX64.EFI"), []byte("STALE"), 0o644); err != nil {
		t.Fatal(err)
	}
	ubuntuDir := filepath.Join(esp, "EFI", "ubuntu")
	if err := os.MkdirAll(ubuntuDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(ubuntuDir, "shimx64.efi"), []byte("REAL-SHIM"), 0o644)
	_ = os.WriteFile(filepath.Join(ubuntuDir, "grubx64.efi"), []byte("REAL-GRUB"), 0o644)
	_ = os.WriteFile(filepath.Join(ubuntuDir, "grub.cfg"), []byte("search.fs_uuid 1234 root"), 0o644)

	prevMnt := mountESPFunc
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	t.Cleanup(func() { mountESPFunc = prevMnt })

	finalizeESPForVM(context.Background(), "/dev/nbd0", espDiskFixture(), uefiManifest(), nil)

	gotBoot, err := os.ReadFile(filepath.Join(esp, "EFI", "BOOT", "BOOTX64.EFI"))
	if err != nil || string(gotBoot) != "REAL-SHIM" {
		t.Fatalf("BOOTX64.EFI = %q (err=%v); esperaba REAL-SHIM", gotBoot, err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(esp, "EFI", "BOOT", "grub.cfg"))
	if err != nil || !strings.Contains(string(gotCfg), "search.fs_uuid") {
		t.Fatalf("grub.cfg no copiado a EFI/BOOT: %q (err=%v)", gotCfg, err)
	}
}
