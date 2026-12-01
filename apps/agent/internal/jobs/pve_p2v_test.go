package jobs

import (
	"os"
	"path/filepath"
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
