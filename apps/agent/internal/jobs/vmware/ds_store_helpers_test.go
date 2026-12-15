// Tests del descriptor VMDK vmfs que la vía de restore sube al datastore:
// el formato debe ser EXACTAMENTE el que DiskLib de ESXi acepta. El token de
// tipo de extent va SIN comillas (`RW <n> VMFS "<flat>"`); con `"vmfs"`
// entrecomillado, DiskLib_Check devuelve "not a virtual disk (15)" y la VM
// restaurada registra discos de 0 MB que no enumeran (regresión del primer
// cross real, detectada con vmkfstools + datastore browser en el lab).
package vmware

import (
	"strings"
	"testing"
)

func TestVMFSDiskDescriptor(t *testing.T) {
	const capacity = int64(32 << 30) // 32 GiB
	desc := vmfsDiskDescriptor("disk1", capacity)

	if !strings.Contains(desc, `RW 67108864 VMFS "disk1-flat.vmdk"`) {
		t.Fatalf("extent sin el token VMFS sin comillas:\n%s", desc)
	}
	if strings.Contains(desc, `RW 67108864 "vmfs"`) {
		t.Fatalf("el tipo de extent NO debe ir entrecomillado:\n%s", desc)
	}
	if !strings.Contains(desc, `ddb.virtualHWVersion = "14"`) {
		t.Fatalf("falta ddb.virtualHWVersion (DiskLib lo exige):\n%s", desc)
	}
	if !strings.Contains(desc, `createType="vmfs"`) {
		t.Fatalf("falta createType:\n%s", desc)
	}
	if !strings.Contains(desc, `ddb.adapterType = "lsilogic"`) {
		t.Fatalf("falta ddb.adapterType:\n%s", desc)
	}
	// Sectores exactos: 32 GiB / 512.
	if !strings.Contains(desc, "RW 67108864") {
		t.Fatalf("sectores incorrectos para la capacidad:\n%s", desc)
	}
}

func TestVMFSDiskDescriptorGeometry(t *testing.T) {
	// Disco pequeño: cilindros = sectores/(16*63), mínimo 1.
	small := vmfsDiskDescriptor("disk0", 4<<20)
	if !strings.Contains(small, `RW 8192 VMFS "disk0-flat.vmdk"`) {
		t.Fatalf("extent del disco pequeño:\n%s", small)
	}
	if !strings.Contains(small, `ddb.geometry.cylinders = "8"`) {
		t.Fatalf("cilindros del disco pequeño:\n%s", small)
	}

	// Disco grande: cilindros topados a 16383 (BIOS LSI Logic).
	big := vmfsDiskDescriptor("disk1", 32<<30)
	if !strings.Contains(big, `ddb.geometry.cylinders = "16383"`) {
		t.Fatalf("cilindros sin topear:\n%s", big)
	}
}
