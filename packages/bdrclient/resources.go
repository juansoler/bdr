package bdrclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/juansoler/bdr/packages/contracts"
)

// --- Salud y sistema ---

func (c *Client) Health(ctx context.Context) (*contracts.Health, error) {
	var out contracts.Health
	if err := c.Do(ctx, http.MethodGet, "/healthz", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SystemHealth(ctx context.Context) (*contracts.SystemHealth, error) {
	var out contracts.SystemHealth
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/system/health", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Summary(ctx context.Context) (*contracts.Summary, error) {
	var out contracts.Summary
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/summary", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateStatus(ctx context.Context) (*contracts.UpdateStatus, error) {
	var out contracts.UpdateStatus
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/system/update", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Agentes ---

func (c *Client) ListAgents(ctx context.Context) (*contracts.AgentList, error) {
	var out contracts.AgentList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/agents", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetAgent(ctx context.Context, id string) (*contracts.AgentDetail, error) {
	var out contracts.AgentDetail
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/agents/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TriggerAgentBackup(ctx context.Context, id string, req contracts.BackupRequest) (*contracts.BackupResponse, error) {
	var out contracts.BackupResponse
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(id)+"/backup", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SetAgentMaintenance(ctx context.Context, id string, req contracts.MaintenanceRequest) (*contracts.AgentView, error) {
	var out contracts.AgentView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(id)+"/maintenance", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpgradeAgent(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(id)+"/upgrade", nil, nil, nil)
}

func (c *Client) RevokeAgent(ctx context.Context, id, reason string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(id)+"/revoke", nil, contracts.RevokeRequest{Reason: reason}, nil)
}

func (c *Client) DeleteAgent(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(id)+"/delete", nil, nil, nil)
}

func (c *Client) ReconnectToken(ctx context.Context, id string) (*contracts.ReconnectTokenResponse, error) {
	var out contracts.ReconnectTokenResponse
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(id)+"/reconnect-token", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AgentEffectivePlans(ctx context.Context, id string) (*contracts.EffectivePlanList, error) {
	var out contracts.EffectivePlanList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/agents/"+url.PathEscape(id)+"/effective-plans", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AgentInventory(ctx context.Context, id string) (*contracts.InventoryHistory, error) {
	var out contracts.InventoryHistory
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/agents/"+url.PathEscape(id)+"/inventory", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateInstaller(ctx context.Context, req contracts.InstallerRequest) (*contracts.InstallerResponse, error) {
	var out contracts.InstallerResponse
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/installers", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Grupos ---

func (c *Client) ListGroups(ctx context.Context) (*contracts.GroupList, error) {
	var out contracts.GroupList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/groups", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetGroup(ctx context.Context, id string) (*contracts.GroupView, error) {
	var out contracts.GroupView
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/groups/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateGroup(ctx context.Context, req contracts.GroupRequest) (*contracts.GroupView, error) {
	var out contracts.GroupView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/groups", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateGroup(ctx context.Context, id string, req contracts.GroupRequest) (*contracts.GroupView, error) {
	var out contracts.GroupView
	if err := c.Do(ctx, http.MethodPatch, "/api/v1/admin/groups/"+url.PathEscape(id), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteGroup(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/groups/"+url.PathEscape(id), nil, nil, nil)
}

func (c *Client) ListGroupMembers(ctx context.Context, id string) (*contracts.AgentList, error) {
	var out contracts.AgentList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/groups/"+url.PathEscape(id)+"/members", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AddGroupMember(ctx context.Context, groupID, agentID string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/groups/"+url.PathEscape(groupID)+"/members", nil,
		contracts.GroupMemberRequest{AgentID: agentID}, nil)
}

func (c *Client) RemoveGroupMember(ctx context.Context, groupID, agentID string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/groups/"+url.PathEscape(groupID)+"/members/"+url.PathEscape(agentID), nil, nil, nil)
}

func (c *Client) SetGroupMaintenance(ctx context.Context, id string, req contracts.MaintenanceRequest) (*contracts.GroupView, error) {
	var out contracts.GroupView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/groups/"+url.PathEscape(id)+"/maintenance", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Planes ---

func (c *Client) ListPlans(ctx context.Context) (*contracts.PlanList, error) {
	var out contracts.PlanList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/backup-plans", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetPlan(ctx context.Context, id string) (*contracts.PlanView, error) {
	var out contracts.PlanView
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/backup-plans/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreatePlan(ctx context.Context, req contracts.PlanRequest) (*contracts.PlanView, error) {
	var out contracts.PlanView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/backup-plans", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdatePlan(ctx context.Context, id string, req contracts.PlanRequest) (*contracts.PlanView, error) {
	var out contracts.PlanView
	if err := c.Do(ctx, http.MethodPatch, "/api/v1/admin/backup-plans/"+url.PathEscape(id), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeletePlan(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/backup-plans/"+url.PathEscape(id), nil, nil, nil)
}

func (c *Client) ValidatePlan(ctx context.Context, id string) (*contracts.PlanValidation, error) {
	var out contracts.PlanValidation
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/backup-plans/"+url.PathEscape(id)+"/validate", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListPlanAssignments(ctx context.Context, planID string) (*contracts.AssignmentList, error) {
	var out contracts.AssignmentList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/backup-plans/"+url.PathEscape(planID)+"/assignments", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreatePlanAssignment(ctx context.Context, planID string, req contracts.AssignmentRequest) (*contracts.AssignmentView, error) {
	var out contracts.AssignmentView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/backup-plans/"+url.PathEscape(planID)+"/assignments", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeletePlanAssignment(ctx context.Context, planID, assignmentID string) error {
	return c.Do(ctx, http.MethodDelete,
		"/api/v1/admin/backup-plans/"+url.PathEscape(planID)+"/assignments/"+url.PathEscape(assignmentID), nil, nil, nil)
}

// --- Jobs ---

type JobFilter struct {
	AgentID string
	State   string
	PlanID  string
	Limit   int
	Cursor  string
}

func (c *Client) ListJobs(ctx context.Context, f JobFilter) (*contracts.JobList, error) {
	q := url.Values{}
	if f.AgentID != "" {
		q.Set("agent_id", f.AgentID)
	}
	if f.State != "" {
		q.Set("state", f.State)
	}
	if f.PlanID != "" {
		q.Set("plan_id", f.PlanID)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	var out contracts.JobList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/jobs", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetJob(ctx context.Context, id string) (*contracts.JobView, error) {
	var out contracts.JobView
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/jobs/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetJobEvents(ctx context.Context, id string, after int) (*contracts.JobEventList, error) {
	q := url.Values{}
	if after > 0 {
		q.Set("after", strconv.Itoa(after))
	}
	var out contracts.JobEventList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/jobs/"+url.PathEscape(id)+"/events", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CancelJob(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/jobs/"+url.PathEscape(id)+"/cancel", nil, nil, nil)
}

func (c *Client) RetryJob(ctx context.Context, id string) (*contracts.BackupResponse, error) {
	var out contracts.BackupResponse
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/jobs/"+url.PathEscape(id)+"/retry", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Restore Points & File Restore ---

type RestorePointFilter struct {
	AgentID string
	Kind    string
	Limit   int
}

func (c *Client) ListRestorePoints(ctx context.Context, f RestorePointFilter) (*contracts.RestorePointList, error) {
	q := url.Values{}
	if f.AgentID != "" {
		q.Set("agent_id", f.AgentID)
	}
	if f.Kind != "" {
		q.Set("kind", f.Kind)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	var out contracts.RestorePointList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/restore-points", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetRestorePoint(ctx context.Context, id string) (*contracts.RestorePointView, error) {
	var out contracts.RestorePointView
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/restore-points/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) VerifyRestorePoint(ctx context.Context, id string, req contracts.VerifyRequest) (*contracts.BackupResponse, error) {
	var out contracts.BackupResponse
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/restore-points/"+url.PathEscape(id)+"/verify", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteRestorePoint(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/restore-points/"+url.PathEscape(id), nil, nil, nil)
}

func (c *Client) ListRestorePointFiles(ctx context.Context, id, path string) (*contracts.FileListing, error) {
	q := url.Values{}
	if path != "" {
		q.Set("path", path)
	}
	var out contracts.FileListing
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/restore-points/"+url.PathEscape(id)+"/files", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SearchRestorePointFiles(ctx context.Context, id, query, path string) (*contracts.FileSearchResult, error) {
	q := url.Values{}
	q.Set("q", query)
	if path != "" {
		q.Set("path", path)
	}
	var out contracts.FileSearchResult
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/restore-points/"+url.PathEscape(id)+"/files/search", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RestoreFiles(ctx context.Context, req contracts.FileRestoreRequest) (*contracts.RestoreResponse, error) {
	var out contracts.RestoreResponse
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/restores/files", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Alertas ---

func (c *Client) ListAlerts(ctx context.Context, state string) (*contracts.AlertList, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	var out contracts.AlertList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/alerts", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AckAlert(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/alerts/"+url.PathEscape(id)+"/ack", nil, nil, nil)
}

func (c *Client) ResolveAlert(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/alerts/"+url.PathEscape(id)+"/resolve", nil, nil, nil)
}

// --- Almacenamiento y Repositorios ---

func (c *Client) ListStorageTargets(ctx context.Context) (*contracts.StorageTargetList, error) {
	var out contracts.StorageTargetList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/storage/targets", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateStorageTarget(ctx context.Context, req contracts.StorageTargetRequest) (*contracts.StorageTargetView, error) {
	var out contracts.StorageTargetView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/storage/targets", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteStorageTarget(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/storage/targets/"+url.PathEscape(id), nil, nil, nil)
}

func (c *Client) VerifyStorageTarget(ctx context.Context, id string) (map[string]any, error) {
	var out map[string]any
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/storage/targets/"+url.PathEscape(id)+"/verify", nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) SyncStorageTarget(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/storage/targets/"+url.PathEscape(id)+"/sync", nil, nil, nil)
}

func (c *Client) ListRepositories(ctx context.Context) (*contracts.RepositoryList, error) {
	var out contracts.RepositoryList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/repositories", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Tokens de API (admin) ---

func (c *Client) ListAPITokens(ctx context.Context) (*contracts.APITokenList, error) {
	var out contracts.APITokenList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/api-tokens", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateAPIToken(ctx context.Context, req contracts.APITokenRequest) (*contracts.APITokenCreated, error) {
	var out contracts.APITokenCreated
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/api-tokens", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RevokeAPIToken(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/api-tokens/"+url.PathEscape(id), nil, nil, nil)
}

// --- Auditoría y Configuración ---

func (c *Client) ListAudit(ctx context.Context, action string, limit int) (*contracts.AuditList, error) {
	q := url.Values{}
	if action != "" {
		q.Set("action", action)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out contracts.AuditList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/audit", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) VerifyAudit(ctx context.Context) (*contracts.AuditVerify, error) {
	var out contracts.AuditVerify
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/audit/verify", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ExportConfig(ctx context.Context) (json.RawMessage, error) {
	raw, err := c.DoRaw(ctx, http.MethodGet, "/api/v1/admin/config/backup", nil, nil)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw.Body), nil
}

func (c *Client) ImportConfig(ctx context.Context, snapshot json.RawMessage) (map[string]any, error) {
	var out map[string]any
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/config/restore", nil, snapshot, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// --- Terminal remota ---

func (c *Client) AgentTerminalCapabilities(ctx context.Context, agentID string) (*contracts.TerminalCapabilities, error) {
	var out contracts.TerminalCapabilities
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/agents/"+url.PathEscape(agentID)+"/terminal", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateTerminalSession(ctx context.Context, agentID string, req contracts.CreateTerminalSessionRequest) (*contracts.TerminalSessionView, error) {
	var out contracts.TerminalSessionView
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/agents/"+url.PathEscape(agentID)+"/terminal/sessions", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListTerminalSessions(ctx context.Context) (*contracts.TerminalSessionList, error) {
	var out contracts.TerminalSessionList
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/terminal/sessions", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CloseTerminalSession(ctx context.Context, sessionID, reason string) error {
	q := url.Values{}
	if reason != "" {
		q.Set("reason", reason)
	}
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/terminal/sessions/"+url.PathEscape(sessionID)+"/close", q, nil, nil)
}
