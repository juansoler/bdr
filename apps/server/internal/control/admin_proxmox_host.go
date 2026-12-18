package control

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/cron"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

// handleProxmoxHostBackup encola BACKUP_PVE_HOST (motor ProxSave embebido)
// para la configuración del host Proxmox.
// POST /api/v1/admin/proxmox/instances/{id}/host/backup
func (s *Server) handleProxmoxHostBackup(w http.ResponseWriter, r *http.Request, instID string) {
	r, _, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.PVEHostBackupRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if strings.TrimSpace(req.StorageTargetID) == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "storage_target_id es obligatorio")
		return
	}

	now := time.Now().UTC()
	jobID, _ := newID()
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		inst := st.PVE[instID]
		if inst == nil {
			return errNotFound("instancia Proxmox no encontrada")
		}
		if inst.AgentID == "" || !agentActive(st, inst.AgentID) {
			return errConflict("la instancia Proxmox no tiene un agente conectado")
		}
		tg := st.Storage[req.StorageTargetID]
		if tg == nil || !tg.Enabled {
			return errBadRequest("el destino de almacenamiento no existe o está deshabilitado")
		}
		retDays := req.RetentionDays
		if retDays == 0 {
			retDays = tg.RetentionDays
		}
		payload := contracts.BackupPVEHostJobPayload{
			InstanceID:      instID,
			StorageTargetID: req.StorageTargetID,
			RetentionDays:   retDays,
			IncludeSecrets:  req.IncludeSecrets,
			CustomPaths:     req.CustomPaths,
			ExcludePatterns: req.ExcludePatterns,
			AgePublicKey:    strings.TrimSpace(req.AgePublicKey),
			LocalCopyPath:   strings.TrimSpace(req.LocalCopyPath),
		}
		pj, _ := json.Marshal(payload)
		st.Jobs[jobID] = &store.Job{
			ID:          jobID,
			Type:        contracts.JobTypeBackupPVEHost,
			State:       store.JobPending,
			AgentID:     inst.AgentID,
			Trigger:     "manual",
			Payload:     pj,
			MaxAttempts: 1,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jobID, Kind: "state", State: store.JobPending, At: now})
		return nil
	})
	if err != nil {
		s.writeDomainErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

// handleProxmoxHostRestorePoints lista los puntos de restauración de
// configuración del host (Kind "pve_host") de una instancia Proxmox.
// GET /api/v1/admin/proxmox/instances/{id}/host/restore-points
func (s *Server) handleProxmoxHostRestorePoints(w http.ResponseWriter, r *http.Request, instID string) {
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	prefix := "pve/" + instID + "/host"
	items := []contracts.RestorePointView{}
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		for _, rp := range st.RestorePoints {
			if rp.Kind != "pve_host" || rp.SourcePath != prefix {
				continue
			}
			items = append(items, s.restorePointView(st, rp))
		}
		return nil
	})
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	writeJSON(w, http.StatusOK, contracts.VMRestorePointList{Items: items})
}

// handleProxmoxHostRestore encola RESTORE_PVE_HOST en modo SAFE (con
// DryRun y descifrado age opcionales) sobre la instancia destino.
// POST /api/v1/admin/proxmox/host/restore
func (s *Server) handleProxmoxHostRestore(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, _, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.PVEHostRestoreRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if strings.TrimSpace(req.TargetInstanceID) == "" || strings.TrimSpace(req.RestorePointID) == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "target_instance_id y restore_point_id son obligatorios")
		return
	}

	layers := req.Layers
	if !layers.UsersACLs && !layers.Firewall && !layers.Datacenter &&
		!layers.RemoteStorages && !layers.SDN && !layers.BackupJobs && !layers.StageSystemFiles {
		layers = contracts.DefaultPVEHostRestoreLayers()
	}

	now := time.Now().UTC()
	jobID, _ := newID()
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		inst := st.PVE[req.TargetInstanceID]
		if inst == nil {
			return errNotFound("instancia Proxmox destino no encontrada")
		}
		if inst.AgentID == "" || !agentActive(st, inst.AgentID) {
			return errConflict("la instancia Proxmox destino no tiene un agente conectado")
		}
		rp := st.RestorePoints[req.RestorePointID]
		if rp == nil || rp.Kind != "pve_host" {
			return errNotFound("punto de restauración de host no encontrado")
		}
		if tg := st.Storage[rp.TargetID]; tg == nil {
			return errBadRequest("el destino de almacenamiento del punto no existe")
		}

		payload := contracts.RestorePVEHostJobPayload{
			InstanceID:      req.TargetInstanceID,
			ManifestKey:     rp.SnapshotID,
			StorageTargetID: rp.TargetID,
			Layers:          layers,
			AgeSecretKey:    strings.TrimSpace(req.AgeSecretKey),
			DryRun:          req.DryRun,
		}
		pj, _ := json.Marshal(payload)
		st.Jobs[jobID] = &store.Job{
			ID:          jobID,
			Type:        contracts.JobTypeRestorePVEHost,
			State:       store.JobPending,
			AgentID:     inst.AgentID,
			Trigger:     "manual",
			Payload:     pj,
			MaxAttempts: 1,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jobID, Kind: "state", State: store.JobPending, At: now})
		return nil
	})
	if err != nil {
		s.writeDomainErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

// handleProxmoxHostPlans gestiona el CRUD y ejecución manual de planes cron
// de backup de configuración del host Proxmox (ProxSave).
//
//	GET    /api/v1/admin/proxmox/host-plans
//	POST   /api/v1/admin/proxmox/host-plans
//	PUT    /api/v1/admin/proxmox/host-plans/{id}
//	DELETE /api/v1/admin/proxmox/host-plans/{id}
//	POST   /api/v1/admin/proxmox/host-plans/{id}/run
func (s *Server) handleProxmoxHostPlans(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/proxmox/host-plans")
	rest = strings.TrimPrefix(rest, "/")
	parts := []string{}
	if rest != "" {
		parts = strings.Split(rest, "/")
	}

	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		s.listPVEHostPlans(w, r)
	case len(parts) == 0 && r.Method == http.MethodPost:
		s.createPVEHostPlan(w, r)
	case len(parts) == 1 && r.Method == http.MethodPut:
		s.updatePVEHostPlan(w, r, parts[0])
	case len(parts) == 1 && r.Method == http.MethodDelete:
		s.deletePVEHostPlan(w, r, parts[0])
	case len(parts) == 2 && parts[1] == "run" && r.Method == http.MethodPost:
		s.runPVEHostPlan(w, r, parts[0])
	default:
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "ruta no encontrada")
	}
}

func pveHostPlanView(st *store.State, p *store.PVEHostPlan) contracts.PVEHostPlanView {
	instName := ""
	if inst := st.PVE[p.InstanceID]; inst != nil {
		instName = inst.Name
	}
	return contracts.PVEHostPlanView{
		ID:              p.ID,
		Name:            p.Name,
		InstanceID:      p.InstanceID,
		InstanceName:    instName,
		StorageTargetID: p.StorageTargetID,
		ScheduleCron:    p.ScheduleCron,
		RetentionDays:   p.RetentionDays,
		IncludeSecrets:  p.IncludeSecrets,
		CustomPaths:     p.CustomPaths,
		ExcludePatterns: p.ExcludePatterns,
		AgePublicKey:    p.AgePublicKey,
		LocalCopyPath:   p.LocalCopyPath,
		Enabled:         p.Enabled,
		LastRunAt:       p.LastRunAt,
		LastJobID:       p.LastJobID,
		LastJobState:    p.LastJobState,
		CreatedAt:       p.CreatedAt,
		UpdatedAt:       p.UpdatedAt,
	}
}

func (s *Server) listPVEHostPlans(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	items := []contracts.PVEHostPlanView{}
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		for _, p := range st.PVEHostPlans {
			items = append(items, pveHostPlanView(st, p))
		}
		return nil
	})
	sort.Slice(items, func(i, j int) bool {
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	writeJSON(w, http.StatusOK, contracts.PVEHostPlanList{Items: items})
}

func (s *Server) createPVEHostPlan(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.PVEHostPlanRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.InstanceID) == "" ||
		strings.TrimSpace(req.StorageTargetID) == "" || strings.TrimSpace(req.ScheduleCron) == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "name, instance_id, storage_target_id y schedule_cron son obligatorios")
		return
	}
	sch, err := cron.Parse(req.ScheduleCron)
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "schedule_cron inválido: "+err.Error())
		return
	}

	now := time.Now().UTC()
	id, _ := newID()
	var view contracts.PVEHostPlanView
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		if st.PVE[req.InstanceID] == nil {
			return errNotFound("instancia Proxmox no encontrada")
		}
		if tg := st.Storage[req.StorageTargetID]; tg == nil || !tg.Enabled {
			return errBadRequest("el destino de almacenamiento no existe o está deshabilitado")
		}
		p := &store.PVEHostPlan{
			ID:              id,
			Name:            strings.TrimSpace(req.Name),
			InstanceID:      req.InstanceID,
			StorageTargetID: req.StorageTargetID,
			ScheduleCron:    strings.TrimSpace(req.ScheduleCron),
			RetentionDays:   req.RetentionDays,
			IncludeSecrets:  req.IncludeSecrets,
			CustomPaths:     req.CustomPaths,
			ExcludePatterns: req.ExcludePatterns,
			AgePublicKey:    strings.TrimSpace(req.AgePublicKey),
			LocalCopyPath:   strings.TrimSpace(req.LocalCopyPath),
			Enabled:         req.Enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if p.Enabled {
			p.NextRunAt = sch.Next(now)
		}
		st.PVEHostPlans[id] = p
		view = pveHostPlanView(st, p)
		return nil
	})
	if err != nil {
		s.writeDomainErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) updatePVEHostPlan(w http.ResponseWriter, r *http.Request, id string) {
	r, _, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.PVEHostPlanRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.InstanceID) == "" ||
		strings.TrimSpace(req.StorageTargetID) == "" || strings.TrimSpace(req.ScheduleCron) == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "name, instance_id, storage_target_id y schedule_cron son obligatorios")
		return
	}
	sch, err := cron.Parse(req.ScheduleCron)
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "schedule_cron inválido: "+err.Error())
		return
	}

	now := time.Now().UTC()
	var view contracts.PVEHostPlanView
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.PVEHostPlans[id]
		if p == nil {
			return errNotFound("plan de host Proxmox no encontrado")
		}
		if st.PVE[req.InstanceID] == nil {
			return errNotFound("instancia Proxmox no encontrada")
		}
		if tg := st.Storage[req.StorageTargetID]; tg == nil || !tg.Enabled {
			return errBadRequest("el destino de almacenamiento no existe o está deshabilitado")
		}
		p.Name = strings.TrimSpace(req.Name)
		p.InstanceID = req.InstanceID
		p.StorageTargetID = req.StorageTargetID
		p.ScheduleCron = strings.TrimSpace(req.ScheduleCron)
		p.RetentionDays = req.RetentionDays
		p.IncludeSecrets = req.IncludeSecrets
		p.CustomPaths = req.CustomPaths
		p.ExcludePatterns = req.ExcludePatterns
		p.AgePublicKey = strings.TrimSpace(req.AgePublicKey)
		p.LocalCopyPath = strings.TrimSpace(req.LocalCopyPath)
		p.Enabled = req.Enabled
		p.UpdatedAt = now
		if p.Enabled {
			p.NextRunAt = sch.Next(now)
		} else {
			p.NextRunAt = time.Time{}
		}
		view = pveHostPlanView(st, p)
		return nil
	})
	if err != nil {
		s.writeDomainErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) deletePVEHostPlan(w http.ResponseWriter, r *http.Request, id string) {
	r, _, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		if st.PVEHostPlans[id] == nil {
			return errNotFound("plan de host Proxmox no encontrado")
		}
		delete(st.PVEHostPlans, id)
		return nil
	})
	if err != nil {
		s.writeDomainErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runPVEHostPlan(w http.ResponseWriter, r *http.Request, id string) {
	r, _, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	now := time.Now().UTC()
	jobID, _ := newID()
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		p := st.PVEHostPlans[id]
		if p == nil {
			return errNotFound("plan de host Proxmox no encontrado")
		}
		inst := st.PVE[p.InstanceID]
		if inst == nil {
			return errNotFound("instancia Proxmox no encontrada")
		}
		if inst.AgentID == "" || !agentActive(st, inst.AgentID) {
			return errConflict("la instancia Proxmox no tiene un agente conectado")
		}
		tg := st.Storage[p.StorageTargetID]
		if tg == nil || !tg.Enabled {
			return errBadRequest("el destino de almacenamiento no existe o está deshabilitado")
		}
		retDays := p.RetentionDays
		if retDays == 0 {
			retDays = tg.RetentionDays
		}
		payload := contracts.BackupPVEHostJobPayload{
			InstanceID:      p.InstanceID,
			StorageTargetID: p.StorageTargetID,
			RetentionDays:   retDays,
			IncludeSecrets:  p.IncludeSecrets,
			CustomPaths:     p.CustomPaths,
			ExcludePatterns: p.ExcludePatterns,
			AgePublicKey:    p.AgePublicKey,
			LocalCopyPath:   p.LocalCopyPath,
		}
		pj, _ := json.Marshal(payload)
		st.Jobs[jobID] = &store.Job{
			ID:          jobID,
			Type:        contracts.JobTypeBackupPVEHost,
			State:       store.JobPending,
			AgentID:     inst.AgentID,
			PlanID:      p.ID,
			Trigger:     "manual",
			Payload:     pj,
			MaxAttempts: 1,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		st.AppendJobEvent(contracts.JobEvent{JobID: jobID, Kind: "state", State: store.JobPending, At: now})
		runAt := now
		p.LastRunAt = &runAt
		p.LastJobID = jobID
		p.LastJobState = store.JobPending
		p.UpdatedAt = now
		return nil
	})
	if err != nil {
		s.writeDomainErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, contracts.BackupResponse{JobID: jobID, State: store.JobPending})
}

type hostDomainErr struct {
	status int
	code   string
	msg    string
}

func (e hostDomainErr) Error() string { return e.msg }

func errNotFound(msg string) error {
	return hostDomainErr{status: http.StatusNotFound, code: "E_NOT_FOUND", msg: msg}
}

func errConflict(msg string) error {
	return hostDomainErr{status: http.StatusConflict, code: "E_CONFLICT", msg: msg}
}

func errBadRequest(msg string) error {
	return hostDomainErr{status: http.StatusBadRequest, code: "E_VALIDATION", msg: msg}
}

func (s *Server) writeDomainErr(w http.ResponseWriter, r *http.Request, err error) {
	switch e := err.(type) {
	case hostDomainErr:
		s.problem(w, r, e.status, e.code, e.msg)
	default:
		s.problem(w, r, http.StatusInternalServerError, "E_INTERNAL", err.Error())
	}
}
