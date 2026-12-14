// Tests de administración VMware: CRUD de instancias, prueba de conexión
// (job VMWARE_TEST), entrega de credenciales vinculada al job y gating de
// capacidades en el leasing.
package control_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/auth"
	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

func newVMwareTestAPI(t *testing.T) (*httptest.Server, *store.Memory) {
	t.Helper()
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

// seedAgentKey registra un agente con API key y capacidades dadas.
func seedAgentKey(t *testing.T, st *store.Memory, id, apiKey string, caps []string) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.Agents[id] = &store.Agent{
			ID: id, Hostname: id + "-host", OSFamily: "linux", Arch: "amd64",
			EnrolledAt: now, LastSeenAt: &now,
			APIKeyHash: auth.Hash(apiKey), Capabilities: caps,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func createVMwareInstance(t *testing.T, ts *httptest.Server, name, url string, agentID string) contracts.VMwareInstanceView {
	t.Helper()
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances", adminToken,
		contracts.VMwareInstanceRequest{
			Name: name, URL: url, Username: "bdr-backup@vsphere.local",
			Password: "vSphere-Secret-1", VerifyTLS: true, AgentID: agentID,
		})
	if status != http.StatusCreated {
		t.Fatalf("crear instancia %s: %d %s", name, status, body)
	}
	var out contracts.VMwareInstanceView
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("respuesta de creación: %v", err)
	}
	return out
}

func TestVMwareInstancesCRUD(t *testing.T) {
	ts, _ := newVMwareTestAPI(t)

	// URL no HTTPS fuera de loopback → 400.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances", adminToken,
		contracts.VMwareInstanceRequest{Name: "vc", URL: "http://vcenter.example.local/sdk",
			Username: "u", Password: "p"})
	if status != http.StatusBadRequest {
		t.Fatalf("url http no loopback: %d %s", status, body)
	}

	// Loopback (tests) se permite; creación → 201.
	inst := createVMwareInstance(t, ts, "vc-lab", "http://127.0.0.1:8989/sdk", "")

	// El listado no incluye la contraseña.
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/vmware/instances", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("listar: %d", status)
	}
	if stringContains(string(body), "vSphere-Secret-1") {
		t.Fatalf("el listado expone la contraseña: %s", body)
	}
	var list contracts.VMwareInstanceList
	_ = json.Unmarshal(body, &list)
	if len(list.Items) != 1 || list.Items[0].ID != inst.ID || list.Items[0].LastCheck != "sin verificar" {
		t.Fatalf("listado inesperado: %+v", list.Items)
	}

	// PATCH: cambiar nombre y TLS.
	status, body = doJSON(t, http.MethodPatch, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID, adminToken,
		contracts.VMwareInstanceUpdate{Name: strPtr("vc-lab-2"), VerifyTLS: boolPtr(false)})
	if status != http.StatusOK {
		t.Fatalf("patch: %d %s", status, body)
	}
	var updated contracts.VMwareInstanceView
	_ = json.Unmarshal(body, &updated)
	if updated.Name != "vc-lab-2" || updated.VerifyTLS {
		t.Fatalf("patch no aplicado: %+v", updated)
	}

	// Borrado y 404 posterior.
	status, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID, adminToken, nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete: %d", status)
	}
	status, _ = doJSON(t, http.MethodPatch, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID, adminToken,
		contracts.VMwareInstanceUpdate{Name: strPtr("x")})
	if status != http.StatusNotFound {
		t.Fatalf("patch tras delete: esperaba 404, got %d", status)
	}
}

func stringContains(hay, needle string) bool {
	return strings.Contains(hay, needle)
}

// TestVMwareTestJobFlow recorre el ciclo completo de VMWARE_TEST: disparo
// desde el panel, leasing por el agente, entrega de credenciales vinculada
// al job y actualización del estado de la instancia al completar.
func TestVMwareTestJobFlow(t *testing.T) {
	ts, st := newVMwareTestAPI(t)

	const (
		agentID = "ag-vmw"
		apiKey  = "vmw-agent-key-1"
	)
	seedAgentKey(t, st, agentID, apiKey, []string{contracts.CapabilityVMware})
	inst := createVMwareInstance(t, ts, "esxi-lab", "http://127.0.0.1:8990/sdk", agentID)

	// Disparo de la prueba de conexión.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/test", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("test: %d %s", status, body)
	}
	var resp contracts.BackupResponse
	_ = json.Unmarshal(body, &resp)
	if resp.JobID == "" {
		t.Fatalf("sin job id: %s", body)
	}

	// El agente alquila el job.
	lease := leaseJobAsAgent(t, ts, apiKey)
	if lease == nil || lease.ID != resp.JobID || lease.Type != contracts.JobTypeVMwareTest {
		t.Fatalf("leasing inesperado: %+v", lease)
	}

	// Entrega de credenciales: vinculada al job, con la contraseña.
	status, body = doJSON(t, http.MethodGet,
		ts.URL+"/api/v1/agent/jobs/"+resp.JobID+"/vmware-credentials?role=source", apiKey, nil)
	if status != http.StatusOK {
		t.Fatalf("credenciales: %d %s", status, body)
	}
	var creds contracts.VMwareCredentials
	if err := json.Unmarshal(body, &creds); err != nil {
		t.Fatalf("credenciales no interpretables: %v", err)
	}
	if creds.InstanceID != inst.ID || creds.URL != inst.URL || creds.Username != "bdr-backup@vsphere.local" || creds.Password != "vSphere-Secret-1" {
		t.Fatalf("credenciales incompletas o erróneas: %+v", creds)
	}

	// Sin API key válida → no hay credenciales.
	status, _ = doJSON(t, http.MethodGet,
		ts.URL+"/api/v1/agent/jobs/"+resp.JobID+"/vmware-credentials", "otra-key", nil)
	if status != http.StatusNotFound && status != http.StatusUnauthorized && status != http.StatusForbidden {
		t.Fatalf("credenciales con key ajena: esperaba 401/403/404, got %d", status)
	}

	// El rol target no aplica a VMWARE_TEST.
	status, _ = doJSON(t, http.MethodGet,
		ts.URL+"/api/v1/agent/jobs/"+resp.JobID+"/vmware-credentials?role=target", apiKey, nil)
	if status != http.StatusForbidden {
		t.Fatalf("rol target en test: esperaba 403, got %d", status)
	}

	// El agente completa el job con éxito → la instancia queda verificada.
	completeJobAsAgent(t, ts, apiKey, resp.JobID, store.JobSucceeded, contracts.VMwareTestJobResult{
		Type: contracts.VMwareTypeESXi, Name: "VMware ESXi", Version: "8.0.3", APIVersion: "8.3",
	})
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/vmware/instances", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("listar tras test: %d %s", status, body)
	}
	var list contracts.VMwareInstanceList
	_ = json.Unmarshal(body, &list)
	var inst2 contracts.VMwareInstanceView
	for _, v := range list.Items {
		if v.ID == inst.ID {
			inst2 = v
		}
	}
	if inst2.LastCheck != "ok" || inst2.LastType != contracts.VMwareTypeESXi || inst2.LastVersion == "" {
		t.Fatalf("resultado del test no aplicado: %+v", inst2)
	}
	if inst2.Type != contracts.VMwareTypeESXi {
		t.Fatalf("tipo no deducido del test: %+v", inst2)
	}

	// Tras completar el job las credenciales ya no se entregan (409).
	status, _ = doJSON(t, http.MethodGet,
		ts.URL+"/api/v1/agent/jobs/"+resp.JobID+"/vmware-credentials", apiKey, nil)
	if status != http.StatusConflict {
		t.Fatalf("credenciales tras completar: esperaba 409, got %d", status)
	}
}

// TestVMwareCapabilityGate: el disparo rechaza agentes sin capacidad (400)
// y, si el agente pierde la capacidad con un job ya creado, el leasing
// consume el job y lo marca fallido con E_AGENT_CAPABILITY.
func TestVMwareCapabilityGate(t *testing.T) {
	ts, st := newVMwareTestAPI(t)

	const agentID = "ag-old"
	const apiKey = "old-agent-key"
	seedAgentKey(t, st, agentID, apiKey, []string{contracts.CapabilityVMware})
	inst := createVMwareInstance(t, ts, "esxi-lab", "http://127.0.0.1:8991/sdk", agentID)

	// Disparo con capacidad anunciada → 202.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/test", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("test con capacidad: %d %s", status, body)
	}
	var resp contracts.BackupResponse
	_ = json.Unmarshal(body, &resp)

	// El agente deja de anunciar la capacidad (p. ej. versión anterior tras
	// reinstalar). El heartbeat no borra capacidades una vez anunciadas, así
	// que el caso real es un servidor actualizado con job pendiente y un
	// agente que nunca las anunció: simulamos quitándolas del store.
	if err := st.Update(t.Context(), func(s *store.State) error {
		if a := s.Agents[agentID]; a != nil {
			a.Capabilities = nil
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// El agente sin capacidad obtiene 204 (el job se consume y falla).
	lease := leaseJobAsAgent(t, ts, apiKey)
	if lease != nil {
		t.Fatalf("el job se asignó a un agente sin capacidad: %+v", lease)
	}
	// Comprobar el estado del job en el listado admin (JobView plano).
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/jobs/"+resp.JobID, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("consultar job: %d %s", status, body)
	}
	var jv contracts.JobView
	_ = json.Unmarshal(body, &jv)
	if jv.State != store.JobFailed || jv.ErrorCode != "E_AGENT_CAPABILITY" {
		t.Fatalf("job sin gating de capacidad: %+v", jv)
	}
}

// TestVMwareTestWithoutCapability: disparar el test contra un agente que no
// anuncia vmware:v1 falla en el punto de creación con un mensaje claro.
func TestVMwareTestWithoutCapability(t *testing.T) {
	ts, st := newVMwareTestAPI(t)
	seedAgentKey(t, st, "ag-nocaps", "nocaps-key", nil)
	inst := createVMwareInstance(t, ts, "esxi-lab", "http://127.0.0.1:8993/sdk", "ag-nocaps")
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/test", adminToken, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("test sin capacidad: esperaba 400, got %d %s", status, body)
	}
}

// TestVMwareTestWithoutAgent: instancia sin agente vinculado → 400 claro.
func TestVMwareTestWithoutAgent(t *testing.T) {
	ts, _ := newVMwareTestAPI(t)
	inst := createVMwareInstance(t, ts, "esxi-solo", "http://127.0.0.1:8992/sdk", "")
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/test", adminToken, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("test sin agente: esperaba 400, got %d %s", status, body)
	}
}

// TestVMwareInventoryCycle: disparo de inventario, leasing, completado con
// resultado gzip+base64 y lectura del inventario cacheado.
func TestVMwareInventoryCycle(t *testing.T) {
	ts, st := newVMwareTestAPI(t)

	const agentID = "ag-vmw-inv"
	const apiKey = "vmw-agent-inv-key"
	seedAgentKey(t, st, agentID, apiKey, []string{contracts.CapabilityVMware})
	inst := createVMwareInstance(t, ts, "vc-inv", "http://127.0.0.1:8994/sdk", agentID)

	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/inventory", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("inventory: %d %s", status, body)
	}
	var resp contracts.BackupResponse
	_ = json.Unmarshal(body, &resp)

	lease := leaseJobAsAgent(t, ts, apiKey)
	if lease == nil || lease.Type != contracts.JobTypeVMwareInventory {
		t.Fatalf("leasing inesperado: %+v", lease)
	}

	// Sin inventario aún → 404.
	status, _ = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/inventory", adminToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("inventario sin caché: esperaba 404, got %d", status)
	}

	// El agente completa con un inventario válido (gzip+base64).
	inv := contracts.VMwareInventory{
		InstanceID: inst.ID, Type: contracts.VMwareTypeVCenter,
		ProductName: "VMware vCenter Server", Version: "8.0.3",
		CollectedAt: time.Now().UTC(),
		Datacenters: []contracts.VMwareDatacenter{{MoRefID: "datacenter-1", Name: "DC0"}},
		Hosts:       []contracts.VMwareHost{{MoRefID: "host-1", Name: "esxi01", DatacenterID: "datacenter-1"}},
		VMs: []contracts.VMwareVM{{
			MoRefID: "vm-1", Name: "srv-dc01", BiosUUID: "u-1", InstanceUUID: "iu-1",
			HostID: "host-1", HostName: "esxi01", DatacenterID: "datacenter-1",
			NumCPU: 4, MemoryMB: 8192, Firmware: "efi",
		}},
		Datastores: []contracts.VMwareDatastore{{MoRefID: "ds-1", Name: "vsanDatastore", Type: "vSAN"}},
	}
	raw, _ := json.Marshal(inv)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	result := contracts.VMwareInventoryJobResult{InstanceID: inst.ID, Type: inv.Type, CollectedAt: inv.CollectedAt}
	result.Counts.Datacenters = 1
	result.Counts.Hosts = 1
	result.Counts.VMs = 1
	result.Counts.Datastores = 1
	result.InventoryGzipB64 = base64.StdEncoding.EncodeToString(buf.Bytes())
	completeJobAsAgent(t, ts, apiKey, resp.JobID, store.JobSucceeded, result)

	// El inventario cacheado es legible desde el panel.
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/vmware/instances/"+inst.ID+"/inventory", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("inventario cacheado: %d %s", status, body)
	}
	var snap struct {
		InstanceID  string          `json:"InstanceID"`
		CollectedAt time.Time       `json:"CollectedAt"`
		Data        json.RawMessage `json:"Data"`
	}
	if err := json.Unmarshal(body, &snap); err != nil {
		t.Fatalf("snapshot no interpretable: %v", err)
	}
	if snap.InstanceID != inst.ID || len(snap.Data) == 0 {
		t.Fatalf("snapshot incompleto: %+v", snap)
	}
	var cached contracts.VMwareInventory
	if err := json.Unmarshal(snap.Data, &cached); err != nil {
		t.Fatalf("inventario cacheado corrupto: %v", err)
	}
	if cached.Type != contracts.VMwareTypeVCenter || len(cached.VMs) != 1 || cached.VMs[0].Name != "srv-dc01" {
		t.Fatalf("inventario cacheado incorrecto: %+v", cached)
	}
}

// leaseJobAsAgent pide un job como agente (Bearer API key). nil si 204.
func leaseJobAsAgent(t *testing.T, ts *httptest.Server, apiKey string) *contracts.JobView {
	t.Helper()
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/jobs/lease", apiKey,
		map[string]int{"wait_seconds": 0})
	if status == http.StatusNoContent {
		return nil
	}
	if status != http.StatusOK {
		t.Fatalf("lease: %d %s", status, body)
	}
	var out contracts.JobLeaseResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("lease no interpretable: %v", err)
	}
	return out.Job
}

// completeJobAsAgent marca un job como terminado por el agente.
func completeJobAsAgent(t *testing.T, ts *httptest.Server, apiKey, jobID, state string, result any) {
	t.Helper()
	raw, _ := json.Marshal(result)
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/jobs/"+jobID+"/complete", apiKey,
		contracts.JobCompleteRequest{
			State:  state,
			Result: json.RawMessage(raw),
		})
	if status != http.StatusNoContent {
		t.Fatalf("complete: %d %s", status, body)
	}
}
