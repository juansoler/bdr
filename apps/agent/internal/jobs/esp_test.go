package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

func writeESPFile(t *testing.T, root string, rel ...string) string {
	t.Helper()
	full := filepath.Join(append([]string{root}, rel...)...)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("EFI-"+strings.Join(rel, "-")), 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestDetectESPLoader(t *testing.T) {
	cases := []struct {
		name      string
		files     [][]string
		hint      string
		wantPath  string
		wantLabel string
		wantKind  string
		wantOK    bool
	}{
		{
			name: "ubuntu con shim y grub prefiere shim",
			files: [][]string{
				{"EFI", "ubuntu", "shimx64.efi"},
				{"EFI", "ubuntu", "grubx64.efi"},
			},
			wantPath:  `\EFI\ubuntu\shimx64.efi`,
			wantLabel: "Ubuntu",
			wantKind:  "shim",
			wantOK:    true,
		},
		{
			name:      "fedora solo grub",
			files:     [][]string{{"EFI", "fedora", "grubx64.efi"}},
			wantPath:  `\EFI\fedora\grubx64.efi`,
			wantLabel: "Fedora",
			wantKind:  "grub",
			wantOK:    true,
		},
		{
			name:      "windows bootmgfw",
			files:     [][]string{{"EFI", "Microsoft", "Boot", "bootmgfw.efi"}},
			wantPath:  `\EFI\Microsoft\Boot\bootmgfw.efi`,
			wantLabel: "Windows Boot Manager",
			wantKind:  "windows",
			wantOK:    true,
		},
		{
			name:      "solo cargador removible en mayusculas",
			files:     [][]string{{"EFI", "BOOT", "BOOTX64.EFI"}},
			wantPath:  `\EFI\BOOT\BOOTX64.EFI`,
			wantLabel: "BDR Restored OS",
			wantKind:  "fallback",
			wantOK:    true,
		},
		{
			name: "case insensible en todo el arbol",
			files: [][]string{
				{"efi", "Ubuntu", "SHIMX64.EFI"},
			},
			wantPath:  `\efi\Ubuntu\SHIMX64.EFI`,
			wantLabel: "Ubuntu",
			wantKind:  "shim",
			wantOK:    true,
		},
		{
			name: "desempate por version del origen",
			files: [][]string{
				{"EFI", "fedora", "grubx64.efi"},
				{"EFI", "ubuntu", "grubx64.efi"},
			},
			hint:      "ubuntu 24.04 lts",
			wantPath:  `\EFI\ubuntu\grubx64.efi`,
			wantLabel: "Ubuntu",
			wantKind:  "grub",
			wantOK:    true,
		},
		{
			name: "systemd-boot",
			files: [][]string{
				{"EFI", "systemd", "systemd-bootx64.efi"},
			},
			wantPath:  `\EFI\systemd\systemd-bootx64.efi`,
			wantLabel: "systemd-boot",
			wantKind:  "systemd",
			wantOK:    true,
		},
		{
			name:   "ESP vacia",
			files:  [][]string{{"EFI", "Microsoft", "Boot", "bootmgr.efi"}},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, rel := range tc.files {
				writeESPFile(t, root, rel...)
			}
			got, ok := detectESPLoader(root, tc.hint)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, esperaba %v (got %+v)", ok, tc.wantOK, got)
			}
			if !tc.wantOK {
				return
			}
			if got.Path != tc.wantPath {
				t.Fatalf("Path = %q, esperaba %q", got.Path, tc.wantPath)
			}
			if got.Label != tc.wantLabel {
				t.Fatalf("Label = %q, esperaba %q", got.Label, tc.wantLabel)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, esperaba %q", got.Kind, tc.wantKind)
			}
		})
	}
}

func TestParseEfibootmgrVerbose(t *testing.T) {
	out := `BootCurrent: 0001
Timeout: 1 seconds
BootOrder: 0001,0000,0003
Boot0000* Windows Boot Manager	HD(1,GPT,aaaa,0x800,0x100000)/File(\EFI\Microsoft\Boot\bootmgfw.efi)WINDOWS
Boot0001* ubuntu	HD(1,GPT,aaaa,0x800,0x100000)/File(\EFI\ubuntu\shimx64.efi)
Boot0003  BDR Restored OS	HD(2,GPT,bbbb,0x800,0x100000)/File(\EFI\BOOT\BOOTX64.EFI)
`
	order, entries := parseEfibootmgrVerbose(out)
	if strings.Join(order, ",") != "0001,0000,0003" {
		t.Fatalf("BootOrder = %v", order)
	}
	if len(entries) != 3 {
		t.Fatalf("entradas = %d (%+v)", len(entries), entries)
	}
	if entries[0].Num != "0000" || entries[0].Label != "Windows Boot Manager" ||
		entries[0].Loader != `\EFI\Microsoft\Boot\bootmgfw.efi` {
		t.Fatalf("entrada 0 = %+v", entries[0])
	}
	if entries[1].Num != "0001" || entries[1].Label != "ubuntu" || entries[1].Loader != `\EFI\ubuntu\shimx64.efi` {
		t.Fatalf("entrada 1 = %+v", entries[1])
	}
	if entries[2].Label != "BDR Restored OS" {
		t.Fatalf("entrada 2 = %+v", entries[2])
	}
	// Las líneas de cabecera no deben confundirse con entradas.
	for _, e := range entries {
		if strings.ContainsAny(e.Num, "Cu:e") {
			t.Fatalf("cabecera interpretada como entrada: %+v", e)
		}
	}
}

type recordedCall struct {
	name string
	args []string
}

// stubExec sustituye la ejecución de comandos por una función de prueba y
// devuelve el registro de llamadas.
func stubExec(t *testing.T, fn func(name string, args []string) (string, error)) *[]recordedCall {
	t.Helper()
	var calls []recordedCall
	prev := execCmd
	execCmd = func(_ context.Context, _ time.Duration, name string, args ...string) (string, error) {
		calls = append(calls, recordedCall{name: name, args: args})
		return fn(name, args)
	}
	t.Cleanup(func() { execCmd = prev })
	return &calls
}

func espDiskFixture() pkgimg.Disk {
	return pkgimg.Disk{
		Index: 0, Table: "gpt", TotalBytes: 20 << 30,
		Partitions: []pkgimg.Partition{
			{Index: 1, Offset: 1 << 20, Size: 512 << 20, Role: pkgimg.RoleESP},
			{Index: 2, Offset: 513 << 20, Size: 19 << 30, Role: pkgimg.RoleOS},
		},
	}
}

func uefiManifest() pkgimg.Manifest {
	return pkgimg.Manifest{
		Host:     pkgimg.Host{OSFamily: "linux", OSVersion: "Ubuntu 24.04 LTS"},
		Security: pkgimg.Security{BootMode: "uefi"},
	}
}

func TestFixUEFIBootCreatesEntryForRealLoader(t *testing.T) {
	esp := t.TempDir()
	writeESPFile(t, esp, "EFI", "ubuntu", "shimx64.efi")
	writeESPFile(t, esp, "EFI", "ubuntu", "grubx64.efi")

	prevMnt, prevFW := mountESPFunc, efiFirmwarePath
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	efiFirmwarePath = t.TempDir()
	t.Cleanup(func() { mountESPFunc, efiFirmwarePath = prevMnt, prevFW })
	installFakeEfibootmgr(t)

	calls := stubExec(t, func(name string, args []string) (string, error) {
		switch {
		case name == "efibootmgr" && len(args) == 1 && args[0] == "-v":
			return "BootOrder: 0001\nBoot0001* Windows Boot Manager\tHD(1,GPT,x,0x800,0x100000)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)\n", nil
		case name == "efibootmgr" && len(args) > 0 && args[0] == "--create":
			return "Boot0007* Ubuntu\tHD(1,GPT,x,0x800,0x100000)/File(\\EFI\\ubuntu\\shimx64.efi)\n", nil
		case name == "efibootmgr" && len(args) == 0:
			return "BootOrder: 0001\nBoot0001* Windows Boot Manager\tHD(1,GPT,x,0x800,0x100000)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)\n", nil
		default:
			return "", nil
		}
	})

	var avisos []string
	fixUEFIBoot(context.Background(), "/dev/vda", espDiskFixture(), uefiManifest(), func(m string) {
		avisos = append(avisos, m)
	})
	if len(avisos) != 0 {
		t.Fatalf("avisos inesperados: %v", avisos)
	}

	var create, order *recordedCall
	for i := range *calls {
		c := &(*calls)[i]
		if c.name != "efibootmgr" {
			t.Fatalf("comando inesperado: %+v", *c)
		}
		if len(c.args) > 0 && c.args[0] == "--create" {
			create = c
		}
		if len(c.args) > 0 && c.args[0] == "--bootorder" {
			order = c
		}
	}
	if create == nil {
		t.Fatalf("no se creó la entrada: %+v", *calls)
	}
	joined := strings.Join(create.args, " ")
	for _, want := range []string{"--disk /dev/vda", "--part 1", "--label Ubuntu", "--loader \\EFI\\ubuntu\\shimx64.efi"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("--create sin %q: %s", want, joined)
		}
	}
	// No había ninguna entrada de este disco: la nueva va la primera.
	if order == nil {
		t.Fatalf("no se reordenó BootOrder: %+v", *calls)
	}
	if got := strings.Join(order.args, " "); !strings.Contains(got, "--bootorder 0007,0001") {
		t.Fatalf("--bootorder inesperado: %s", got)
	}
}

func TestFixUEFIBootSkipsExistingEntry(t *testing.T) {
	esp := t.TempDir()
	writeESPFile(t, esp, "EFI", "ubuntu", "shimx64.efi")

	prevMnt, prevFW := mountESPFunc, efiFirmwarePath
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	efiFirmwarePath = t.TempDir()
	t.Cleanup(func() { mountESPFunc, efiFirmwarePath = prevMnt, prevFW })
	installFakeEfibootmgr(t)

	calls := stubExec(t, func(name string, args []string) (string, error) {
		if name == "efibootmgr" && len(args) == 1 && args[0] == "-v" {
			return "BootOrder: 0001\nBoot0001* Ubuntu\tHD(1,GPT,x,0x800,0x100000)/File(\\EFI\\ubuntu\\shimx64.efi)\n", nil
		}
		return "", nil
	})

	fixUEFIBoot(context.Background(), "/dev/vda", espDiskFixture(), uefiManifest(), nil)
	for _, c := range *calls {
		if len(c.args) > 0 && (c.args[0] == "--create" || c.args[0] == "--bootorder") {
			t.Fatalf("no debía escribir en la NVRAM: %+v", c)
		}
	}
}

func TestFixUEFIBootKeepsOrderWhenDiskAlreadyBoots(t *testing.T) {
	esp := t.TempDir()
	writeESPFile(t, esp, "EFI", "ubuntu", "shimx64.efi")
	writeESPFile(t, esp, "EFI", "ubuntu", "grubx64.efi")

	prevMnt, prevFW := mountESPFunc, efiFirmwarePath
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	efiFirmwarePath = t.TempDir()
	t.Cleanup(func() { mountESPFunc, efiFirmwarePath = prevMnt, prevFW })
	installFakeEfibootmgr(t)

	calls := stubExec(t, func(name string, args []string) (string, error) {
		switch {
		case name == "efibootmgr" && len(args) == 1 && args[0] == "-v":
			// La entrada existente apunta a un cargador que sí está en esta ESP
			// (aunque no sea el preferido: el shim puntúa más).
			return "BootOrder: 0000\nBoot0000* Ubuntu\tHD(1,GPT,x,0x800,0x100000)/File(\\EFI\\ubuntu\\grubx64.efi)\n", nil
		case name == "efibootmgr" && len(args) > 0 && args[0] == "--create":
			return "Boot0009* Ubuntu\tHD(1,GPT,x,0x800,0x100000)/File(\\EFI\\ubuntu\\shimx64.efi)\n", nil
		default:
			return "", nil
		}
	})

	fixUEFIBoot(context.Background(), "/dev/vda", espDiskFixture(), uefiManifest(), nil)
	created := false
	for _, c := range *calls {
		if len(c.args) > 0 && c.args[0] == "--create" {
			created = true
		}
		if len(c.args) > 0 && c.args[0] == "--bootorder" {
			t.Fatalf("no debía reordenar un disco que ya arrancaba: %+v", c)
		}
	}
	if !created {
		t.Fatal("debía crear la entrada del cargador real")
	}
}

func TestFixUEFIBootWarnsWithoutLoader(t *testing.T) {
	esp := t.TempDir()
	prevMnt, prevFW := mountESPFunc, efiFirmwarePath
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	efiFirmwarePath = t.TempDir()
	t.Cleanup(func() { mountESPFunc, efiFirmwarePath = prevMnt, prevFW })
	installFakeEfibootmgr(t)
	calls := stubExec(t, func(string, []string) (string, error) { return "", nil })

	var avisos []string
	fixUEFIBoot(context.Background(), "/dev/vda", espDiskFixture(), uefiManifest(), func(m string) {
		avisos = append(avisos, m)
	})
	if len(avisos) != 1 || !strings.Contains(avisos[0], "no EFI loader found on the ESP") {
		t.Fatalf("avisos = %v", avisos)
	}
	if len(*calls) != 0 {
		t.Fatalf("no debía tocar la NVRAM: %+v", *calls)
	}
}

func TestFixUEFIBootSkipsBIOSImage(t *testing.T) {
	prevFW := efiFirmwarePath
	efiFirmwarePath = t.TempDir()
	t.Cleanup(func() { efiFirmwarePath = prevFW })
	calls := stubExec(t, func(string, []string) (string, error) { return "", nil })

	m := uefiManifest()
	m.Security.BootMode = "bios"
	fixUEFIBoot(context.Background(), "/dev/vda", espDiskFixture(), m, nil)
	if len(*calls) != 0 {
		t.Fatalf("una imagen BIOS no debe tocar la NVRAM: %+v", *calls)
	}
}

// installFakeEfibootmgr deja un efibootmgr ejecutable en el PATH para que
// exec.LookPath lo encuentre (la ejecución real está sustituida por stubExec).
func installFakeEfibootmgr(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// exec.LookPath en Windows no resuelve un script POSIX sin
		// extensión (#!/bin/sh): el fake depende del PATH de Unix.
		t.Skip("fake de efibootmgr requiere resolución de PATH POSIX")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "efibootmgr")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestFinalizeESPForVMCopiesShimAndGrub(t *testing.T) {
	esp := t.TempDir()
	shim := writeESPFile(t, esp, "EFI", "ubuntu", "shimx64.efi")
	grub := writeESPFile(t, esp, "EFI", "ubuntu", "grubx64.efi")

	prevMnt := mountESPFunc
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	t.Cleanup(func() { mountESPFunc = prevMnt })

	var avisos []string
	finalizeESPForVM(context.Background(), "/dev/pve/vm-100-disk-0", espDiskFixture(), uefiManifest(), func(m string) {
		avisos = append(avisos, m)
	})
	if len(avisos) != 0 {
		t.Fatalf("avisos inesperados: %v", avisos)
	}
	gotShim, err := os.ReadFile(filepath.Join(esp, "EFI", "Boot", "bootx64.efi"))
	if err != nil {
		t.Fatalf("bootx64.efi no creado: %v", err)
	}
	wantShim, _ := os.ReadFile(shim)
	if string(gotShim) != string(wantShim) {
		t.Fatal("bootx64.efi no es una copia del shim")
	}
	gotGrub, err := os.ReadFile(filepath.Join(esp, "EFI", "Boot", "grubx64.efi"))
	if err != nil {
		t.Fatalf("grubx64.efi no copiado junto al shim: %v", err)
	}
	wantGrub, _ := os.ReadFile(grub)
	if string(gotGrub) != string(wantGrub) {
		t.Fatal("grubx64.efi copiado no coincide")
	}
}

func TestFinalizeESPForVMWindowsFallback(t *testing.T) {
	esp := t.TempDir()
	bootmgfw := writeESPFile(t, esp, "EFI", "Microsoft", "Boot", "bootmgfw.efi")

	prevMnt := mountESPFunc
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	t.Cleanup(func() { mountESPFunc = prevMnt })

	m := uefiManifest()
	m.Host.OSFamily = "windows"
	m.Host.OSVersion = "Windows 11 Pro"
	finalizeESPForVM(context.Background(), "/dev/pve/vm-101-disk-0", espDiskFixture(), m, nil)

	got, err := os.ReadFile(filepath.Join(esp, "EFI", "Boot", "bootx64.efi"))
	if err != nil {
		t.Fatalf("bootx64.efi no creado: %v", err)
	}
	want, _ := os.ReadFile(bootmgfw)
	if string(got) != string(want) {
		t.Fatal("el fallback de Windows no es bootmgfw.efi")
	}
}

func TestFinalizeESPForVMWithoutLoaderWarns(t *testing.T) {
	esp := t.TempDir()
	prevMnt := mountESPFunc
	mountESPFunc = func(context.Context, string, pkgimg.Partition, bool) (string, func(), error) {
		return esp, func() {}, nil
	}
	t.Cleanup(func() { mountESPFunc = prevMnt })

	var avisos []string
	finalizeESPForVM(context.Background(), "/dev/pve/vm-102-disk-0", espDiskFixture(), uefiManifest(), func(m string) {
		avisos = append(avisos, m)
	})
	if len(avisos) != 1 || !strings.Contains(avisos[0], "contains no EFI loader") {
		t.Fatalf("avisos = %v", avisos)
	}
}

func TestFirstLoopDevice(t *testing.T) {
	cases := map[string]string{
		"/dev/loop0\n":                     "/dev/loop0",
		"/dev/loop13":                      "/dev/loop13",
		"unrecognized option: sizelimit\n": "",
		"":                                 "",
	}
	for in, want := range cases {
		if got := firstLoopDevice(in); got != want {
			t.Fatalf("firstLoopDevice(%q) = %q, esperaba %q", in, got, want)
		}
	}
}

func TestAttachLoopUsesBusyboxFallback(t *testing.T) {
	calls := stubExec(t, func(name string, args []string) (string, error) {
		if name != "losetup" {
			return "", nil
		}
		switch {
		case len(args) > 0 && args[0] == "--offset":
			return "", errors.New("losetup: unrecognized option: sizelimit")
		case len(args) == 1 && args[0] == "-f":
			return "/dev/loop0\n", nil
		case len(args) > 0 && args[0] == "-o":
			return "", nil
		}
		return "", nil
	})

	loop, detach, err := attachLoop(context.Background(), "/dev/vda", pkgimg.Partition{Offset: 1 << 20, Size: 32 << 20})
	if err != nil {
		t.Fatalf("attachLoop: %v", err)
	}
	if loop != "/dev/loop0" {
		t.Fatalf("loop = %q", loop)
	}
	detach()

	sawShortAttach := false
	for _, c := range *calls {
		if len(c.args) == 4 && c.args[0] == "-o" && c.args[2] == "/dev/loop0" && c.args[3] == "/dev/vda" {
			sawShortAttach = true
		}
	}
	if !sawShortAttach {
		t.Fatalf("no se usó el losetup de busybox: %+v", *calls)
	}
}
