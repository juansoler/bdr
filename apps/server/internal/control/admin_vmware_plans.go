// Planes programados de backup VMware (fase 9): CRUD + "run now" y su
// lanzamiento por el programador. Modelo plano como SQLPlan (NextRunAt en el
// propio plan, sin asignaciones). Un plan incremental encadena con el último
// punto de la VM en el MISMO destino; si no existe, el job degrada a full y
// lo declara en el resultado.
package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/cron"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

// handleVMwarePlans procesa GET y POST /api/v1/admin/vmware/plans.
func (s *Server) handleVMwarePlans(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.vmwarePlansList(w, r)
	case http.MethodPost:
		s.vmwarePlanCreate(w, r)
	default:
		s.problem(w, r, http.StatusMethodNotAllowed, "E_METHOD", "Método no permitido")
	}
}

// handleVMwarePlanByID procesa PUT/DELETE/POST /api/v1/admin/vmware/plans/{id}.
func (s *Server) handleVMwarePlanByID(w http.ResponseWriter, r *http.Request) {
	id := pathID("/api/v1/admin/vmware/plans/", r.URL.Path)
	if id == "" {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Plan no encontrado")
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		s.vmwarePlanUpdate(w, r, id)
	case http.MethodDelete:
		s.vmwarePlanDelete(w, r, id)
	case http.MethodPost:
		s.vmwarePlanRun(w, r, id)
	default:
		s.problem(w, r, http.StatusMethodNotAllowed, "E_METHOD", "Método no permitido")
	}
}

func vmwarePlanView(st *store.State, p *store.VMwarePlan) contracts.VMwarePlanView {
	v := contracts.VMwarePlanView{
		ID: p.ID, InstanceID: p.InstanceID, VMMoRef: p.VMMoRef, VMName: p.VMName,
		BackupType: p.BackupType, ConsistencyMode: p.ConsistencyMode,
		EnableCBT: p.EnableCBT, Schedule: p.Schedule, Timezone: p.Timezone,
		Window: p.Window, StorageTargetID: p.StorageTargetID,
		RetentionDays: p.RetentionDays, Enabled: p.Enabled, RPOHours: p.RPOHours,
		LastJobID: p.LastJobID, LastJobState: p.LastJobState,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
	if p.NextRunAt.After(time.Time{}) {
		t := p.NextRunAt
		v.NextRunAt = &t
	}
	if inst := st.VMware[p.InstanceID]; inst != nil {
		v.InstanceName = inst.Name
	}
	return v
}

func (s *Server) vmwarePlansList(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if _, _, ok := s.authorize(w, r, "operate"); !ok {
		return
	}
	var out contracts.VMwarePlanList
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		for _, p := range st.VMwarePlans {
			out.Items = append(out.Items, vmwarePlanView(st, p))
		}
		return nil
	})
	if out.Items == nil {
		out.Items = []contracts.VMwarePlanView{}
	}
	writeJSON(w, http.StatusOK, out)
}

// vmwarePlanFromRequest valida y compone un plan desde el cuerpo de la API.
func vmwarePlanFromRequest(req contracts.VMwarePlanRequest, existing *store.VMwarePlan) (*store.VMwarePlan, error) {
	if req.InstanceID == "" {
		return nil, fmt.Errorf("instance_id es obligatorio")
	}
	if req.VMMoRef == "" {
		return nil, fmt.Errorf("vm_moref es obligatorio")
	}
	if req.StorageTargetID == "" {
		return nil, fmt.Errorf("storage_target_id es obligatorio")
	}
	if _, err := cron.Parse(req.Schedule); err != nil {
		return nil, fmt.Errorf("schedule inválido (%q): %v", req.Schedule, err)
	}
	if req.Window != "" {
		if _, err := cron.InWindow(time.Now(), req.Window, ""); err != nil {
			return nil, fmt.Errorf("window inválida (%q): %v", req.Window, err)
		}
	}
	backupType := strings.ToLower(strings.TrimSpace(req.BackupType))
	switch backupType {
	case "":
		backupType = "full"
	case "full", "incremental":
	default:
		return nil, fmt.Errorf("backup_type inválido: %q (full | incremental)", req.BackupType)
	}
	consistency := strings.ToLower(strings.TrimSpace(req.ConsistencyMode))
	switch consistency {
	case "", "snapshot", "quiesce", "shutdown", "cold":
	default:
		return nil, fmt.Errorf("consistency_mode inválido: %q (snapshot | quiesce | shutdown | cold)", req.ConsistencyMode)
	}
	if req.RPOHours < 0 || req.RPOHours > 24*30 {
		return nil, fmt.Errorf("rpo_hours fuera de rango (0-720)")
	}
	enableCBT := req.EnableCBT == nil || *req.EnableCBT
	enabled := req.Enabled == nil || *req.Enabled

	p := &store.VMwarePlan{}
	if existing != nil {
		p = existing
	} else {
		p.CreatedAt = time.Now().UTC()
	}
	p.InstanceID = req.InstanceID
	p.VMMoRef = req.VMMoRef
	p.VMInstanceUUID = req.VMInstanceUUID
	p.VMName = req.VMName
	p.BackupType = backupType
	p.ConsistencyMode = consistency
	p.EnableCBT = enableCBT
	p.Schedule = req.Schedule
	p.Timezone = req.Timezone
	p.Window = req.Window
	p.StorageTargetID = req.StorageTargetID
	p.RetentionDays = req.RetentionDays
	p.Enabled = enabled
	p.RPOHours = req.RPOHours
	p.UpdatedAt = time.Now().UTC()
	return p, nil
}

// resolveVMwarePlan valida la referencia del plan contra el estado: la
// instancia existe, tiene agente con capacidad VMware, y el destino existe.
func resolveVMwarePlan(st *store.State, p *store.VMwarePlan) error {
	inst := st.VMware[p.InstanceID]
	if inst == nil {
		return fmt.Errorf("la instancia VMware %s no existe", p.InstanceID)
	}
	if inst.AgentID == "" {
		return fmt.Errorf("la instancia %s no tiene un agente vinculado", inst.Name)
	}
	agent := st.Agents[inst.AgentID]
	if agent == nil || agent.RevokedAt != nil {
		return fmt.Errorf("el agente vinculado a la instancia no existe o está revocado")
	}
	if !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
		return fmt.Errorf("el agente %s no soporta VMware", agent.Hostname)
	}
	if p.BackupType == "incremental" && !contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMwareCBT) {
		return fmt.Errorf("el agente %s no soporta backup incremental CBT", agent.Hostname)
	}
	if st.Storage[p.StorageTargetID] == nil {
		return fmt.Errorf("el destino de almacenamiento %s no existe", p.StorageTargetID)
	}
	return nil
}

func (s *Server) vmwarePlanCreate(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.VMwarePlanRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	p, err := vmwarePlanFromRequest(req, nil)
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	var id string
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		if st.VMware[p.InstanceID] == nil {
			return fmt.Errorf("la instancia VMware %s no existe", p.InstanceID)
		}
		if st.Storage[p.StorageTargetID] == nil {
			return fmt.Errorf("el destino de almacenamiento %s no existe", p.StorageTargetID)
		}
		if err := resolveVMwarePlan(st, p); err != nil {
			return err
		}
		pid, _ := newID()
		p.ID = pid
		if sch, perr := cron.Parse(p.Schedule); perr == nil {
			p.NextRunAt = sch.Next(s.Now().UTC().In(timeZone(p.Timezone)))
		}
		st.VMwarePlans[pid] = p
		id = pid
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	s.audit(r, a, "vmware.plan.create", "vmware_plan", id, "ok", nil)
	var st0 *store.State
	_ = s.Store.View(r.Context(), func(st *store.State) error { st0 = st; return nil })
	writeJSON(w, http.StatusCreated, vmwarePlanView(st0, s.vmwarePlanOf(st0, id)))
}

func (s *Server) vmwarePlanOf(st *store.State, id string) *store.VMwarePlan {
	return st.VMwarePlans[id]
}

func (s *Server) vmwarePlanUpdate(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPut) && !allowMethod(w, r, http.MethodPatch) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.VMwarePlanRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	var view *contracts.VMwarePlanView
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMwarePlans[id]
		if p == nil {
			return store.ErrNotFound
		}
		updated, perr := vmwarePlanFromRequest(req, p)
		if perr != nil {
			return perr
		}
		if perr := resolveVMwarePlan(st, updated); perr != nil {
			return perr
		}
		if sch, perr := cron.Parse(updated.Schedule); perr == nil {
			updated.NextRunAt = sch.Next(s.Now().UTC().In(timeZone(updated.Timezone)))
		}
		st.VMwarePlans[id] = updated
		v := vmwarePlanView(st, updated)
		view = &v
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Plan no encontrado")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware.plan.update", "vmware_plan", id, "ok", nil)
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) vmwarePlanDelete(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodDelete) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		if st.VMwarePlans[id] == nil {
			return store.ErrNotFound
		}
		delete(st.VMwarePlans, id)
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Plan no encontrado")
		} else {
			s.internalError(w, r, err)
		}
		return
	}
	s.audit(r, a, "vmware.plan.delete", "vmware_plan", id, "ok", nil)
	w.WriteHeader(http.StatusNoContent)
}

// vmwarePlanRun lanza el plan AHORA (manual): crea el job sin esperar al cron.
func (s *Server) vmwarePlanRun(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var jobID string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.VMwarePlans[id]
		if p == nil {
			return store.ErrNotFound
		}
		if err := resolveVMwarePlan(st, p); err != nil {
			return err
		}
		inst := st.VMware[p.InstanceID]
		if busy, ok := vmwareVMBusy(st, p.InstanceID, p.VMMoRef); ok {
			return fmt.Errorf("la VM %s ya tiene el job VMware %s en curso", p.VMMoRef, busy)
		}
		payload, perr := buildVMwareBackupPayload(st, p.InstanceID, p.VMMoRef, buildVMwareBackupOpts{
			name:            p.VMName,
			vmInstanceUUID:  p.VMInstanceUUID,
			storageTargetID: p.StorageTargetID,
			retentionDays:   p.RetentionDays,
			consistency:     p.ConsistencyMode,
			backupType:      p.BackupType,
			enableCBT:       p.EnableCBT,
		})
		if perr != nil {
			return perr
		}
		jid, _ := newID()
		now := s.Now().UTC()
		pj, _ := json.Marshal(payload)
		st.Jobs[jid] = &store.Job{
			ID: jid, Type: contracts.JobTypeVMwareBackup, State: store.JobPending,
			AgentID: inst.AgentID, PlanID: p.ID, Trigger: "manual",
			Payload: pj, MaxAttempts: 1, CreatedBy: a.auditName(),
			CreatedAt: now, UpdatedAt: now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jid, Kind: "state", State: store.JobPending, At: now})
		p.LastJobID = jid
		p.LastJobState = store.JobPending
		p.UpdatedAt = now
		jobID = jid
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Plan no encontrado")
		} else {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		}
		return
	}
	s.audit(r, a, "vmware.plan.run", "vmware_plan", id, "ok", map[string]string{"job": jobID})
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}
