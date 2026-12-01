package rescue

import "testing"

func TestParseKernelCmdline(t *testing.T) {
	line := `BOOT_IMAGE=/boot/vmlinuz-lts modules=loop,squashfs bdr.server=https://bdr.local bdr.code=BDR-2345-6789-ABCD bdr.disk_map=0=/dev/nvme0n1,1=/dev/sda bdr.insecure=1 bdr.yes=1 quiet`
	got := ParseKernelCmdline(line)
	if got.ServerURL != "https://bdr.local" {
		t.Fatalf("server: %q", got.ServerURL)
	}
	if got.Code != "BDR-2345-6789-ABCD" {
		t.Fatalf("code: %q", got.Code)
	}
	if got.DiskMap != "0=/dev/nvme0n1,1=/dev/sda" {
		t.Fatalf("disk_map: %q", got.DiskMap)
	}
	if !got.InsecureTLS || !got.AutoConfirm {
		t.Fatalf("flags bool: %+v", got)
	}
}

func TestParseDiskMap(t *testing.T) {
	m, err := ParseDiskMap("0=/dev/nvme0n1, 1=/dev/sda")
	if err != nil {
		t.Fatalf("ParseDiskMap: %v", err)
	}
	if m[0] != "/dev/nvme0n1" || m[1] != "/dev/sda" {
		t.Fatalf("mapa inesperado: %+v", m)
	}

	single, err := ParseDiskMap("/dev/vda")
	if err != nil || single[0] != "/dev/vda" {
		t.Fatalf("atajo de disco único falló: %v %+v", err, single)
	}
}
