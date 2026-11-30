package control

import (
	"fmt"
	"sort"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

const (
	anomalyMinBaseline    = 5
	anomalyFileDropRatio  = 0.40 // > 40 % menos archivos que la mediana
	anomalySizeJumpFactor = 3.0  // > 3x tamaño respecto a la mediana
	anomalyMinSizeBytes   = 1 << 20
)

func medianInt64(vals []int64) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int64(nil), vals...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}

// evaluateBackupAnomaly compara el nuevo RestorePoint contra la línea base
// histórica del mismo (AgentID, PlanID). Si detecta una caída brusca de
// archivos (>40 %) o un salto anómalo de tamaño (>3x), emite una alerta
// crítica backup_anomaly y protege con PinProtected los últimos snapshots
// sanos previos para que la retención no los purgue.
func (s *Server) evaluateBackupAnomaly(st *store.State, rp *store.RestorePoint, now time.Time) *notifPayload {
	if rp == nil || rp.ErrorCount != 0 || rp.PlanID == "" {
		return nil
	}
	var history []*store.RestorePoint
	for _, prev := range st.RestorePoints {
		if prev.ID == rp.ID || prev.AgentID != rp.AgentID || prev.PlanID != rp.PlanID {
			continue
		}
		if prev.ExpiredAt != nil || prev.ErrorCount != 0 {
			continue
		}
		history = append(history, prev)
	}
	if len(history) < anomalyMinBaseline {
		return nil
	}
	sort.Slice(history, func(i, j int) bool { return rpRefTime(history[i]).After(rpRefTime(history[j])) })

	window := history
	if len(window) > 10 {
		window = window[:10]
	}
	var filesVals, sizeVals []int64
	for _, h := range window {
		if h.Files > 0 {
			filesVals = append(filesVals, h.Files)
		}
		if h.SizeBytes > 0 {
			sizeVals = append(sizeVals, h.SizeBytes)
		}
	}

	medFiles := medianInt64(filesVals)
	medSize := medianInt64(sizeVals)

	var reason string
	if medFiles >= 20 && float64(rp.Files) < float64(medFiles)*(1.0-anomalyFileDropRatio) {
		dropPct := int((1.0 - float64(rp.Files)/float64(medFiles)) * 100)
		reason = fmt.Sprintf("caída brusca de archivos (%d vs mediana %d, -%d%%)", rp.Files, medFiles, dropPct)
	} else if medSize >= anomalyMinSizeBytes && float64(rp.SizeBytes) > float64(medSize)*anomalySizeJumpFactor {
		factor := float64(rp.SizeBytes) / float64(medSize)
		reason = fmt.Sprintf("salto anómalo de tamaño (%.1fx respecto a la mediana)", factor)
	}
	if reason == "" {
		return nil
	}

	// Proteger los últimos snapshots sanos previos frente a purga/retención.
	pinCount := 5
	if len(history) < pinCount {
		pinCount = len(history)
	}
	for i := 0; i < pinCount; i++ {
		history[i].PinProtected = true
	}

	hostname := rp.AgentID
	if a := st.Agents[rp.AgentID]; a != nil && a.Hostname != "" {
		hostname = a.Hostname
	}
	key := "backup-anomaly:" + rp.PlanID + ":" + rp.AgentID
	id, _ := newID()
	detail := "Posible cifrado masivo o borrado accidental: " + reason + ". Snapshots sanos previos protegidos contra purga."
	if existing := st.AlertByKey(key); existing != nil {
		existing.Count++
		existing.LastAt = now
		existing.Detail = detail
		existing.JobID = rp.JobID
		return nil
	}
	al := &store.Alert{
		ID: id, Key: key, Kind: "backup_anomaly", Severity: contracts.SeverityCritical,
		State: contracts.AlertOpen, Title: "Anomalía en backup de " + hostname,
		Detail: detail, AgentID: rp.AgentID, PlanID: rp.PlanID, JobID: rp.JobID,
		Count: 1, FirstAt: now, LastAt: now, NotifiedAt: &now,
	}
	st.Alerts[id] = al
	return &notifPayload{
		Key: key, Kind: "backup_anomaly", Severity: contracts.SeverityCritical,
		Title: al.Title, Detail: detail, AgentID: rp.AgentID, PlanID: rp.PlanID, JobID: rp.JobID,
	}
}
