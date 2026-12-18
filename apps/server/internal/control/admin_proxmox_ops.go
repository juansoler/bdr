// Orquestador de operaciones multi-máquina Proxmox VE (PVEBundle y PVEOperation):
//   - Backup completo o selectivo de un nodo PVE (config del host + selección de VMs/LXCs)
//   - Restauración de un PVEBundle en el mismo PVE o en un PVE nuevo vacío
//   - Migración directa PVE origen → PVE destino nuevo vacío (host config + VMs/LXCs)
//   - Inventario de puentes de red (/network) para remapeo de bridges
package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

type pveGuestDescriptor struct {
	VMID           int
	Name           string
	Type           string // "qemu" | "lxc"
	Node           string
	SourceStorages []string
	SourceBridges  []string
}

// handleProxmoxNetwork devuelve los puentes de red (vmbr*) del nodo PVE.
// GET /api/v1/admin/proxmox/instances/{id}/network[?node=pve]
func (s *Server) handleProxmoxNetwork(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	var p *store.PVEInstance
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if x := st.PVE[id]; x != nil {
			cp := *x
			p = &cp
		}
		return nil
	})
	if p == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia de Proxmox no encontrada")
		return
	}
	node := strings.TrimSpace(r.URL.Query().Get("node"))
	if node == "" {
		n, err := s.pveDefaultNode(r.Context(), p)
		if err != nil {
			s.problem(w, r, http.StatusBadGateway, "E_PVE_UNREACHABLE", err.Error())
			return
		}
		node = n
	}
	body, status, err := s.pveClient(r.Context(), p, "/api2/json/nodes/"+url.PathEscape(node)+"/network?type=bridge")
	if err != nil || status != 200 {
		s.problem(w, r, http.StatusBadGateway, "E_PVE_UNREACHABLE", fmt.Sprintf("No se pudo consultar la red de Proxmox (HTTP %d)", status))
		return
	}
	var parsed struct {
		Data []struct {
			Iface       string `json:"iface"`
			CIDR        string `json:"cidr"`
			BridgePorts string `json:"bridge_ports"`
			Active      int    `json:"active"`
			Comments    string `json:"comments"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]contracts.PVENetworkBridge, 0, len(parsed.Data))
	for _, b := range parsed.Data {
		items = append(items, contracts.PVENetworkBridge{
			Name:     b.Iface,
			CIDR:     b.CIDR,
			Ports:    b.BridgePorts,
			Active:   b.Active == 1,
			Comments: strings.TrimSpace(b.Comments),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"node": node, "items": items})
}

func (s *Server) pveDefaultNode(ctx context.Context, p *store.PVEInstance) (string, error) {
	body, status, err := s.pveClient(ctx, p, "/api2/json/nodes")
	if err != nil || status != 200 {
		return "", fmt.Errorf("no se pudieron listar los nodos de Proxmox (HTTP %d)", status)
	}
	var nodes struct {
		Data []struct {
			Node string `json:"node"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &nodes) != nil || len(nodes.Data) == 0 {
		return "", fmt.Errorf("sin nodos en Proxmox")
	}
	return nodes.Data[0].Node, nil
}

// pveResolveSelectedGuests consulta el inventario de Proxmox (fuera de Store.Update)
// y resuelve la lista ordenada de VMs/LXCs seleccionadas junto con sus storages/bridges.
func (s *Server) pveResolveSelectedGuests(ctx context.Context, p *store.PVEInstance, all bool, vmids []int) ([]pveGuestDescriptor, string, error) {
	body, status, err := s.pveClient(ctx, p, "/api2/json/cluster/resources?type=vm")
	if err != nil || status != 200 {
		return nil, "", fmt.Errorf("no se pudo consultar el inventario de Proxmox (HTTP %d)", status)
	}
	var parsed struct {
		Data []struct {
			VMID     int    `json:"vmid"`
			Name     string `json:"name"`
			Node     string `json:"node"`
			Type     string `json:"type"`
			Template int    `json:"template"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, "", fmt.Errorf("inventario de Proxmox ilegible")
	}

	want := map[int]bool{}
	for _, id := range vmids {
		if id > 0 {
			want[id] = true
		}
	}
	if !all && len(want) == 0 {
		node, _ := s.pveDefaultNode(ctx, p)
		return nil, node, nil
	}

	byVMID := make(map[int]pveGuestDescriptor, len(parsed.Data))
	defaultNode := ""
	for _, v := range parsed.Data {
		if defaultNode == "" && v.Node != "" {
			defaultNode = v.Node
		}
		if v.Type != "qemu" && v.Type != "lxc" {
			continue
		}
		if all && v.Template == 1 {
			continue
		}
		if all || want[v.VMID] {
			g := pveGuestDescriptor{
				VMID: v.VMID,
				Name: v.Name,
				Type: v.Type,
				Node: v.Node,
			}
			g.SourceStorages, g.SourceBridges = s.pveFetchGuestTopology(ctx, p, v.Node, v.Type, v.VMID)
			byVMID[v.VMID] = g
		}
	}
	if !all {
		for id := range want {
			if _, ok := byVMID[id]; !ok {
				return nil, "", fmt.Errorf("el guest VMID %d no existe en la instancia %s", id, p.Name)
			}
		}
	}
	out := make([]pveGuestDescriptor, 0, len(byVMID))
	for _, g := range byVMID {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VMID < out[j].VMID })
	if defaultNode == "" {
		defaultNode, _ = s.pveDefaultNode(ctx, p)
	}
	return out, defaultNode, nil
}

func (s *Server) pveFetchGuestTopology(ctx context.Context, p *store.PVEInstance, node, guestType string, vmid int) (storages, bridges []string) {
	if node == "" {
		return nil, nil
	}
	path := fmt.Sprintf("/api2/json/nodes/%s/%s/%d/config", url.PathEscape(node), guestType, vmid)
	body, status, err := s.pveClient(ctx, p, path)
	if err != nil || status != 200 {
		return nil, nil
	}
	var parsed struct {
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return nil, nil
	}
	stSeen := map[string]bool{}
	brSeen := map[string]bool{}
	for k, rawVal := range parsed.Data {
		val, ok := rawVal.(string)
		if !ok {
			continue
		}
		if k == "rootfs" || strings.HasPrefix(k, "mp") ||
			strings.HasPrefix(k, "scsi") || strings.HasPrefix(k, "virtio") ||
			strings.HasPrefix(k, "sata") || strings.HasPrefix(k, "ide") ||
			strings.HasPrefix(k, "efidisk") || strings.HasPrefix(k, "tpmstate") {
			if strings.Contains(val, "media=cdrom") || strings.HasPrefix(val, "none") {
				continue
			}
			first := strings.Split(val, ",")[0]
			if stName, _, hasColon := strings.Cut(first, ":"); hasColon && stName != "" && !stSeen[stName] {
				stSeen[stName] = true
				storages = append(storages, stName)
			}
		}
		if strings.HasPrefix(k, "net") {
			for _, part := range strings.Split(val, ",") {
				if br, ok := strings.CutPrefix(strings.TrimSpace(part), "bridge="); ok && br != "" && !brSeen[br] {
					brSeen[br] = true
					bridges = append(bridges, br)
				}
			}
		}
	}
	sort.Strings(storages)
	sort.Strings(bridges)
	return storages, bridges
}

// handleProxmoxBackupBundle inicia un backup completo o selectivo de un nodo PVE.
// POST /api/v1/admin/proxmox/instances/{id}/backup-bundle
func (s *Server) handleProxmoxBackupBundle(w http.ResponseWriter, r *http.Request, instanceID string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.PVEBackupBundleRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if strings.TrimSpace(req.StorageTargetID) == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "storage_target_id es obligatorio")
		return
	}
	if req.ConsistencyMode != "" && req.ConsistencyMode != "snapshot" && req.ConsistencyMode != "shutdown" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "consistency_mode inválido: usa snapshot o shutdown")
		return
	}
	if !req.IncludeHostConfig && !req.AllGuests && len(req.VMIDs) == 0 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "selecciona la configuración del host o al menos una máquina")
		return
	}

	var srcPVE *store.PVEInstance
	err := s.Store.View(r.Context(), func(st *store.State) error {
		p, agent, err := s.pveInstanceAgent(st, instanceID)
		if err != nil {
			return err
		}
		if req.IncludeHostConfig && !contracts.HasCapability(agent.Capabilities, contracts.CapabilityPVEHostConfig) {
			return fmt.Errorf("el agente (%s) es antiguo y no soporta backup de configuración del host PVE", agent.Hostname)
		}
		tg := st.Storage[req.StorageTargetID]
		if tg == nil || !tg.Enabled {
			return fmt.Errorf("el destino de almacenamiento no existe o está deshabilitado")
		}
		cp := *p
		srcPVE = &cp
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}

	guests, defaultNode, gerr := s.pveResolveSelectedGuests(r.Context(), srcPVE, req.AllGuests, req.VMIDs)
	if gerr != nil {
		s.problem(w, r, http.StatusBadGateway, "E_PVE_UNREACHABLE", gerr.Error())
		return
	}
	if !req.IncludeHostConfig && len(guests) == 0 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "no se encontraron máquinas para respaldar")
		return
	}

	continueOnErr := req.ContinueOnError == nil || *req.ContinueOnError
	var opID string
	var bundleID string
	var opView contracts.PVEOperationView
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		p, _, err := s.pveInstanceAgent(st, instanceID)
		if err != nil {
			return err
		}
		now := s.Now().UTC()
		bundleID, _ = newID()
		opID, _ = newID()

		bGuests := make([]store.PVEBundleGuest, 0, len(guests))
		steps := make([]store.PVEOperationStep, 0, len(guests)+1)
		if req.IncludeHostConfig {
			sid, _ := newID()
			steps = append(steps, store.PVEOperationStep{
				ID: sid, Kind: "host_config", Name: defaultNode, State: store.JobPending,
			})
		}
		for _, g := range guests {
			sid, _ := newID()
			bGuests = append(bGuests, store.PVEBundleGuest{
				VMID: g.VMID, Name: g.Name, Type: g.Type, Node: g.Node,
				Status: "pending", SourceStorages: g.SourceStorages, SourceBridges: g.SourceBridges,
			})
			steps = append(steps, store.PVEOperationStep{
				ID: sid, Kind: g.Type, VMID: g.VMID, Name: g.Name, State: store.JobPending,
			})
		}

		st.PVEBundles[bundleID] = &store.PVEBundle{
			ID: bundleID, InstanceID: p.ID, InstanceName: p.Name, Node: defaultNode,
			StorageTargetID: req.StorageTargetID, OperationID: opID, Status: "running",
			Guests: bGuests, CreatedAt: now, CreatedBy: a.auditName(),
		}
		optsRaw, _ := json.Marshal(req)
		op := &store.PVEOperation{
			ID: opID, Kind: "backup_bundle", SourceInstanceID: p.ID,
			StorageTargetID: req.StorageTargetID, BundleID: bundleID,
			State: "pending", ContinueOnError: continueOnErr, Options: optsRaw,
			Steps: steps, CreatedAt: now, UpdatedAt: now, CreatedBy: a.auditName(),
		}
		st.PVEOperations[opID] = op
		opView = pveOperationView(op)
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}

	s.advancePVEOperation(r.Context(), opID)
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if op := st.PVEOperations[opID]; op != nil {
			opView = pveOperationView(op)
		}
		return nil
	})
	s.audit(r, a, "proxmox.bundle.backup", "proxmox_instance", instanceID, "ok",
		map[string]string{"bundle": bundleID, "operation": opID, "steps": strconv.Itoa(len(opView.Steps))})
	writeJSON(w, http.StatusAccepted, opView)
}

// handleProxmoxInstanceBundles lista los bundles de una instancia PVE.
func (s *Server) handleProxmoxInstanceBundles(w http.ResponseWriter, r *http.Request, instanceID string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if _, _, ok := s.authorize(w, r, "read"); !ok {
		return
	}
	s.listPVEBundles(w, r, instanceID)
}

func (s *Server) handleProxmoxBundles(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/proxmox/bundles"), "/")
	if rest == "" {
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		if _, _, ok := s.authorize(w, r, "read"); !ok {
			return
		}
		s.listPVEBundles(w, r, strings.TrimSpace(r.URL.Query().Get("instance_id")))
		return
	}
	parts := strings.Split(rest, "/")
	bundleID := parts[0]
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		if _, _, ok := s.authorize(w, r, "read"); !ok {
			return
		}
		var view *contracts.PVEBundleView
		_ = s.Store.View(r.Context(), func(st *store.State) error {
			if b := st.PVEBundles[bundleID]; b != nil {
				v := pveBundleView(b)
				view = &v
			}
			return nil
		})
		if view == nil {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Bundle no encontrado")
			return
		}
		writeJSON(w, http.StatusOK, view)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		s.deletePVEBundle(w, r, bundleID)
	case len(parts) == 2 && parts[1] == "restore" && r.Method == http.MethodPost:
		s.restorePVEBundle(w, r, bundleID)
	default:
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
	}
}

func (s *Server) listPVEBundles(w http.ResponseWriter, r *http.Request, instanceID string) {
	items := []contracts.PVEBundleView{}
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		for _, b := range st.PVEBundles {
			if instanceID != "" && b.InstanceID != instanceID {
				continue
			}
			items = append(items, pveBundleView(b))
		}
		return nil
	})
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	writeJSON(w, http.StatusOK, contracts.PVEBundleList{Items: items})
}

func (s *Server) deletePVEBundle(w http.ResponseWriter, r *http.Request, bundleID string) {
	r, a, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		if st.PVEBundles[bundleID] == nil {
			return store.ErrNotFound
		}
		delete(st.PVEBundles, bundleID)
		return nil
	})
	if err == store.ErrNotFound {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Bundle no encontrado")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.audit(r, a, "proxmox.bundle.deleted", "pve_bundle", bundleID, "ok", nil)
	w.WriteHeader(http.StatusNoContent)
}

// restorePVEBundle lanza una PVEOperation para restaurar un PVEBundle en el
// mismo PVE o en un PVE nuevo vacío.
// POST /api/v1/admin/proxmox/bundles/{bundle_id}/restore
func (s *Server) restorePVEBundle(w http.ResponseWriter, r *http.Request, bundleID string) {
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.PVERestoreBundleRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if strings.TrimSpace(req.TargetInstanceID) == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_instance_id es obligatorio")
		return
	}
	if req.VMIDPolicy != "" && req.VMIDPolicy != "preserve_or_auto" && req.VMIDPolicy != "preserve_or_fail" && req.VMIDPolicy != "auto" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "vmid_policy inválido")
		return
	}
	continueOnErr := req.ContinueOnError == nil || *req.ContinueOnError

	var opID string
	var opView contracts.PVEOperationView
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		b := st.PVEBundles[bundleID]
		if b == nil {
			return store.ErrNotFound
		}
		_, dstAgent, err := s.pveInstanceAgent(st, req.TargetInstanceID)
		if err != nil {
			return err
		}
		if req.RestoreHostConfig && b.HostRestorePointID != "" {
			if !contracts.HasCapability(dstAgent.Capabilities, contracts.CapabilityPVEHostConfig) {
				return fmt.Errorf("el agente destino (%s) es antiguo y no soporta restaurar configuración del host PVE", dstAgent.Hostname)
			}
		}

		want := map[int]bool{}
		for _, id := range req.VMIDs {
			if id > 0 {
				want[id] = true
			}
		}
		var steps []store.PVEOperationStep
		if req.RestoreHostConfig && b.HostRestorePointID != "" {
			sid, _ := newID()
			steps = append(steps, store.PVEOperationStep{
				ID: sid, Kind: "host_config", Name: b.Node, RestorePointID: b.HostRestorePointID, State: store.JobPending,
			})
		}
		for _, g := range b.Guests {
			if g.RestorePointID == "" {
				continue
			}
			if !req.AllGuests && !want[g.VMID] {
				continue
			}
			sid, _ := newID()
			steps = append(steps, store.PVEOperationStep{
				ID: sid, Kind: g.Type, VMID: g.VMID, Name: g.Name, RestorePointID: g.RestorePointID, State: store.JobPending,
			})
		}
		if len(steps) == 0 {
			return fmt.Errorf("el bundle no tiene elementos válidos seleccionados para restaurar")
		}
		if !req.AllGuests && len(want) > 0 {
			// Verificar que todos los VMIDs pedidos tienen punto en el bundle
			has := map[int]bool{}
			for _, stp := range steps {
				if stp.VMID > 0 {
					has[stp.VMID] = true
				}
			}
			for id := range want {
				if !has[id] {
					return fmt.Errorf("la máquina %d no tiene copia disponible en este bundle", id)
				}
			}
		}

		now := s.Now().UTC()
		opID, _ = newID()
		optsRaw, _ := json.Marshal(req)
		op := &store.PVEOperation{
			ID: opID, Kind: "restore_bundle", SourceInstanceID: b.InstanceID,
			TargetInstanceID: req.TargetInstanceID, StorageTargetID: b.StorageTargetID,
			BundleID: b.ID, State: "pending", ContinueOnError: continueOnErr,
			Options: optsRaw, Steps: steps, CreatedAt: now, UpdatedAt: now, CreatedBy: a.auditName(),
		}
		st.PVEOperations[opID] = op
		opView = pveOperationView(op)
		return nil
	})
	if err == store.ErrNotFound {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Bundle no encontrado")
		return
	}
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}

	s.advancePVEOperation(r.Context(), opID)
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if op := st.PVEOperations[opID]; op != nil {
			opView = pveOperationView(op)
		}
		return nil
	})
	s.audit(r, a, "proxmox.bundle.restore", "pve_bundle", bundleID, "ok",
		map[string]string{"target": req.TargetInstanceID, "operation": opID})
	writeJSON(w, http.StatusAccepted, opView)
}

// handleProxmoxMigrateHost inicia una migración directa PVE origen → PVE destino
// (configuración del host + selección de VMs/LXCs).
// POST /api/v1/admin/proxmox/instances/{id}/migrate
func (s *Server) handleProxmoxMigrateHost(w http.ResponseWriter, r *http.Request, instanceID string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	var req contracts.PVEMigrateHostRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	req.TargetInstanceID = strings.TrimSpace(req.TargetInstanceID)
	req.TargetStorage = strings.TrimSpace(req.TargetStorage)
	req.ConsistencyMode = strings.ToLower(strings.TrimSpace(req.ConsistencyMode))
	if req.ConsistencyMode == "" {
		req.ConsistencyMode = "shutdown"
	}
	if req.ConsistencyMode != "shutdown" && req.ConsistencyMode != "snapshot" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "consistency_mode inválido: usa shutdown o snapshot")
		return
	}
	if req.TargetInstanceID == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_instance_id es obligatorio")
		return
	}
	if !req.IncludeHostConfig && !req.AllGuests && len(req.VMIDs) == 0 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "selecciona la configuración del host o al menos una máquina")
		return
	}

	var srcPVE *store.PVEInstance
	err := s.Store.View(r.Context(), func(st *store.State) error {
		p, srcAgent, err := s.pveInstanceAgent(st, instanceID)
		if err != nil {
			return err
		}
		_, dstAgent, err := s.pveInstanceAgent(st, req.TargetInstanceID)
		if err != nil {
			return err
		}
		now := s.Now().UTC()
		if _, _, cerr := s.checkAgentReadyForMigration(st, srcAgent, "origen", now); cerr != nil {
			return cerr
		}
		sameAgent := srcAgent.ID == dstAgent.ID
		if sameAgent && !contracts.HasCapability(srcAgent.Capabilities, contracts.CapabilityMigrateLocal) {
			return fmt.Errorf("origen y destino comparten agente (%s); actualízalo para migración local", srcAgent.Hostname)
		}
		if !sameAgent {
			if _, _, cerr := s.checkAgentReadyForMigration(st, dstAgent, "destino", now); cerr != nil {
				return cerr
			}
		}
		if req.IncludeHostConfig {
			if !contracts.HasCapability(srcAgent.Capabilities, contracts.CapabilityPVEHostConfig) ||
				!contracts.HasCapability(dstAgent.Capabilities, contracts.CapabilityPVEHostConfig) {
				return fmt.Errorf("origen y destino deben soportar pve:host-config:v1")
			}
		}
		cp := *p
		srcPVE = &cp
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}

	guests, defaultNode, gerr := s.pveResolveSelectedGuests(r.Context(), srcPVE, req.AllGuests, req.VMIDs)
	if gerr != nil {
		s.problem(w, r, http.StatusBadGateway, "E_PVE_UNREACHABLE", gerr.Error())
		return
	}
	if len(guests) > 0 && req.TargetStorage == "" && len(req.StorageMap) == 0 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_storage es obligatorio cuando se migran máquinas")
		return
	}
	if !req.IncludeHostConfig && len(guests) == 0 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "no hay elementos seleccionados para migrar")
		return
	}

	continueOnErr := req.ContinueOnError == nil || *req.ContinueOnError
	var opID string
	var opView contracts.PVEOperationView
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		_, srcAgent, err := s.pveInstanceAgent(st, instanceID)
		if err != nil {
			return err
		}
		_, dstAgent, err := s.pveInstanceAgent(st, req.TargetInstanceID)
		if err != nil {
			return err
		}
		hasQEMU, hasLXC := false, false
		for _, g := range guests {
			if g.Type == "qemu" {
				hasQEMU = true
			} else if g.Type == "lxc" {
				hasLXC = true
			}
		}
		if hasQEMU && (!contracts.HasCapability(srcAgent.Capabilities, contracts.CapabilityMigratePVEPVE) ||
			!contracts.HasCapability(dstAgent.Capabilities, contracts.CapabilityMigratePVEPVE)) {
			return fmt.Errorf("ambos agentes deben soportar migración PVE→PVE de VMs QEMU")
		}
		if hasLXC && (!contracts.HasCapability(srcAgent.Capabilities, contracts.CapabilityMigrateLXCPVE) ||
			!contracts.HasCapability(dstAgent.Capabilities, contracts.CapabilityMigrateLXCPVE)) {
			return fmt.Errorf("ambos agentes deben soportar migración directa PVE→PVE de contenedores LXC")
		}

		steps := make([]store.PVEOperationStep, 0, len(guests)+1)
		if req.IncludeHostConfig {
			sid, _ := newID()
			steps = append(steps, store.PVEOperationStep{
				ID: sid, Kind: "host_config", Name: defaultNode, State: store.JobPending,
			})
		}
		for _, g := range guests {
			sid, _ := newID()
			steps = append(steps, store.PVEOperationStep{
				ID: sid, Kind: g.Type, VMID: g.VMID, Name: g.Name, State: store.JobPending,
			})
		}

		now := s.Now().UTC()
		opID, _ = newID()
		optsRaw, _ := json.Marshal(req)
		op := &store.PVEOperation{
			ID: opID, Kind: "migrate_pve", SourceInstanceID: instanceID,
			TargetInstanceID: req.TargetInstanceID, State: "pending",
			ContinueOnError: continueOnErr, Options: optsRaw,
			Steps: steps, CreatedAt: now, UpdatedAt: now, CreatedBy: a.auditName(),
		}
		st.PVEOperations[opID] = op
		opView = pveOperationView(op)
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}

	s.advancePVEOperation(r.Context(), opID)
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if op := st.PVEOperations[opID]; op != nil {
			opView = pveOperationView(op)
		}
		return nil
	})
	s.audit(r, a, "proxmox.host.migrate", "proxmox_instance", instanceID, "ok",
		map[string]string{"target": req.TargetInstanceID, "operation": opID})
	writeJSON(w, http.StatusAccepted, opView)
}

func (s *Server) handleProxmoxOperations(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/proxmox/operations"), "/")
	if rest == "" {
		if !allowMethod(w, r, http.MethodGet) {
			return
		}
		if _, _, ok := s.authorize(w, r, "read"); !ok {
			return
		}
		instFilter := strings.TrimSpace(r.URL.Query().Get("instance_id"))
		items := []contracts.PVEOperationView{}
		_ = s.Store.View(r.Context(), func(st *store.State) error {
			for _, op := range st.PVEOperations {
				if instFilter != "" && op.SourceInstanceID != instFilter && op.TargetInstanceID != instFilter {
					continue
				}
				items = append(items, pveOperationView(op))
			}
			return nil
		})
		sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
		writeJSON(w, http.StatusOK, contracts.PVEOperationList{Items: items})
		return
	}
	parts := strings.Split(rest, "/")
	opID := parts[0]
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		if _, _, ok := s.authorize(w, r, "read"); !ok {
			return
		}
		var view *contracts.PVEOperationView
		_ = s.Store.View(r.Context(), func(st *store.State) error {
			if op := st.PVEOperations[opID]; op != nil {
				v := pveOperationView(op)
				view = &v
			}
			return nil
		})
		if view == nil {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Operación PVE no encontrada")
			return
		}
		writeJSON(w, http.StatusOK, view)
	case len(parts) == 2 && parts[1] == "cancel" && r.Method == http.MethodPost:
		s.cancelPVEOperation(w, r, opID)
	case len(parts) == 2 && parts[1] == "retry-failed" && r.Method == http.MethodPost:
		s.retryFailedPVEOperation(w, r, opID)
	default:
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
	}
}

func (s *Server) cancelPVEOperation(w http.ResponseWriter, r *http.Request, opID string) {
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var toCancelRelay []string
	var view *contracts.PVEOperationView
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		op := st.PVEOperations[opID]
		if op == nil {
			return store.ErrNotFound
		}
		now := s.Now().UTC()
		for i := range op.Steps {
			stp := &op.Steps[i]
			switch stp.State {
			case store.JobPending:
				stp.State = store.JobCanceled
				stp.FinishedAt = &now
			case store.JobRunning:
				for _, jid := range []string{stp.JobID, stp.RecvJobID} {
					if jid == "" {
						continue
					}
					if j := st.Jobs[jid]; j != nil && !contracts.JobStateFinal(j.State) {
						if j.CancelRequestedAt == nil {
							j.CancelRequestedAt = &now
							st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: "cancel_requested", At: now})
						}
						if j.State == store.JobPending || (j.State == store.JobLeased && j.StartedAt == nil) {
							j.State = store.JobCanceled
							j.ErrorCode = "E_CANCELED"
							j.ErrorMessage = "cancelado por el operador"
							j.FinishedAt = &now
							j.UpdatedAt = now
							j.LeaseUntil = nil
						}
						toCancelRelay = append(toCancelRelay, jid)
					}
				}
				stp.State = store.JobCanceled
				stp.FinishedAt = &now
			}
		}
		op.State = store.JobCanceled
		op.UpdatedAt = now
		op.FinishedAt = &now
		v := pveOperationView(op)
		view = &v
		return nil
	})
	if err == store.ErrNotFound {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Operación PVE no encontrada")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, jid := range toCancelRelay {
		s.cancelMigratePeer(r.Context(), jid, "operación PVE cancelada")
	}
	s.audit(r, a, "proxmox.operation.canceled", "pve_operation", opID, "ok", nil)
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) retryFailedPVEOperation(w http.ResponseWriter, r *http.Request, opID string) {
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		op := st.PVEOperations[opID]
		if op == nil {
			return store.ErrNotFound
		}
		retried := 0
		for i := range op.Steps {
			stp := &op.Steps[i]
			if stp.State == store.JobFailed || stp.State == store.JobCanceled || stp.State == "skipped" {
				stp.State = store.JobPending
				stp.JobID = ""
				stp.RecvJobID = ""
				stp.SessionID = ""
				stp.Error = ""
				stp.StartedAt = nil
				stp.FinishedAt = nil
				retried++
			}
		}
		if retried == 0 {
			return fmt.Errorf("la operación no tiene pasos fallidos o cancelados para reintentar")
		}
		now := s.Now().UTC()
		op.State = store.JobRunning
		op.FinishedAt = nil
		op.UpdatedAt = now
		return nil
	})
	if err == store.ErrNotFound {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Operación PVE no encontrada")
		return
	}
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	s.advancePVEOperation(r.Context(), opID)
	var view contracts.PVEOperationView
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if op := st.PVEOperations[opID]; op != nil {
			view = pveOperationView(op)
		}
		return nil
	})
	s.audit(r, a, "proxmox.operation.retried", "pve_operation", opID, "ok", nil)
	writeJSON(w, http.StatusAccepted, view)
}

// onJobCompletedForPVEOperation actualiza el paso correspondiente cuando termina
// un job hijo y dispara el avance al siguiente paso de la operación.
func (s *Server) onJobCompletedForPVEOperation(ctx context.Context, finished *store.Job) {
	if finished == nil {
		return
	}
	var opIDs []string
	now := s.Now().UTC()
	_ = s.Store.Update(ctx, func(st *store.State) error {
		for id, op := range st.PVEOperations {
			if op.State != store.JobPending && op.State != store.JobRunning {
				continue
			}
			for i := range op.Steps {
				stp := &op.Steps[i]
				if stp.State != store.JobRunning {
					continue
				}
				if stp.JobID != finished.ID && stp.RecvJobID != finished.ID {
					continue
				}
				s.applyFinishedJobToStep(st, op, stp, finished, now)
				opIDs = append(opIDs, id)
				break
			}
		}
		return nil
	})
	for _, id := range opIDs {
		s.advancePVEOperation(ctx, id)
	}
}

func (s *Server) reconcilePVEOperations(ctx context.Context) {
	var toAdvance []string
	now := s.Now().UTC()
	_ = s.Store.Update(ctx, func(st *store.State) error {
		for id, op := range st.PVEOperations {
			if op.State != store.JobRunning && op.State != store.JobPending {
				continue
			}
			changed := false
			hasRunning := false
			for i := range op.Steps {
				stp := &op.Steps[i]
				if stp.State != store.JobRunning {
					continue
				}
				checkID := stp.RecvJobID
				if checkID == "" {
					checkID = stp.JobID
				}
				if j := st.Jobs[checkID]; j != nil && contracts.JobStateFinal(j.State) {
					s.applyFinishedJobToStep(st, op, stp, j, now)
					changed = true
				} else {
					hasRunning = true
				}
			}
			if changed || !hasRunning {
				toAdvance = append(toAdvance, id)
			}
		}
		return nil
	})
	for _, id := range toAdvance {
		s.advancePVEOperation(ctx, id)
	}
}

func (s *Server) applyFinishedJobToStep(st *store.State, op *store.PVEOperation, stp *store.PVEOperationStep, finished *store.Job, now time.Time) {
	// En migración directa remota (con Send + Recv), el paso termina cuando el receptor finaliza
	// o cuando cualquiera de los dos falla/cancela.
	if stp.RecvJobID != "" && finished.ID == stp.JobID && finished.State == store.JobSucceeded {
		// El emisor terminó; esperamos al receptor salvo que ya haya terminado también.
		if rj := st.Jobs[stp.RecvJobID]; rj == nil || !contracts.JobStateFinal(rj.State) {
			return
		} else {
			finished = rj
		}
	}

	if finished.State != store.JobSucceeded {
		stp.State = finished.State
		if stp.State == "" {
			stp.State = store.JobFailed
		}
		stp.Error = finished.ErrorMessage
		if stp.Error == "" {
			stp.Error = finished.ErrorCode
		}
		stp.FinishedAt = &now
		if op.BundleID != "" {
			if b := st.PVEBundles[op.BundleID]; b != nil {
				for gi := range b.Guests {
					if b.Guests[gi].VMID == stp.VMID && b.Guests[gi].Type == stp.Kind {
						b.Guests[gi].Status = "failed"
						b.Guests[gi].Error = stp.Error
					}
				}
			}
		}
		return
	}

	stp.State = store.JobSucceeded
	stp.FinishedAt = &now

	// Extraer TargetVMID si es restore o migración receptora
	var vmRes struct {
		TargetVMID int `json:"target_vmid"`
		VMID       int `json:"vmid"`
	}
	if len(finished.Result) > 0 && json.Unmarshal(finished.Result, &vmRes) == nil {
		if vmRes.TargetVMID > 0 {
			stp.TargetVMID = vmRes.TargetVMID
		} else if vmRes.VMID > 0 {
			stp.TargetVMID = vmRes.VMID
		}
	}

	// Si es backup_bundle, asociar el RestorePoint recién creado al paso y al PVEBundle
	if op.Kind == "backup_bundle" && op.BundleID != "" {
		var rpFound *store.RestorePoint
		for _, rp := range st.RestorePoints {
			if rp.JobID == finished.ID {
				rpFound = rp
				break
			}
		}
		if rpFound != nil {
			stp.RestorePointID = rpFound.ID
			if b := st.PVEBundles[op.BundleID]; b != nil {
				if stp.Kind == "host_config" {
					b.HostRestorePointID = rpFound.ID
					var hr contracts.PVEHostBackupResult
					if json.Unmarshal(finished.Result, &hr) == nil {
						b.PVEVersion = hr.PVEVersion
						b.SourceBridges = hr.Bridges
						b.SourceStorages = hr.Storages
					}
				} else {
					for gi := range b.Guests {
						if b.Guests[gi].VMID == stp.VMID && b.Guests[gi].Type == stp.Kind {
							b.Guests[gi].RestorePointID = rpFound.ID
							b.Guests[gi].SizeBytes = rpFound.SizeBytes
							b.Guests[gi].Status = "succeeded"
							b.TotalBytes += rpFound.SizeBytes
						}
					}
				}
			}
		}
	}
}

func pveOpStateFinal(state string) bool {
	return contracts.JobStateFinal(state) || state == "partial"
}

// advancePVEOperation encola el siguiente paso pendiente de una PVEOperation (o
// cierra la operación y su PVEBundle si todos los pasos terminaron).
func (s *Server) advancePVEOperation(ctx context.Context, opID string) {
	_ = s.Store.Update(ctx, func(st *store.State) error {
		op := st.PVEOperations[opID]
		if op == nil || pveOpStateFinal(op.State) {
			return nil
		}
		now := s.Now().UTC()

		// Si hay algún paso aún corriendo, esperar.
		for _, stp := range op.Steps {
			if stp.State == store.JobRunning {
				return nil
			}
		}

		// Si un paso falló y ContinueOnError == false (o falló host_config en restore/migrate),
		// cancelar los pasos pendientes.
		abortRemaining := false
		for _, stp := range op.Steps {
			if stp.State == store.JobFailed {
				if !op.ContinueOnError || (stp.Kind == "host_config" && op.Kind != "backup_bundle") {
					abortRemaining = true
					break
				}
			}
		}
		if abortRemaining {
			for i := range op.Steps {
				if op.Steps[i].State == store.JobPending {
					op.Steps[i].State = "skipped"
					op.Steps[i].Error = "omitido por fallo previo"
				}
			}
		}

		// Buscar siguiente paso pending.
		nextIdx := -1
		for i := range op.Steps {
			if op.Steps[i].State == store.JobPending {
				nextIdx = i
				break
			}
		}
		if nextIdx == -1 {
			// Operación terminada: calcular estado agregado.
			succeeded, failed, skipped := 0, 0, 0
			for _, stp := range op.Steps {
				switch stp.State {
				case store.JobSucceeded:
					succeeded++
				case store.JobFailed:
					failed++
				case "skipped", store.JobCanceled:
					skipped++
				}
			}
			switch {
			case failed == 0 && skipped == 0:
				op.State = store.JobSucceeded
			case succeeded > 0:
				op.State = "partial"
			default:
				op.State = store.JobFailed
			}
			op.UpdatedAt = now
			op.FinishedAt = &now
			if op.BundleID != "" {
				if b := st.PVEBundles[op.BundleID]; b != nil {
					switch op.State {
					case store.JobSucceeded:
						b.Status = "complete"
					case "partial":
						b.Status = "partial"
					default:
						b.Status = "failed"
					}
				}
			}
			return nil
		}

		op.State = store.JobRunning
		op.UpdatedAt = now
		stp := &op.Steps[nextIdx]
		if err := s.dispatchPVEOperationStepLocked(st, op, stp, now); err != nil {
			stp.State = store.JobFailed
			stp.Error = err.Error()
			stp.FinishedAt = &now
			// Avanzar recursivamente dentro de la misma actualización para no atascar la operación
			// (marcamos el siguiente o cerramos).
			op.UpdatedAt = now
		}
		return nil
	})

	// Si el dispatch falló síncronamente, avanzar al siguiente paso o cerrar.
	var needMore bool
	_ = s.Store.View(ctx, func(st *store.State) error {
		op := st.PVEOperations[opID]
		if op == nil || pveOpStateFinal(op.State) {
			return nil
		}
		hasRunning := false
		for _, stp := range op.Steps {
			if stp.State == store.JobRunning {
				hasRunning = true
				break
			}
		}
		needMore = !hasRunning
		return nil
	})
	if needMore {
		s.advancePVEOperation(ctx, opID)
	}
}

func (s *Server) dispatchPVEOperationStepLocked(st *store.State, op *store.PVEOperation, stp *store.PVEOperationStep, now time.Time) error {
	stp.StartedAt = &now
	switch op.Kind {
	case "backup_bundle":
		var req contracts.PVEBackupBundleRequest
		_ = json.Unmarshal(op.Options, &req)
		p, agent, err := s.pveInstanceAgent(st, op.SourceInstanceID)
		if err != nil {
			return err
		}
		tg := st.Storage[op.StorageTargetID]
		if tg == nil || !tg.Enabled {
			return fmt.Errorf("destino de almacenamiento no disponible")
		}
		var jobType string
		var payload []byte
		switch stp.Kind {
		case "host_config":
			jobType = contracts.JobTypeBackupPVEHost
			payload, _ = json.Marshal(contracts.BackupPVEHostJobPayload{
				InstanceID: p.ID, Node: stp.Name, StorageTargetID: tg.ID,
				RetentionDays: tg.RetentionDays, IncludeSecrets: req.IncludeSecrets,
			})
		case "qemu":
			jobType = contracts.JobTypeBackupVM
			payload, _ = json.Marshal(contracts.BackupVMJobPayload{
				InstanceID: p.ID, VMID: stp.VMID, Name: stp.Name,
				StorageTargetID: tg.ID, RetentionDays: tg.RetentionDays, ConsistencyMode: req.ConsistencyMode,
			})
		case "lxc":
			jobType = contracts.JobTypeBackupLXC
			payload, _ = json.Marshal(contracts.BackupLXCJobPayload{
				InstanceID: p.ID, VMID: stp.VMID, Name: stp.Name,
				StorageTargetID: tg.ID, RetentionDays: tg.RetentionDays,
			})
		default:
			return fmt.Errorf("tipo de paso desconocido: %s", stp.Kind)
		}
		jid, _ := newID()
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: jobType, State: store.JobPending, AgentID: agent.ID,
			Trigger: "manual", Payload: payload, MaxAttempts: 1, CreatedBy: op.CreatedBy,
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		stp.JobID = jid
		stp.State = store.JobRunning
		return nil

	case "restore_bundle":
		var req contracts.PVERestoreBundleRequest
		_ = json.Unmarshal(op.Options, &req)
		dstPVE, dstAgent, err := s.pveInstanceAgent(st, op.TargetInstanceID)
		if err != nil {
			return err
		}
		rp := st.RestorePoints[stp.RestorePointID]
		if rp == nil {
			return fmt.Errorf("punto de restauración %s no encontrado", stp.RestorePointID)
		}
		var jobType string
		var payload []byte
		switch stp.Kind {
		case "host_config":
			jobType = contracts.JobTypeRestorePVEHost
			payload, _ = json.Marshal(contracts.RestorePVEHostJobPayload{
				InstanceID: dstPVE.ID, ManifestKey: rp.SnapshotID, StorageTargetID: rp.TargetID,
				Layers: req.HostLayers, DryRun: req.DryRunHost, OperationID: op.ID,
			})
		case "qemu":
			jobType = contracts.JobTypeRestoreVM
			startAfter := req.StartAfter
			linkDown := req.NetLinkDown
			payload, _ = json.Marshal(contracts.RestoreVMJobPayload{
				InstanceID: dstPVE.ID, ManifestKey: rp.SnapshotID, StorageTargetID: rp.TargetID,
				Mode: "new", TargetVMID: stp.VMID, VMIDPolicy: req.VMIDPolicy,
				TargetStorage: req.TargetStorage, StorageMap: req.StorageMap, BridgeMap: req.BridgeMap,
				NetLinkDown: &linkDown, StartAfterRestore: &startAfter, Verify: req.Verify,
			})
		case "lxc":
			jobType = contracts.JobTypeRestoreLXC
			startAfter := req.StartAfter
			linkDown := req.NetLinkDown
			payload, _ = json.Marshal(contracts.RestoreLXCJobPayload{
				InstanceID: dstPVE.ID, ManifestKey: rp.SnapshotID, StorageTargetID: rp.TargetID,
				Mode: "new", TargetVMID: stp.VMID, VMIDPolicy: req.VMIDPolicy,
				TargetStorage: req.TargetStorage, StorageMap: req.StorageMap, BridgeMap: req.BridgeMap,
				NetLinkDown: &linkDown, StartAfterRestore: &startAfter, Verify: req.Verify,
			})
		default:
			return fmt.Errorf("tipo de paso desconocido: %s", stp.Kind)
		}
		jid, _ := newID()
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: jobType, State: store.JobPending, AgentID: dstAgent.ID,
			Trigger: "manual", Payload: payload, MaxAttempts: 1, CreatedBy: op.CreatedBy,
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		stp.JobID = jid
		stp.State = store.JobRunning
		return nil

	case "migrate_pve":
		var req contracts.PVEMigrateHostRequest
		_ = json.Unmarshal(op.Options, &req)
		srcPVE, srcAgent, err := s.pveInstanceAgent(st, op.SourceInstanceID)
		if err != nil {
			return err
		}
		dstPVE, dstAgent, err := s.pveInstanceAgent(st, op.TargetInstanceID)
		if err != nil {
			return err
		}
		sameAgent := srcAgent.ID == dstAgent.ID
		sendID, _ := newID()
		linkDown := req.NetLinkDown

		if sameAgent {
			var sendType string
			var sendPayload []byte
			switch stp.Kind {
			case "host_config":
				sendType = contracts.JobTypeMigratePVEHostSend
				sendPayload, _ = json.Marshal(contracts.MigratePVEHostSendJobPayload{
					InstanceID: srcPVE.ID, Node: stp.Name, SessionID: "local-" + sendID, IncludeSecrets: req.IncludeSecrets,
					LocalRecv: &contracts.MigratePVEHostRecvJobPayload{
						InstanceID: dstPVE.ID, SessionID: "local-" + sendID, SourceJobID: sendID,
						Layers: req.HostLayers, OperationID: op.ID,
					},
				})
			case "qemu":
				sendType = contracts.JobTypeMigratePVESend
				sendPayload, _ = json.Marshal(contracts.MigratePVESendJobPayload{
					InstanceID: srcPVE.ID, VMID: stp.VMID, Name: stp.Name,
					ConsistencyMode: req.ConsistencyMode, SessionID: "local-" + sendID,
					LocalRecv: &contracts.MigratePVERecvJobPayload{
						InstanceID: dstPVE.ID, TargetStorage: req.TargetStorage,
						StorageMap: req.StorageMap, BridgeMap: req.BridgeMap,
						TargetVMID: stp.VMID, VMIDPolicy: req.VMIDPolicy,
						NetLinkDown: &linkDown, StartAfter: req.StartAfter,
						SessionID: "local-" + sendID, SourceJobID: sendID,
					},
				})
			case "lxc":
				sendType = contracts.JobTypeMigrateLXCSend
				sendPayload, _ = json.Marshal(contracts.MigrateLXCSendJobPayload{
					InstanceID: srcPVE.ID, VMID: stp.VMID, Name: stp.Name,
					ConsistencyMode: req.ConsistencyMode, SessionID: "local-" + sendID,
					LocalRecv: &contracts.MigrateLXCRecvJobPayload{
						InstanceID: dstPVE.ID, TargetStorage: req.TargetStorage,
						StorageMap: req.StorageMap, BridgeMap: req.BridgeMap,
						TargetVMID: stp.VMID, VMIDPolicy: req.VMIDPolicy,
						NetLinkDown: &linkDown, StartAfter: req.StartAfter,
						SessionID: "local-" + sendID, SourceJobID: sendID,
					},
				})
			default:
				return fmt.Errorf("tipo de paso desconocido: %s", stp.Kind)
			}
			st.Jobs[sendID] = &store.Job{
				ID: sendID, Type: sendType, State: store.JobPending, AgentID: srcAgent.ID,
				Trigger: "manual", Payload: sendPayload, MaxAttempts: 1, CreatedBy: op.CreatedBy,
				CreatedAt: now, UpdatedAt: now,
			}
			st.AppendJobEvent(contracts.JobEvent{JobID: sendID, Kind: "state", State: store.JobPending, At: now})
			stp.JobID = sendID
			stp.State = store.JobRunning
			return nil
		}

		// Remoto: crear sesión en MigrateRelay JUSTO AL DESPACHAR este paso.
		recvID, _ := newID()
		relay := s.migrateRelay()
		sid, serr := relay.CreateSession(srcAgent.ID, sendID, dstAgent.ID, recvID)
		if serr != nil {
			return serr
		}
		var sendType, recvType string
		var sendPayload, recvPayload []byte
		switch stp.Kind {
		case "host_config":
			sendType = contracts.JobTypeMigratePVEHostSend
			recvType = contracts.JobTypeMigratePVEHostRecv
			sendPayload, _ = json.Marshal(contracts.MigratePVEHostSendJobPayload{
				InstanceID: srcPVE.ID, Node: stp.Name, SessionID: sid, IncludeSecrets: req.IncludeSecrets,
			})
			recvPayload, _ = json.Marshal(contracts.MigratePVEHostRecvJobPayload{
				InstanceID: dstPVE.ID, SessionID: sid, SourceJobID: sendID,
				Layers: req.HostLayers, OperationID: op.ID,
			})
		case "qemu":
			sendType = contracts.JobTypeMigratePVESend
			recvType = contracts.JobTypeMigratePVERecv
			sendPayload, _ = json.Marshal(contracts.MigratePVESendJobPayload{
				InstanceID: srcPVE.ID, VMID: stp.VMID, Name: stp.Name,
				ConsistencyMode: req.ConsistencyMode, SessionID: sid,
			})
			recvPayload, _ = json.Marshal(contracts.MigratePVERecvJobPayload{
				InstanceID: dstPVE.ID, TargetStorage: req.TargetStorage,
				StorageMap: req.StorageMap, BridgeMap: req.BridgeMap,
				TargetVMID: stp.VMID, VMIDPolicy: req.VMIDPolicy,
				NetLinkDown: &linkDown, StartAfter: req.StartAfter,
				SessionID: sid, SourceJobID: sendID,
			})
		case "lxc":
			sendType = contracts.JobTypeMigrateLXCSend
			recvType = contracts.JobTypeMigrateLXCRecv
			sendPayload, _ = json.Marshal(contracts.MigrateLXCSendJobPayload{
				InstanceID: srcPVE.ID, VMID: stp.VMID, Name: stp.Name,
				ConsistencyMode: req.ConsistencyMode, SessionID: sid,
			})
			recvPayload, _ = json.Marshal(contracts.MigrateLXCRecvJobPayload{
				InstanceID: dstPVE.ID, TargetStorage: req.TargetStorage,
				StorageMap: req.StorageMap, BridgeMap: req.BridgeMap,
				TargetVMID: stp.VMID, VMIDPolicy: req.VMIDPolicy,
				NetLinkDown: &linkDown, StartAfter: req.StartAfter,
				SessionID: sid, SourceJobID: sendID,
			})
		default:
			return fmt.Errorf("tipo de paso desconocido: %s", stp.Kind)
		}
		st.Jobs[sendID] = &store.Job{
			ID: sendID, Type: sendType, State: store.JobPending, AgentID: srcAgent.ID,
			Trigger: "manual", Payload: sendPayload, MaxAttempts: 1, CreatedBy: op.CreatedBy,
			CreatedAt: now, UpdatedAt: now,
		}
		st.Jobs[recvID] = &store.Job{
			ID: recvID, Type: recvType, State: store.JobPending, AgentID: dstAgent.ID,
			Trigger: "manual", Payload: recvPayload, MaxAttempts: 1, CreatedBy: op.CreatedBy,
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: sendID, Kind: "state", State: store.JobPending, At: now})
		st.AppendJobEvent(contracts.JobEvent{JobID: recvID, Kind: "state", State: store.JobPending, At: now})
		stp.JobID = sendID
		stp.RecvJobID = recvID
		stp.SessionID = sid
		stp.State = store.JobRunning
		return nil
	}
	return fmt.Errorf("kind de operación desconocido: %s", op.Kind)
}

func pveBundleView(b *store.PVEBundle) contracts.PVEBundleView {
	guests := make([]contracts.PVEBundleGuestView, 0, len(b.Guests))
	for _, g := range b.Guests {
		guests = append(guests, contracts.PVEBundleGuestView{
			VMID: g.VMID, Name: g.Name, Type: g.Type, Node: g.Node,
			RestorePointID: g.RestorePointID, SizeBytes: g.SizeBytes,
			Status: g.Status, Error: g.Error,
			SourceStorages: g.SourceStorages, SourceBridges: g.SourceBridges,
		})
	}
	return contracts.PVEBundleView{
		ID: b.ID, InstanceID: b.InstanceID, InstanceName: b.InstanceName,
		Node: b.Node, StorageTargetID: b.StorageTargetID, OperationID: b.OperationID,
		Status: b.Status, HostRestorePointID: b.HostRestorePointID,
		PVEVersion: b.PVEVersion, SourceBridges: b.SourceBridges, SourceStorages: b.SourceStorages,
		Guests: guests, TotalBytes: b.TotalBytes, CreatedAt: b.CreatedAt, CreatedBy: b.CreatedBy,
	}
}

func pveOperationView(op *store.PVEOperation) contracts.PVEOperationView {
	steps := make([]contracts.PVEOperationStepView, 0, len(op.Steps))
	completed := 0
	for _, stp := range op.Steps {
		if contracts.JobStateFinal(stp.State) || stp.State == "skipped" {
			completed++
		}
		steps = append(steps, contracts.PVEOperationStepView{
			ID: stp.ID, Kind: stp.Kind, VMID: stp.VMID, Name: stp.Name,
			State: stp.State, JobID: stp.JobID, RecvJobID: stp.RecvJobID,
			SessionID: stp.SessionID, RestorePointID: stp.RestorePointID,
			TargetVMID: stp.TargetVMID, Error: stp.Error,
			StartedAt: stp.StartedAt, FinishedAt: stp.FinishedAt,
		})
	}
	return contracts.PVEOperationView{
		ID: op.ID, Kind: op.Kind,
		SourceInstanceID: op.SourceInstanceID, TargetInstanceID: op.TargetInstanceID,
		StorageTargetID: op.StorageTargetID, BundleID: op.BundleID,
		State: op.State, ContinueOnError: op.ContinueOnError,
		Steps: steps, CompletedSteps: completed, TotalSteps: len(op.Steps),
		CreatedAt: op.CreatedAt, UpdatedAt: op.UpdatedAt, FinishedAt: op.FinishedAt, CreatedBy: op.CreatedBy,
	}
}
