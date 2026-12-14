package control

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

const maxMaintenanceMinutes = 30 * 24 * 60 // 30 días

// agentInMaintenance indica si el equipo tiene modo mantenimiento vigente
// (directo o heredado de cualquiera de sus grupos ancestros). Devuelve el
// instante más lejano y su motivo.
func (s *Server) agentInMaintenance(st *store.State, agentID string, now time.Time) (bool, *time.Time, string) {
	a := st.Agents[agentID]
	if a == nil {
		return false, nil, ""
	}
	var until *time.Time
	var reason string
	if a.MaintenanceUntil != nil && now.Before(*a.MaintenanceUntil) {
		t := *a.MaintenanceUntil
		until = &t
		reason = a.MaintenanceReason
	}
	for gid := range membership(st, agentID) {
		g := st.Groups[gid]
		if g == nil || g.MaintenanceUntil == nil || !now.Before(*g.MaintenanceUntil) {
			continue
		}
		if until == nil || g.MaintenanceUntil.After(*until) {
			t := *g.MaintenanceUntil
			until = &t
			if g.MaintenanceReason != "" {
				reason = g.Name + ": " + g.MaintenanceReason
			} else {
				reason = "Grupo " + g.Name
			}
		}
	}
	return until != nil, until, reason
}

func rpRefTime(rp *store.RestorePoint) time.Time {
	if !rp.EndTime.IsZero() {
		return rp.EndTime
	}
	return rp.CreatedAt
}

// agentEnabledPlans devuelve los planes habilitados asignados directa o
// indirectamente al agente, sin construir vistas completas.
func agentEnabledPlans(st *store.State, agentID string) []*store.Plan {
	groups := membership(st, agentID)
	seen := map[string]bool{}
	var out []*store.Plan
	for _, as := range st.Assignments {
		if !as.Enabled {
			continue
		}
		p := st.Plans[as.PlanID]
		if p == nil || !p.Enabled || seen[p.ID] {
			continue
		}
		match := (as.TargetType == contracts.TargetAgent && as.TargetID == agentID) ||
			(as.TargetType == contracts.TargetGroup && groups[as.TargetID])
		if match {
			seen[p.ID] = true
			out = append(out, p)
		}
	}
	return out
}

// agentRPOStatus evalúa si un equipo cumple el RPO de sus planes activos.
// Si tiene planes habilitados con RPOHours > 0:
//   - protected = todos esos planes tienen un RestorePoint válido dentro de RPOHours.
//   - breachedPlans = planes cuyo último RP supera RPOHours (o sin RP tras el periodo de gracia).
//
// Si no tiene planes con RPOHours > 0, cae al criterio clásico: al menos un RP válido no expirado.
func (s *Server) agentRPOStatus(st *store.State, a *store.Agent, now time.Time) (protected bool, breachedPlans []*store.Plan) {
	if a == nil || a.RevokedAt != nil {
		return false, nil
	}
	plans := agentEnabledPlans(st, a.ID)
	var rpoPlans []*store.Plan
	for _, p := range plans {
		if p.RPOHours > 0 {
			rpoPlans = append(rpoPlans, p)
		}
	}
	if len(rpoPlans) == 0 {
		for _, rp := range st.RestorePoints {
			if rp.AgentID == a.ID && rp.ExpiredAt == nil && rp.ErrorCount == 0 {
				return true, nil
			}
		}
		return false, nil
	}

	// Último RP válido por plan para este agente.
	latestByPlan := map[string]*store.RestorePoint{}
	for _, rp := range st.RestorePoints {
		if rp.AgentID != a.ID || rp.ExpiredAt != nil || rp.ErrorCount != 0 || rp.PlanID == "" {
			continue
		}
		if cur := latestByPlan[rp.PlanID]; cur == nil || rpRefTime(rp).After(rpRefTime(cur)) {
			latestByPlan[rp.PlanID] = rp
		}
	}

	allOK := true
	for _, p := range rpoPlans {
		limit := time.Duration(p.RPOHours) * time.Hour
		last := latestByPlan[p.ID]
		if last != nil && now.Sub(rpRefTime(last)) <= limit {
			continue
		}
		allOK = false
		grace := a.EnrolledAt
		if p.CreatedAt.After(grace) {
			grace = p.CreatedAt
		}
		if last != nil || now.Sub(grace) > limit {
			breachedPlans = append(breachedPlans, p)
		}
	}
	return allOK, breachedPlans
}

// evaluateRPOAlerts emite alertas rpo_breached para planes fuera de ventana
// (salvo equipos en modo mantenimiento) y auto-resuelve las alertas cuando
// entra un snapshot válido o el equipo pasa a mantenimiento.
func (s *Server) evaluateRPOAlerts(ctx context.Context, now time.Time) {
	var toRaise []notifPayload
	var toResolve []string

	err := s.Store.View(ctx, func(st *store.State) error {
		activeBreachKeys := map[string]bool{}
		for _, a := range st.Agents {
			if a.RevokedAt != nil {
				continue
			}
			inMaint, _, _ := s.agentInMaintenance(st, a.ID, now)
			if inMaint {
				continue
			}
			_, breached := s.agentRPOStatus(st, a, now)
			for _, p := range breached {
				key := "rpo-breached:" + p.ID + ":" + a.ID
				activeBreachKeys[key] = true
				toRaise = append(toRaise, notifPayload{
					Key:      key,
					Kind:     "rpo_breached",
					Severity: contracts.SeverityHigh,
					Title:    fmt.Sprintf("RPO incumplido en %s (%s)", a.Hostname, p.Name),
					Detail:   fmt.Sprintf("Sin copia válida dentro del objetivo RPO de %d h", p.RPOHours),
					AgentID:  a.ID,
					PlanID:   p.ID,
				})
			}
		}
		for _, p := range st.VMwarePlans {
			if !p.Enabled || p.RPOHours <= 0 {
				continue
			}
			inst := st.VMware[p.InstanceID]
			if inst == nil || inst.AgentID == "" {
				continue
			}
			if inMaint, _, _ := s.agentInMaintenance(st, inst.AgentID, now); inMaint {
				continue
			}
			var last *store.RestorePoint
			for _, rp := range st.RestorePoints {
				if rp.Kind != "vmware" || rp.VMware == nil || rp.ExpiredAt != nil || rp.ErrorCount != 0 {
					continue
				}
				if rp.VMware.InstanceID != p.InstanceID || rp.VMware.VMMoRef != p.VMMoRef {
					continue
				}
				if last == nil || rpRefTime(rp).After(rpRefTime(last)) {
					last = rp
				}
			}
			limit := time.Duration(p.RPOHours) * time.Hour
			if last != nil && now.Sub(rpRefTime(last)) <= limit {
				continue
			}
			grace := p.CreatedAt
			if last == nil && now.Sub(grace) <= limit {
				continue // aún en periodo de gracia
			}
			key := "rpo-breached:vmw:" + p.ID
			activeBreachKeys[key] = true
			agentID := ""
			if a := st.Agents[inst.AgentID]; a != nil {
				agentID = a.ID
			}
			toRaise = append(toRaise, notifPayload{
				Key:      key,
				Kind:     "rpo_breached",
				Severity: contracts.SeverityHigh,
				Title:    fmt.Sprintf("RPO incumplido en VM %s (%s)", p.VMName, inst.Name),
				Detail:   fmt.Sprintf("Sin copia VMware válida dentro del objetivo RPO de %d h", p.RPOHours),
				AgentID:  agentID,
			})
		}
		for _, al := range st.Alerts {
			if al.Kind != "rpo_breached" || al.State == contracts.AlertResolved {
				continue
			}
			if !activeBreachKeys[al.Key] {
				toResolve = append(toResolve, al.ID)
			}
		}
		return nil
	})
	if err != nil {
		return
	}

	for _, p := range toRaise {
		s.raiseAlert(p)
	}
	for _, id := range toResolve {
		_ = s.Store.Update(ctx, func(st *store.State) error {
			if al := st.Alerts[id]; al != nil && al.State != contracts.AlertResolved {
				al.State = contracts.AlertResolved
				al.ResolvedBy = "system"
				t := now
				al.ResolvedAt = &t
			}
			return nil
		})
	}
}

// agentMaintenance activa o desactiva el modo mantenimiento de un equipo.
// POST /api/v1/admin/agents/{id}/maintenance
func (s *Server) agentMaintenance(w http.ResponseWriter, r *http.Request, agentID string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, actor, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.MaintenanceRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if req.DurationMinutes > maxMaintenanceMinutes {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "duration_minutes no puede superar 30 días")
		return
	}
	now := s.Now().UTC()
	var view contracts.AgentView
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		a := st.Agents[agentID]
		if a == nil {
			return store.ErrNotFound
		}
		if req.DurationMinutes <= 0 {
			a.MaintenanceUntil = nil
			a.MaintenanceReason = ""
		} else {
			until := now.Add(time.Duration(req.DurationMinutes) * time.Minute)
			a.MaintenanceUntil = &until
			a.MaintenanceReason = strings.TrimSpace(req.Reason)
		}
		view = s.agentView(st, a, now)
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Equipo no encontrado")
			return
		}
		s.internalError(w, r, err)
		return
	}
	action := "agent.maintenance.set"
	if req.DurationMinutes <= 0 {
		action = "agent.maintenance.cleared"
	}
	s.audit(r, actor, action, "agent", agentID, "ok", map[string]string{
		"reason": strings.TrimSpace(req.Reason),
	})
	writeJSON(w, http.StatusOK, view)
}

// groupMaintenance activa o desactiva el modo mantenimiento de un grupo.
// POST /api/v1/admin/groups/{id}/maintenance
func (s *Server) groupMaintenance(w http.ResponseWriter, r *http.Request, groupID string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, actor, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.MaintenanceRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if req.DurationMinutes > maxMaintenanceMinutes {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "duration_minutes no puede superar 30 días")
		return
	}
	now := s.Now().UTC()
	var view contracts.GroupView
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		g := st.Groups[groupID]
		if g == nil {
			return store.ErrNotFound
		}
		if req.DurationMinutes <= 0 {
			g.MaintenanceUntil = nil
			g.MaintenanceReason = ""
		} else {
			until := now.Add(time.Duration(req.DurationMinutes) * time.Minute)
			g.MaintenanceUntil = &until
			g.MaintenanceReason = strings.TrimSpace(req.Reason)
		}
		g.UpdatedAt = now
		view = s.groupView(st, g)
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Grupo no encontrado")
			return
		}
		s.internalError(w, r, err)
		return
	}
	action := "group.maintenance.set"
	if req.DurationMinutes <= 0 {
		action = "group.maintenance.cleared"
	}
	s.audit(r, actor, action, "group", groupID, "ok", map[string]string{
		"reason": strings.TrimSpace(req.Reason),
	})
	writeJSON(w, http.StatusOK, view)
}
