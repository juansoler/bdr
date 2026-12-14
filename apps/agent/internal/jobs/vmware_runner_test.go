// Tests del runner VMware en el paquete jobs: VMWARE_TEST y VMWARE_INVENTORY
// de punta a punta contra vcsim (incluida la entrega gzip+base64 del
// inventario y la conversión de errores al catálogo E_VMWARE_*).
package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/url"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	pkglogging "github.com/juansoler/bdr/packages/logging"
	"github.com/vmware/govmomi/simulator"
)

func newTestVMwareRunner(t *testing.T) *VMwareRunner {
	t.Helper()
	return NewVMwareRunner("", pkglogging.NewWithWriter(io.Discard, "error"))
}

// startVMwareSim arranca vcsim y devuelve credenciales efímeras listas para
// el runner (CA extraída del handshake TLS).
func startVMwareSim(t *testing.T, m *simulator.Model, instanceID string) *contracts.VMwareCredentials {
	t.Helper()
	if err := m.Create(); err != nil {
		t.Fatalf("crear simulador: %v", err)
	}
	t.Cleanup(m.Remove)
	m.Service.TLS = new(tls.Config)
	server := m.Service.NewServer()
	t.Cleanup(server.Close)
	user := simulator.DefaultLogin.Username()
	pass, _ := simulator.DefaultLogin.Password()
	m.Service.Listen.User = url.UserPassword(user, pass)

	conn, err := tls.Dial("tcp", server.URL.Host, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS dial: %v", err)
	}
	chain := conn.ConnectionState().PeerCertificates
	conn.Close()
	ca := chain[len(chain)-1]
	return &contracts.VMwareCredentials{
		InstanceID: instanceID,
		URL:        "https://" + server.URL.Host + "/sdk",
		Username:   user, Password: pass,
		VerifyTLS: true,
		CAPEM:     string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})),
	}
}

func TestVMwareRunnerTest(t *testing.T) {
	creds := startVMwareSim(t, simulator.ESX(), "inst-test")
	run := newTestVMwareRunner(t)
	out, err := run.Test(context.Background(), creds,
		contracts.VMwareTestJobPayload{InstanceID: creds.InstanceID, Name: "lab"},
		func(_ int, _ string, _ int64) {})
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	var result contracts.VMwareTestJobResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("resultado no interpretable: %v", err)
	}
	if result.Type != contracts.VMwareTypeESXi || result.Version == "" {
		t.Fatalf("resultado incompleto: %+v", result)
	}
}

func TestVMwareRunnerTestAuthFailure(t *testing.T) {
	creds := startVMwareSim(t, simulator.ESX(), "inst-test")
	creds.Password = "wrong-password"
	run := newTestVMwareRunner(t)
	_, err := run.Test(context.Background(), creds,
		contracts.VMwareTestJobPayload{InstanceID: creds.InstanceID},
		func(_ int, _ string, _ int64) {})
	if err == nil {
		t.Fatal("esperaba fallo de autenticación")
	}
	if got := ErrorCode(err); got != "E_VMWARE_AUTH" {
		t.Fatalf("código %q; quería E_VMWARE_AUTH (%v)", got, err)
	}
}

func TestVMwareRunnerTestNoCreds(t *testing.T) {
	run := newTestVMwareRunner(t)
	_, err := run.Test(context.Background(), nil,
		contracts.VMwareTestJobPayload{InstanceID: "x"},
		func(_ int, _ string, _ int64) {})
	if got := ErrorCode(err); got != "E_VMWARE_CREDENTIALS" {
		t.Fatalf("código %q; quería E_VMWARE_CREDENTIALS", got)
	}
}

func TestVMwareRunnerInventory(t *testing.T) {
	creds := startVMwareSim(t, simulator.VPX(), "inst-inv")
	run := newTestVMwareRunner(t)
	out, err := run.Inventory(context.Background(), creds,
		contracts.VMwareInventoryJobPayload{InstanceID: "inst-inv"},
		func(_ int, _ string, _ int64) {})
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	var result contracts.VMwareInventoryJobResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("resultado no interpretable: %v", err)
	}
	if result.InstanceID != "inst-inv" || result.Type != contracts.VMwareTypeVCenter {
		t.Fatalf("resumen incorrecto: %+v", result)
	}
	if result.Counts.Hosts == 0 || result.Counts.VMs == 0 || result.Counts.Datastores == 0 {
		t.Fatalf("conteos vacíos: %+v", result.Counts)
	}

	// Decodifica gzip+b64 y valida el JSON del inventario completo.
	gz, err := base64.StdEncoding.DecodeString(result.InventoryGzipB64)
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	raw, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatalf("leer inventario: %v", err)
	}
	var inv contracts.VMwareInventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatalf("inventario no interpretable: %v", err)
	}
	if len(inv.VMs) != result.Counts.VMs || len(inv.Hosts) != result.Counts.Hosts {
		t.Fatalf("conteos inconsistentes con el inventario: %+v vs %+v",
			result.Counts, len(inv.VMs))
	}
	for _, vm := range inv.VMs {
		for _, d := range vm.Disks {
			if d.ControllerType == "" {
				t.Fatalf("disco %s de %s sin controladora resuelta: %+v", d.Label, vm.Name, d)
			}
		}
	}
}
