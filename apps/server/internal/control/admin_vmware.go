// Administración de instancias VMware (ESXi standalone y vCenter) para el
// panel: CRUD de conexiones, prueba de conectividad (job VMWARE_TEST en el
// agente vinculado) y preparación para inventario y backup/restore.
//
// Seguridad: la contraseña se sella con secrets.Box y nunca se devuelve.
// Los jobs del proveedor VMware solo se asignan a agentes que anuncian la
// capacidad "vmware:v1" en su heartbeat (negociación de capacidades).
package control

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

const vmwareMaxBody = 256 << 10 // 256 KiB (incluye CAPEM)

func vmwareInstanceView(st *store.State, p *store.VMwareInstance) contracts.VMwareInstanceView {
	agentHostname := ""
	if a := st.Agents[p.AgentID]; a != nil {
		agentHostname = a.Hostname
	}
	return contracts.VMwareInstanceView{
		ID:               p.ID,
		Name:             p.Name,
		Type:             p.Type,
		URL:              p.URL,
		Username:         p.Username,
		VerifyTLS:        p.VerifyTLS,
		HasCA:            p.CAPEM != "",
		AgentID:          p.AgentID,
		AgentHostname:    agentHostname,
		MaxConcurrentNFC: p.MaxConcurrentNFC,
		LastCheck:        p.LastCheck,
		LastVerifiedAt:   p.LastVerifiedAt,
		LastType:         p.LastType,
		LastVersion:      p.LastVersion,
		CreatedAt:        p.CreatedAt,
	}
}

// validateVMwareURL exige HTTPS salvo loopback (desarrollo/tests con vcsim).
func validateVMwareURL(raw string) error {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" {
		return fmt.Errorf("la URL de la instancia VMware es inválida")
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		h := strings.ToLower(u.Hostname())
		if h == "127.0.0.1" || h == "localhost" || strings.HasSuffix(h, ".localhost") || h == "::1" {
			return nil
		}
		return fmt.Errorf("la URL de VMware debe ser HTTPS (http solo se permite en loopback)")
	}
	return fmt.Errorf("la URL de VMware debe empezar por https://")
}

func (s *Server) handleVMwareInstances(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/vmware/instances")
	switch {
	case rest == "" || rest == "/":
		switch r.Method {
		case http.MethodGet:
			s.vmwareInstancesList(w, r)
		case http.MethodPost:
			s.vmwareInstancesCreate(w, r)
		default:
			s.problem(w, r, http.StatusMethodNotAllowed, "E_METHOD", "Método no permitido")
		}
	default:
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		id := parts[0]
		switch {
		case len(parts) == 1:
			switch r.Method {
			case http.MethodPatch, http.MethodPut:
				s.vmwareInstancesUpdate(w, r, id)
			case http.MethodDelete:
				s.vmwareInstancesDelete(w, r, id)
			default:
				s.problem(w, r, http.StatusMethodNotAllowed, "E_METHOD", "Método no permitido")
			}
		case len(parts) == 2 && parts[1] == "test":
			s.vmwareInstanceTest(w, r, id)
		case len(parts) == 2 && parts[1] == "inventory":
			if r.Method == http.MethodPost {
				s.vmwareInstanceInventory(w, r, id)
			} else {
				s.vmwareInstanceInventoryGet(w, r, id)
			}
		case len(parts) >= 3 && parts[1] == "vms" && parts[len(parts)-1] == "backup":
			// POST .../vms/{moref}/backup (el moref puede llevar barras en
			// vCenter, p. ej. "folder/vm-12"; también se acepta en el cuerpo).
			s.vmwareVMBackup(w, r, id, strings.Join(parts[2:len(parts)-1], "/"))
		case len(parts) >= 3 && parts[1] == "vms" && parts[len(parts)-1] == "migrate":
			s.vmwareVMMigrate(w, r, id, strings.Join(parts[2:len(parts)-1], "/"))
		case len(parts) == 2 && parts[1] == "restore":
			s.vmwareRestore(w, r, id)
		default:
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
		}
	}
}

// vmwareInstancesList devuelve las instancias VMware registradas.
// GET /api/v1/admin/vmware/instances
func (s *Server) vmwareInstancesList(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if _, _, ok := s.authorize(w, r, "read"); !ok {
		return
	}
	var out contracts.VMwareInstanceList
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		for _, p := range st.VMware {
			out.Items = append(out.Items, vmwareInstanceView(st, p))
		}
		return nil
	})
	if out.Items == nil {
		out.Items = []contracts.VMwareInstanceView{}
	}
	writeJSON(w, http.StatusOK, out)
}

// vmwareInstancesCreate registra una instancia VMware.
// POST /api/v1/admin/vmware/instances
func (s *Server) vmwareInstancesCreate(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	if s.Box == nil {
		s.problem(w, r, http.StatusServiceUnavailable, "E_SECRETS_UNCONFIGURED",
			"Sin caja de secretos no se pueden guardar credenciales de VMware")
		return
	}
	var req contracts.VMwareInstanceRequest
	if !decodeJSON(w, r, &req, vmwareMaxBody) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.URL = strings.TrimRight(strings.TrimSpace(req.URL), "/")
	req.Username = strings.TrimSpace(req.Username)
	req.Type = strings.ToLower(strings.TrimSpace(req.Type))
	if req.Type != "" && req.Type != contracts.VMwareTypeESXi && req.Type != contracts.VMwareTypeVCenter {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "type debe ser \"esxi\" o \"vcenter\"")
		return
	}
	if req.Name == "" || req.URL == "" || req.Username == "" || req.Password == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
			"Se requieren name, url (https), username y password")
		return
	}
	if err := validateVMwareURL(req.URL); err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}

	var agent *store.Agent
	if req.AgentID != "" {
		if verr := s.Store.View(r.Context(), func(st *store.State) error {
			agent = st.Agents[req.AgentID]
			if agent == nil || agent.RevokedAt != nil {
				return fmt.Errorf("el agente indicado no existe")
			}
			return nil
		}); verr != nil {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", verr.Error())
			return
		}
	}

	enc, err := s.Box.Seal(req.Password)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	id, err := newID()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.Now().UTC()
	rec := &store.VMwareInstance{
		ID: id, Name: req.Name, Type: req.Type,
		URL: req.URL, Username: req.Username, PasswordEnc: enc,
		VerifyTLS:        req.VerifyTLS,
		CAPEM:            req.CAPEM,
		AgentID:          req.AgentID,
		MaxConcurrentNFC: req.MaxConcurrentNFC,
		CreatedAt:        now, UpdatedAt: now,
		LastCheck: "sin verificar",
	}
	if err := s.Store.Update(r.Context(), func(st *store.State) error {
		st.VMware[id] = rec
		return nil
	}); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.audit(r, a, "vmware_instance.created", "vmware_instance", id, "ok",
		map[string]string{"name": req.Name, "url": req.URL})
	agentHostname := ""
	if agent != nil {
		agentHostname = agent.Hostname
	}
	writeJSON(w, http.StatusCreated, contracts.VMwareInstanceView{
		ID: rec.ID, Name: rec.Name, Type: rec.Type,
		URL: rec.URL, Username: rec.Username, VerifyTLS: rec.VerifyTLS,
		HasCA: rec.CAPEM != "", AgentID: rec.AgentID, AgentHostname: agentHostname,
		MaxConcurrentNFC: rec.MaxConcurrentNFC,
		LastCheck:        rec.LastCheck,
		CreatedAt:        rec.CreatedAt,
	})
}

// vmwareInstancesUpdate actualiza una instancia (PATCH: campos opcionales).
// PATCH /api/v1/admin/vmware/instances/{id}
func (s *Server) vmwareInstancesUpdate(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPatch, http.MethodPut) {
		return
	}
	r, a, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	if s.Box == nil {
		s.problem(w, r, http.StatusServiceUnavailable, "E_SECRETS_UNCONFIGURED",
			"Sin caja de secretos no se pueden guardar credenciales de VMware")
		return
	}
	var req contracts.VMwareInstanceUpdate
	if !decodeJSON(w, r, &req, vmwareMaxBody) {
		return
	}

	var rec *store.VMwareInstance
	var recAgentHostname string
	var auditFields map[string]string
	if err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMware[id]
		if p == nil {
			return store.ErrNotFound
		}
		if req.Name != nil {
			name := strings.TrimSpace(*req.Name)
			if name == "" {
				return fmt.Errorf("name no puede quedar vacío")
			}
			p.Name = name
		}
		if req.Type != nil {
			t := strings.ToLower(strings.TrimSpace(*req.Type))
			if t != "" && t != contracts.VMwareTypeESXi && t != contracts.VMwareTypeVCenter {
				return fmt.Errorf("type debe ser \"esxi\" o \"vcenter\"")
			}
			p.Type = t
		}
		if req.URL != nil {
			u := strings.TrimRight(strings.TrimSpace(*req.URL), "/")
			if err := validateVMwareURL(u); err != nil {
				return err
			}
			p.URL = u
		}
		if req.Username != nil {
			u := strings.TrimSpace(*req.Username)
			if u == "" {
				return fmt.Errorf("username no puede quedar vacío")
			}
			p.Username = u
		}
		if req.Password != nil && *req.Password != "" {
			enc, err := s.Box.Seal(*req.Password)
			if err != nil {
				return err
			}
			p.PasswordEnc = enc
		}
		if req.VerifyTLS != nil {
			p.VerifyTLS = *req.VerifyTLS
		}
		if req.CAPEM != nil {
			p.CAPEM = *req.CAPEM
		}
		if req.AgentID != nil {
			aid := strings.TrimSpace(*req.AgentID)
			if aid != "" && st.Agents[aid] == nil {
				return fmt.Errorf("el agente indicado no existe")
			}
			p.AgentID = aid
		}
		if req.MaxConcurrentNFC != nil {
			p.MaxConcurrentNFC = *req.MaxConcurrentNFC
		}
		p.UpdatedAt = s.Now().UTC()
		rec = p
		if ag := st.Agents[p.AgentID]; ag != nil {
			recAgentHostname = ag.Hostname
		}
		auditFields = map[string]string{"name": p.Name}
		return nil
	}); err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware_instance.updated", "vmware_instance", id, "ok", auditFields)
	writeJSON(w, http.StatusOK, contracts.VMwareInstanceView{
		ID: rec.ID, Name: rec.Name, Type: rec.Type,
		URL: rec.URL, Username: rec.Username, VerifyTLS: rec.VerifyTLS,
		HasCA: rec.CAPEM != "", AgentID: rec.AgentID, AgentHostname: recAgentHostname,
		MaxConcurrentNFC: rec.MaxConcurrentNFC,
		LastCheck:        rec.LastCheck,
		LastVerifiedAt:   rec.LastVerifiedAt,
		LastType:         rec.LastType,
		LastVersion:      rec.LastVersion,
		CreatedAt:        rec.CreatedAt,
	})
}

// vmwareInstancesDelete elimina una instancia (no toca puntos de restauración).
// DELETE /api/v1/admin/vmware/instances/{id}
func (s *Server) vmwareInstancesDelete(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodDelete) {
		return
	}
	r, a, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	if err := s.Store.Update(r.Context(), func(st *store.State) error {
		if st.VMware[id] == nil {
			return store.ErrNotFound
		}
		delete(st.VMware, id)
		return nil
	}); err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.internalError(w, r, err)
		}
		return
	}
	s.audit(r, a, "vmware_instance.deleted", "vmware_instance", id, "ok", nil)
	w.WriteHeader(http.StatusNoContent)
}

// vmwareInstanceTest dispara un job VMWARE_TEST en el agente vinculado a la
// instancia. POST /api/v1/admin/vmware/instances/{id}/test
func (s *Server) vmwareInstanceTest(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var agentID string
	var jobID string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMware[id]
		if p == nil {
			return store.ErrNotFound
		}
		if p.AgentID == "" {
			return fmt.Errorf("la instancia no tiene un agente vinculado: selecciona uno en la instancia")
		}
		agent := st.Agents[p.AgentID]
		if agent == nil || agent.RevokedAt != nil {
			return fmt.Errorf("el agente vinculado a la instancia no existe o está revocado")
		}
		// Negociación de capacidades: solo agentes que anuncian vmware:v1.
		if !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
			return fmt.Errorf("el agente %s no soporta VMware (actualízalo a una versión con proveedor VMware)",
				agent.Hostname)
		}
		now := s.Now().UTC()
		payload, _ := json.Marshal(contracts.VMwareTestJobPayload{
			InstanceID: p.ID, Name: p.Name,
		})
		jid, _ := newID()
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: contracts.JobTypeVMwareTest, State: store.JobPending,
			AgentID: agent.ID, Trigger: "manual",
			Payload: payload, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		jobID = jid
		agentID = agent.ID
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware.instance.test", "vmware_instance", id, "ok",
		map[string]string{"job": jobID, "agent": agentID})
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

// vmwareInstanceInventory dispara un job VMWARE_INVENTORY en el agente
// vinculado. POST /api/v1/admin/vmware/instances/{id}/inventory
func (s *Server) vmwareInstanceInventory(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var jobID string
	var agentID string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMware[id]
		if p == nil {
			return store.ErrNotFound
		}
		if p.AgentID == "" {
			return fmt.Errorf("la instancia no tiene un agente vinculado")
		}
		agent := st.Agents[p.AgentID]
		if agent == nil || agent.RevokedAt != nil {
			return fmt.Errorf("el agente vinculado a la instancia no existe o está revocado")
		}
		if !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
			return fmt.Errorf("el agente %s no soporta VMware (actualízalo a una versión con proveedor VMware)", agent.Hostname)
		}
		now := s.Now().UTC()
		payload, _ := json.Marshal(contracts.VMwareInventoryJobPayload{
			InstanceID: p.ID, Name: p.Name,
		})
		jid, _ := newID()
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: contracts.JobTypeVMwareInventory, State: store.JobPending,
			AgentID: agent.ID, Trigger: "manual",
			Payload: payload, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		jobID = jid
		agentID = agent.ID
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware.instance.inventory", "vmware_instance", id, "ok",
		map[string]string{"job": jobID, "agent": agentID})
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

// vmwareInstanceInventoryGet devuelve el inventario cacheado de la instancia.
// GET /api/v1/admin/vmware/instances/{id}/inventory
func (s *Server) vmwareInstanceInventoryGet(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if _, _, ok := s.authorize(w, r, "read"); !ok {
		return
	}
	var out *store.VMwareInventorySnapshot
	err := s.Store.View(r.Context(), func(st *store.State) error {
		if st.VMware[id] == nil {
			return store.ErrNotFound
		}
		out = st.VMwareInventories[id]
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.internalError(w, r, err)
		}
		return
	}
	if out == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND",
			"Sin inventario: refresca el inventario de la instancia")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// vmwareVMBackup dispara un BACKUP_VMWARE en el agente vinculado a la
// instancia. POST /api/v1/admin/vmware/instances/{id}/vms/{moref}/backup
// Cuerpo: {storage_target_id, vm_moref?, vm_instance_uuid?, consistency_mode?,
// retention_days?, backup_type?, enable_cbt?} — el moref puede venir en la
// ruta o en el cuerpo.
func (s *Server) vmwareVMBackup(w http.ResponseWriter, r *http.Request, id, moref string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req struct {
		StorageTargetID string `json:"storage_target_id"`
		VMMoref         string `json:"vm_moref,omitempty"`
		VMInstanceUUID  string `json:"vm_instance_uuid,omitempty"`
		ConsistencyMode string `json:"consistency_mode,omitempty"`
		RetentionDays   int    `json:"retention_days,omitempty"`
		// Fase 8: backup_type = full | incremental. Incremental encadena con
		// el último punto VMware de la misma VM en el MISMO destino.
		BackupType string `json:"backup_type,omitempty"`
		// EnableCBT: nil = true (habilitar CBT para posibilitar incrementales
		// futuros); false = no tocar la config de la VM.
		EnableCBT *bool `json:"enable_cbt,omitempty"`
	}
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if moref == "" {
		moref = strings.TrimSpace(req.VMMoref)
	}
	if moref == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
			"vm_moref es obligatorio (identificador managed object de la VM)")
		return
	}
	if req.StorageTargetID == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
			"storage_target_id es obligatorio (elige un destino de almacenamiento)")
		return
	}

	var jobID string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMware[id]
		if p == nil {
			return store.ErrNotFound
		}
		if p.AgentID == "" {
			return fmt.Errorf("la instancia no tiene un agente vinculado")
		}
		agent := st.Agents[p.AgentID]
		if agent == nil || agent.RevokedAt != nil {
			return fmt.Errorf("el agente vinculado a la instancia no existe o está revocado")
		}
		if !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
			return fmt.Errorf("el agente %s no soporta VMware (actualízalo a una versión con proveedor VMware)", agent.Hostname)
		}
		if st.Storage[req.StorageTargetID] == nil {
			return fmt.Errorf("el destino de almacenamiento no existe")
		}
		if busy, ok := vmwareVMBusy(st, p.ID, moref); ok {
			return fmt.Errorf("la VM %s ya tiene el job VMware %s en curso: espera a que termine", moref, busy)
		}
		tg := st.Storage[req.StorageTargetID]
		retentionDays := req.RetentionDays
		if retentionDays == 0 {
			retentionDays = tg.RetentionDays
		}
		backupType := strings.ToLower(strings.TrimSpace(req.BackupType))
		switch backupType {
		case "":
			backupType = "full"
		case "full", "incremental":
		default:
			return fmt.Errorf("backup_type inválido: %q (full | incremental)", req.BackupType)
		}
		if backupType == "incremental" && !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMwareCBT) {
			return fmt.Errorf("el agente %s no soporta backup incremental CBT (actualízalo a una versión con la fase 8)", agent.Hostname)
		}
		payload, perr := buildVMwareBackupPayload(st, p.ID, moref, buildVMwareBackupOpts{
			name:            p.Name,
			vmInstanceUUID:  req.VMInstanceUUID,
			storageTargetID: req.StorageTargetID,
			retentionDays:   retentionDays,
			consistency:     req.ConsistencyMode,
			backupType:      backupType,
			enableCBT:       req.EnableCBT == nil || *req.EnableCBT,
		})
		if perr != nil {
			return perr
		}
		now := s.Now().UTC()
		payloadJSON, _ := json.Marshal(payload)
		jid, _ := newID()
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: contracts.JobTypeVMwareBackup, State: store.JobPending,
			AgentID: agent.ID, Trigger: "manual",
			Payload: payloadJSON, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		jobID = jid
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware.vm.backup", "vmware_vm", id+"/"+moref, "ok", map[string]string{"job": jobID})
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

// vmwareVMMigrate inicia una migración directa VMware → Proxmox sin pasar por
// el storage de backup, conectando MIGRATE_VMWARE_PVE_SEND (worker VMware) con
// MIGRATE_PVE_RECV (agente Proxmox) mediante el relay en memoria.
// POST /api/v1/admin/vmware/instances/{id}/vms/{moref}/migrate
func (s *Server) vmwareVMMigrate(w http.ResponseWriter, r *http.Request, id, moref string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	var req contracts.VMwareMigrateToPVERequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	moref = strings.TrimSpace(moref)
	if moref == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "vm_moref es obligatorio")
		return
	}
	req.TargetInstanceID = strings.TrimSpace(req.TargetInstanceID)
	req.TargetStorage = strings.TrimSpace(req.TargetStorage)
	if req.TargetInstanceID == "" || req.TargetStorage == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_instance_id y target_storage son obligatorios")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.ConsistencyMode))
	if mode == "" {
		mode = "shutdown"
	}
	switch mode {
	case "shutdown", "snapshot", "quiesce", "cold":
	default:
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "consistency_mode inválido: usa shutdown, snapshot, quiesce o cold")
		return
	}

	var (
		sessionID string
		sendJobID string
		recvJobID string
		errCode   = "E_VALIDATION"
		status    = http.StatusBadRequest
	)
	relay := s.migrateRelay()
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		src := st.VMware[id]
		if src == nil {
			errCode, status = "E_NOT_FOUND", http.StatusNotFound
			return fmt.Errorf("la instancia VMware origen no existe")
		}
		if src.AgentID == "" {
			return fmt.Errorf("la instancia VMware origen no tiene un agente vinculado")
		}
		srcAgent := st.Agents[src.AgentID]
		if srcAgent == nil || srcAgent.RevokedAt != nil {
			return fmt.Errorf("el agente vinculado a la instancia VMware no existe o está revocado")
		}
		if !contracts.HasCapability(srcAgent.Capabilities, contracts.CapabilityMigrateVMwarePVE) {
			errCode, status = "E_AGENT_CAPABILITY", http.StatusConflict
			return fmt.Errorf("el agente VMware (%s) es antiguo y no soporta migración directa a Proxmox", srcAgent.Hostname)
		}

		dstPVE, dstAgent, derr := s.pveInstanceAgent(st, req.TargetInstanceID)
		if derr != nil {
			if derr == store.ErrNotFound {
				errCode, status = "E_NOT_FOUND", http.StatusNotFound
			}
			return derr
		}
		if !contracts.HasCapability(dstAgent.Capabilities, contracts.CapabilityMigratePVEPVE) {
			errCode, status = "E_AGENT_CAPABILITY", http.StatusConflict
			return fmt.Errorf("el agente Proxmox destino (%s) es antiguo y no soporta migración directa", dstAgent.Hostname)
		}
		now := s.Now().UTC()
		if cCode, cStatus, cerr := s.checkAgentReadyForMigration(st, *srcAgent, "origen", now); cerr != nil {
			errCode, status = cCode, cStatus
			return cerr
		}
		sameAgent := srcAgent.ID == dstAgent.ID
		if sameAgent {
			if !contracts.HasCapability(srcAgent.Capabilities, contracts.CapabilityMigrateLocal) {
				errCode, status = "E_AGENT_CAPABILITY", http.StatusConflict
				return fmt.Errorf("origen y destino comparten el agente (%s); actualízalo a >= 0.27.4 para migración local en un solo job", srcAgent.Hostname)
			}
		} else {
			if cCode, cStatus, cerr := s.checkAgentReadyForMigration(st, dstAgent, "destino", now); cerr != nil {
				errCode, status = cCode, cStatus
				return cerr
			}
		}

		sendID, _ := newID()
		if sameAgent {
			localRecv := &contracts.MigratePVERecvJobPayload{
				InstanceID:    dstPVE.ID,
				TargetStorage: req.TargetStorage,
				TargetVMID:    req.TargetVMID,
				TargetName:    strings.TrimSpace(req.TargetName),
				StartAfter:    req.StartAfter,
				SessionID:     "local-" + sendID,
				SourceJobID:   sendID,
			}
			sendPayload, _ := json.Marshal(contracts.MigrateVMwareToPVESendJobPayload{
				InstanceID:      src.ID,
				VMMoRef:         moref,
				ConsistencyMode: mode,
				OnShutdownFail:  strings.TrimSpace(req.OnShutdownFail),
				TargetStorage:   req.TargetStorage,
				TargetName:      strings.TrimSpace(req.TargetName),
				DiskBus:         strings.TrimSpace(req.DiskBus),
				NetBridge:       strings.TrimSpace(req.NetBridge),
				NetModel:        strings.TrimSpace(req.NetModel),
				NetLinkDown:     req.NetLinkDown,
				Firmware:        strings.TrimSpace(req.Firmware),
				TPM:             req.TPM,
				SecureBoot:      req.SecureBoot,
				Cores:           req.Cores,
				MemoryMiB:       req.MemoryMiB,
				SessionID:       localRecv.SessionID,
				LocalRecv:       localRecv,
			})
			st.Jobs[sendID] = &store.Job{
				ID: sendID, Type: contracts.JobTypeMigrateVMwareToPVESend, State: store.JobPending,
				AgentID: srcAgent.ID, Trigger: "manual",
				Payload: sendPayload, MaxAttempts: 1, CreatedBy: a.auditName(),
				CreatedAt: now, UpdatedAt: now,
			}
			st.AppendJobEvent(contracts.JobEvent{JobID: sendID, Kind: "state", State: store.JobPending, At: now})
			sendJobID = sendID
			return nil
		}

		recvID, _ := newID()
		sid, serr := relay.CreateSession(srcAgent.ID, sendID, dstAgent.ID, recvID)
		if serr != nil {
			return serr
		}
		sessionID = sid
		sendJobID = sendID
		recvJobID = recvID

		sendPayload, _ := json.Marshal(contracts.MigrateVMwareToPVESendJobPayload{
			InstanceID:      src.ID,
			VMMoRef:         moref,
			ConsistencyMode: mode,
			OnShutdownFail:  strings.TrimSpace(req.OnShutdownFail),
			TargetStorage:   req.TargetStorage,
			TargetName:      strings.TrimSpace(req.TargetName),
			DiskBus:         strings.TrimSpace(req.DiskBus),
			NetBridge:       strings.TrimSpace(req.NetBridge),
			NetModel:        strings.TrimSpace(req.NetModel),
			NetLinkDown:     req.NetLinkDown,
			Firmware:        strings.TrimSpace(req.Firmware),
			TPM:             req.TPM,
			SecureBoot:      req.SecureBoot,
			Cores:           req.Cores,
			MemoryMiB:       req.MemoryMiB,
			SessionID:       sid,
		})
		recvPayload, _ := json.Marshal(contracts.MigratePVERecvJobPayload{
			InstanceID:    dstPVE.ID,
			TargetStorage: req.TargetStorage,
			TargetVMID:    req.TargetVMID,
			TargetName:    strings.TrimSpace(req.TargetName),
			StartAfter:    req.StartAfter,
			SessionID:     sid,
			SourceJobID:   sendID,
		})
		st.Jobs[sendID] = &store.Job{
			ID: sendID, Type: contracts.JobTypeMigrateVMwareToPVESend, State: store.JobPending,
			AgentID: srcAgent.ID, Trigger: "manual",
			Payload: sendPayload, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.Jobs[recvID] = &store.Job{
			ID: recvID, Type: contracts.JobTypeMigratePVERecv, State: store.JobPending,
			AgentID: dstAgent.ID, Trigger: "manual",
			Payload: recvPayload, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: sendID, Kind: "state", State: store.JobPending, At: now})
		st.AppendJobEvent(contracts.JobEvent{JobID: recvID, Kind: "state", State: store.JobPending, At: now})
		return nil
	})
	if err != nil {
		s.problem(w, r, status, errCode, err.Error())
		return
	}
	s.audit(r, a, "vmware_vm.migrate_requested", "vmware_instance", id, "ok",
		map[string]string{"moref": moref, "target_instance": req.TargetInstanceID, "session": sessionID, "send_job": sendJobID, "recv_job": recvJobID})
	writeJSON(w, http.StatusAccepted, contracts.PVEMigrateResponse{
		TargetKind: "proxmox",
		JobID:      sendJobID,
		SessionID:  sessionID,
		SendJobID:  sendJobID,
		RecvJobID:  recvJobID,
	})
}

// latestVMwarePoint devuelve el punto VMware más reciente de una VM en un
// destino concreto (cabeza de la cadena incremental): el manifiesto padre debe
// vivir en el mismo destino porque el incremental hereda sus blobs.
func latestVMwarePoint(st *store.State, instanceID, moref, targetID string) *store.RestorePoint {
	var latest *store.RestorePoint
	for _, rp := range st.RestorePoints {
		if rp == nil || rp.Kind != "vmware" || rp.VMware == nil || rp.ExpiredAt != nil {
			continue
		}
		if rp.VMware.InstanceID != instanceID || rp.VMware.VMMoRef != moref {
			continue
		}
		if rp.TargetID != targetID || rp.SnapshotID == "" || rp.VMware.ManifestID == "" {
			continue
		}
		if latest == nil || rpRefTime(rp).After(rpRefTime(latest)) {
			latest = rp
		}
	}
	return latest
}

// vmwareChainDependents devuelve los IDs de puntos que referencian a `rp`
// como padre o base de su cadena incremental: borrarlos rompería su restore.
func vmwareChainDependents(st *store.State, rp *store.RestorePoint) []string {
	if rp == nil || rp.VMware == nil || rp.VMware.ManifestID == "" {
		return nil
	}
	mid := rp.VMware.ManifestID
	var out []string
	for id, other := range st.RestorePoints {
		if other == nil || other.ID == rp.ID || other.VMware == nil {
			continue
		}
		if other.VMware.ParentManifestID == mid || other.VMware.BaseManifestID == mid {
			out = append(out, id)
		}
	}
	return out
}

// buildVMwareBackupOpts son los parámetros de un backup VMware que no salen
// del estado (los aporta el operador o el plan).
type buildVMwareBackupOpts struct {
	name            string
	vmInstanceUUID  string
	storageTargetID string
	retentionDays   int
	consistency     string
	backupType      string // "" | full | incremental
	enableCBT       bool
}

// buildVMwareBackupPayload compone el payload de un BACKUP_VMWARE resuelto
// contra el estado: valida el backup_type y, si es incremental, localiza la
// cadena (padre = último punto VMware de esa VM en el MISMO destino; base =
// el full de la cadena). El agente revalida la cadena releyendo el padre del
// destino; si CBT no es posible degrada a full y lo declara en el resultado.
func buildVMwareBackupPayload(st *store.State, instanceID, moref string, o buildVMwareBackupOpts) (contracts.BackupVMwareJobPayload, error) {
	backupType := strings.ToLower(strings.TrimSpace(o.backupType))
	switch backupType {
	case "":
		backupType = "full"
	case "full", "incremental":
	default:
		return contracts.BackupVMwareJobPayload{}, fmt.Errorf("backup_type inválido: %q (full | incremental)", o.backupType)
	}
	payload := contracts.BackupVMwareJobPayload{
		InstanceID:      instanceID,
		Name:            o.name,
		VMMoRef:         moref,
		VMInstanceUUID:  o.vmInstanceUUID,
		StorageTargetID: o.storageTargetID,
		RetentionDays:   o.retentionDays,
		ConsistencyMode: o.consistency,
		BackupType:      backupType,
		EnableCBT:       o.enableCBT,
	}
	if backupType != "incremental" {
		return payload, nil
	}
	parent := latestVMwarePoint(st, instanceID, moref, o.storageTargetID)
	if parent == nil {
		return contracts.BackupVMwareJobPayload{},
			fmt.Errorf("no hay un backup VMware previo de la VM %s en este destino: haz primero un backup completo", moref)
	}
	if parent.VMware.ManifestID == "" || parent.SnapshotID == "" {
		return contracts.BackupVMwareJobPayload{},
			fmt.Errorf("el punto padre no tiene manifiesto asociado: no se puede encadenar")
	}
	payload.ParentManifestID = parent.VMware.ManifestID
	payload.ParentManifestKey = parent.SnapshotID
	if parent.VMware.BackupType == "incremental" {
		if parent.VMware.BaseManifestID == "" || parent.VMware.BaseManifestKey == "" {
			return contracts.BackupVMwareJobPayload{},
				fmt.Errorf("el punto padre no declara la base de la cadena incremental: haz un backup completo")
		}
		payload.BaseManifestID = parent.VMware.BaseManifestID
		payload.BaseManifestKey = parent.VMware.BaseManifestKey
	} else {
		payload.BaseManifestID = parent.VMware.ManifestID
		payload.BaseManifestKey = parent.SnapshotID
	}
	// El incremental exige CBT activo.
	payload.EnableCBT = true
	return payload, nil
}

// vmwareVMBusy detecta un job VMware en curso (pending/leased/running) que
// opera sobre la misma VM: un backup durante un restore in_place (o dos
// restores simultáneos sobre la misma VM) puede corromper discos o cadenas.
// Devuelve el job en curso y true si la VM está ocupada.
func vmwareVMBusy(st *store.State, instanceID, moref string) (string, bool) {
	if instanceID == "" || moref == "" {
		return "", false
	}
	for id, j := range st.Jobs {
		switch j.State {
		case store.JobPending, store.JobLeased, store.JobRunning:
		default:
			continue
		}
		switch j.Type {
		case contracts.JobTypeVMwareBackup:
			var p contracts.BackupVMwareJobPayload
			if err := json.Unmarshal(j.Payload, &p); err == nil &&
				p.InstanceID == instanceID && p.VMMoRef == moref {
				return id, true
			}
		case contracts.JobTypeVMwareRestore:
			var p contracts.RestoreVMwareJobPayload
			if err := json.Unmarshal(j.Payload, &p); err != nil {
				continue
			}
			targetInstance := p.TargetInstanceID
			if targetInstance == "" {
				targetInstance = p.InstanceID
			}
			if targetInstance == instanceID && p.TargetVMID == moref {
				return id, true
			}
		}
	}
	return "", false
}

// vmwareRestore dispara un job RESTORE_VMWARE guiado (asistente del panel).
// POST /api/v1/admin/vmware/instances/{id}/restore
// Cuerpo: manifest_key, storage_target_id, mode (new|in_place), target_*
// (datastore/pool/host/name), target_instance_id (cross), confirm_destructive
// (in_place), connect_nics_on_boot, verify_after_restore, start_after_restore.
func (s *Server) vmwareRestore(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req struct {
		ManifestKey        string `json:"manifest_key"`
		StorageTargetID    string `json:"storage_target_id"`
		Mode               string `json:"mode,omitempty"`
		TargetInstanceID   string `json:"target_instance_id,omitempty"`
		TargetDatacenter   string `json:"target_datacenter,omitempty"`
		TargetPool         string `json:"target_pool,omitempty"`
		TargetHost         string `json:"target_host,omitempty"`
		TargetDatastore    string `json:"target_datastore,omitempty"`
		TargetName         string `json:"target_name,omitempty"`
		TargetVMID         string `json:"target_vmid,omitempty"`
		ConfirmDestructive bool   `json:"confirm_destructive,omitempty"`
		ConnectNICsOnBoot  bool   `json:"connect_nics_on_boot,omitempty"`
		VerifyAfterRestore bool                       `json:"verify_after_restore,omitempty"`
		StartAfterRestore  *bool                      `json:"start_after_restore,omitempty"`
		DiskResizes        []contracts.DiskResizeSpec `json:"disk_resizes,omitempty"`
		DiskResizeMode     string                     `json:"disk_resize_mode,omitempty"`
	}
	if !decodeJSON(w, r, &req, vmwareMaxBody) {
		return
	}
	if err := contracts.ValidateDiskResizeSpecs(req.DiskResizes, req.DiskResizeMode); err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	if req.ManifestKey == "" || req.StorageTargetID == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
			"manifest_key y storage_target_id son obligatorios")
		return
	}
	if req.Mode == "" {
		req.Mode = "new"
	}
	if req.Mode == "in_place" {
		if req.TargetVMID == "" {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
				"el restore in_place exige target_vmid (MoRef de la VM destino)")
			return
		}
		if len(req.DiskResizes) > 0 {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
				"el redimensionado de discos solo está soportado en restauración como VM nueva (mode=new)")
			return
		}
		if !req.ConfirmDestructive {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
				"el restore in_place destruye los discos de la VM destino: pide confirm_destructive=true")
			return
		}
	}

	var jobID string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMware[id]
		if p == nil {
			return store.ErrNotFound
		}
		// El origen SIEMPRE tiene agente vinculado (ejecuta el restore).
		if p.AgentID == "" {
			return fmt.Errorf("la instancia origen no tiene un agente vinculado")
		}
		agent := st.Agents[p.AgentID]
		if agent == nil || agent.RevokedAt != nil {
			return fmt.Errorf("el agente vinculado a la instancia origen no existe o está revocado")
		}
		if !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
			return fmt.Errorf("el agente %s no soporta VMware (actualízalo a una versión con proveedor VMware)", agent.Hostname)
		}
		// El destino cross-instance también debe tener agente con capacidad.
		if req.TargetInstanceID != "" && req.TargetInstanceID != id {
			tp := st.VMware[req.TargetInstanceID]
			if tp == nil {
				return fmt.Errorf("la instancia destino %s no existe", req.TargetInstanceID)
			}
			if tp.AgentID == "" || st.Agents[tp.AgentID] == nil {
				return fmt.Errorf("la instancia destino no tiene agente vinculado")
			}
		}
		if st.Storage[req.StorageTargetID] == nil {
			return fmt.Errorf("el destino de almacenamiento no existe")
		}
		// Anti-concurrencia: un backup/restore en curso sobre la VM destino
		// (in_place) o sobre la VM de origen (new + mismo nombre no aplica).
		if req.TargetVMID != "" {
			targetInstance := req.TargetInstanceID
			if targetInstance == "" {
				targetInstance = p.ID
			}
			if busy, ok := vmwareVMBusy(st, targetInstance, req.TargetVMID); ok {
				return fmt.Errorf("la VM destino %s ya tiene el job VMware %s en curso: espera a que termine",
					req.TargetVMID, busy)
			}
		}
		now := s.Now().UTC()
		payload, _ := json.Marshal(contracts.RestoreVMwareJobPayload{
			InstanceID:         p.ID,
			TargetInstanceID:   req.TargetInstanceID,
			ManifestKey:        req.ManifestKey,
			StorageTargetID:    req.StorageTargetID,
			Mode:               req.Mode,
			TargetDatacenter:   req.TargetDatacenter,
			TargetPool:         req.TargetPool,
			TargetHost:         req.TargetHost,
			TargetDatastore:    req.TargetDatastore,
			TargetName:         req.TargetName,
			TargetVMID:         req.TargetVMID,
			ConfirmDestructive: req.ConfirmDestructive,
			ConnectNICsOnBoot:  req.ConnectNICsOnBoot,
			VerifyAfterRestore: req.VerifyAfterRestore,
			StartAfterRestore:  req.StartAfterRestore,
			DiskResizes:        req.DiskResizes,
			DiskResizeMode:     req.DiskResizeMode,
		})
		jid, _ := newID()
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: contracts.JobTypeVMwareRestore, State: store.JobPending,
			AgentID: agent.ID, Trigger: "manual",
			Payload: payload, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		jobID = jid
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Instancia VMware no encontrada")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware.restore", "vmware_instance", id, "ok",
		map[string]string{"job": jobID, "mode": req.Mode, "manifest": req.ManifestKey})
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

// recordVMwareTestResult aplica el resultado de un VMWARE_TEST a la
// instancia (estado y ficha del producto). Se llama al completar el job.
func (s *Server) recordVMwareTestResult(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.VMwareTestJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil || payload.InstanceID == "" {
		s.Logger.Warn("payload de VMWARE_TEST no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	p := st.VMware[payload.InstanceID]
	if p == nil {
		s.Logger.Warn("VMWARE_TEST contra instancia eliminada", "job_id", j.ID, "instance", payload.InstanceID)
		return
	}
	if j.State == store.JobSucceeded {
		var result contracts.VMwareTestJobResult
		_ = json.Unmarshal(j.Result, &result)
		p.LastVerifiedAt = &now
		p.LastCheck = "ok"
		if result.Type != "" {
			p.LastType = result.Type
			if p.Type == "" {
				p.Type = result.Type
			}
		}
		if result.Version != "" {
			p.LastVersion = result.Version + " (api " + result.APIVersion + ")"
		}
	} else {
		p.LastCheck = "fallo: " + j.ErrorMessage
	}
	p.UpdatedAt = now
}

// recordVMwareInventory decodifica el resultado comprimido de un
// VMWARE_INVENTORY exitoso y cachea el inventario por instancia.
func (s *Server) recordVMwareInventory(st *store.State, j *store.Job, now time.Time) {
	var result contracts.VMwareInventoryJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de VMWARE_INVENTORY no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	if result.InventoryGzipB64 == "" || result.InstanceID == "" {
		s.Logger.Warn("VMWARE_INVENTORY sin inventario", "job_id", j.ID)
		return
	}
	gz, err := base64.StdEncoding.DecodeString(result.InventoryGzipB64)
	if err != nil {
		s.Logger.Warn("inventario VMware con base64 inválido", "job_id", j.ID, "error", err.Error())
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		s.Logger.Warn("inventario VMware con gzip inválido", "job_id", j.ID, "error", err.Error())
		return
	}
	raw, err := io.ReadAll(io.LimitReader(zr, 64<<20))
	_ = zr.Close()
	if err != nil {
		s.Logger.Warn("inventario VMware ilegible", "job_id", j.ID, "error", err.Error())
		return
	}
	// Sanity-check: debe ser el JSON de un inventario válido.
	var inv contracts.VMwareInventory
	if err := json.Unmarshal(raw, &inv); err != nil {
		s.Logger.Warn("inventario VMware con JSON inválido", "job_id", j.ID, "error", err.Error())
		return
	}
	collectedAt := result.CollectedAt
	if collectedAt.IsZero() {
		collectedAt = now
	}
	st.VMwareInventories[result.InstanceID] = &store.VMwareInventorySnapshot{
		InstanceID:  result.InstanceID,
		CollectedAt: collectedAt,
		Type:        result.Type,
		Data:        json.RawMessage(raw),
	}
}

// recordVMwareRestorePoint registra el punto de restauración de un backup
// VMware: SnapshotID = clave del manifiesto en el destino (kind "vmware").
func (s *Server) recordVMwareRestorePoint(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.BackupVMwareJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil || payload.VMMoRef == "" {
		s.Logger.Warn("payload de BACKUP_VMWARE no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result contracts.VMwareBackupJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil || result.ManifestKey == "" {
		s.Logger.Warn("resultado de BACKUP_VMWARE no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	id, _ := newID()
	rp := &store.RestorePoint{
		ID: id, AgentID: j.AgentID, JobID: j.ID,
		Kind:       "vmware",
		SnapshotID: result.ManifestKey, TargetID: payload.StorageTargetID,
		SourcePath: "vmware/" + payload.InstanceID + "/" + payload.VMMoRef,
		SourceHost: result.Name,
		CreatedAt:  now, StartTime: now, EndTime: now,
		SizeBytes:   result.BytesTotal,
		VerifyState: contracts.VerifyNone,
		RootSHA256:  result.ManifestSHA256,
	}
	if len(result.Disks) > 0 && result.Disks[0].SHA256 != "" {
		rp.RootSHA256 = result.Disks[0].SHA256
	}
	rp.VMware = &store.VMwareBackupMeta{
		InstanceID:        payload.InstanceID,
		VMMoRef:           payload.VMMoRef,
		VMInstanceUUID:    payload.VMInstanceUUID,
		Name:              result.Name,
		BackupType:        result.BackupType,
		Consistency:       result.Consistency,
		ManifestID:        result.ManifestID,
		Sequence:          result.Sequence,
		BaseManifestID:    result.BaseManifestID,
		BaseManifestKey:   result.BaseManifestKey,
		ParentManifestID:  result.ParentManifestID,
		ParentManifestKey: result.ParentManifestKey,
	}
	if rp.VMware.BackupType == "" {
		rp.VMware.BackupType = "full"
	}
	st.RestorePoints[id] = rp
	s.Logger.Info("punto de restauración VMware registrado",
		"job_id", j.ID, "manifest", result.ManifestKey, "vm", result.Name)
}
