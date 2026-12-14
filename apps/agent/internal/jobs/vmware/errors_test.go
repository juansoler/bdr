// Clasificación de faults vSphere tipados. El detalle SOAP puede traer el
// fault como valor o puntero según el host (vcsim lo trae como VALOR): la
// clasificación no puede depender de eso.
package vmware

import (
	"testing"

	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// soapFaultOf compone un error soapFaultError-like con el fault tipado en el
// detalle, como el que devuelve RoundTrip ante un fault del host.
func soapFaultOf(fault any) error {
	f := &soap.Fault{
		Code:   "ServerFaultCode",
		String: "fault de prueba",
	}
	f.Detail.Fault = fault
	return soap.WrapSoapFault(f)
}

func TestClassifyManagedObjectNotFound(t *testing.T) {
	ref := types.ManagedObjectReference{Type: "VirtualMachine", Value: "vm-7"}
	// Valor (como lo serializa vcsim/ESXi).
	if got := Classify(soapFaultOf(types.ManagedObjectNotFound{Obj: ref}),
		"https://esxi.lab.local/sdk"); CodeOf(got) != CodeVMNotFound {
		t.Fatalf("código %q; quería %q (%v)", CodeOf(got), CodeVMNotFound, got)
	}
	// Puntero (por si un cliente lo reenvuelve).
	if got := Classify(soapFaultOf(&types.ManagedObjectNotFound{Obj: ref}),
		"https://esxi.lab.local/sdk"); CodeOf(got) != CodeVMNotFound {
		t.Fatalf("código %q; quería %q (%v)", CodeOf(got), CodeVMNotFound, got)
	}
}

func TestClassifyLoginYVersion(t *testing.T) {
	cases := []struct {
		fault any
		want  string
	}{
		{types.InvalidLogin{}, CodeAuth},
		{&types.InvalidLogin{}, CodeAuth},
		{types.RestrictedVersionFault{}, CodeLicenseRestricted},
		{&types.NoPermission{PrivilegeId: "VirtualMachine.Interact.PowerOn"}, CodeAuth},
		{types.InvalidRequest{}, CodeConnection}, // no catalogado → conexión
	}
	for _, tc := range cases {
		if got := Classify(soapFaultOf(tc.fault), "https://esxi.lab.local/sdk"); CodeOf(got) != tc.want {
			t.Fatalf("fault %T → código %q; quería %q (%v)", tc.fault, CodeOf(got), tc.want, got)
		}
	}
}
