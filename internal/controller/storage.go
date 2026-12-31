package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// StorageMaintenanceInterval is how often the controller compacts retained
// rows and resamples the database size. Both are timer work: a size probe
// walks the whole database and a sweep deletes, so neither belongs on a
// request path.
const StorageMaintenanceInterval = time.Hour

// safety: the report goes to a log line per team, so it names the teams worth
// reading about rather than every team that stored a byte.
const storageReportTeams = 10

// safety: the health route reads the last size probe rather than taking one,
// because a size walk on a request path is what this field exists to avoid.
type storageSample struct {
	mu      sync.RWMutex
	size    store.DatabaseSize
	alarm   bool
	limit   int64
	sampled bool
}

func (s *storageSample) set(size store.DatabaseSize, limit int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.size, s.limit, s.sampled = size, limit, true
	s.alarm = limit > 0 && size.TotalBytes > limit
}

func (s *storageSample) read() (store.DatabaseSize, int64, bool, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.size, s.limit, s.alarm, s.sampled
}

// safety: health says only whether the alarm stands; sizes and table names go
// to the admin storage route.
func (s *Server) storageHealth() map[string]any {
	_, _, alarm, sampled := s.storage.read()
	return map[string]any{"sampled": sampled, "alarm": alarm}
}

// MaintainStorage runs one compaction and size-sample pass immediately.
// ServeWith keeps this on a timer; a process that serves Handler directly
// owns no timer of its own and calls this to keep the sample fresh.
func (s *Server) MaintainStorage(ctx context.Context) { s.maintainStorage(ctx) }

// safety: compaction deletes and a size probe walks the database, so both run
// on this timer and neither runs on a request.
func (s *Server) runStorageMaintenance(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = StorageMaintenanceInterval
	}
	s.maintainStorage(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.maintainStorage(ctx)
		}
	}
}

func (s *Server) maintainStorage(ctx context.Context) {
	s.seedCloudRetention(ctx)
	settings, err := s.operator.StorageSettings(ctx)
	if err != nil {
		s.logger.Error("storage settings read failed", "err", err)
		return
	}
	s.maintainRetainedData(ctx)
	if err := s.operator.RefreshPlannerStatistics(ctx); err != nil {
		s.logger.Error("planner statistics refresh failed", "err", err)
	}
	size, err := s.operator.DatabaseSize(ctx)
	if err != nil {
		s.logger.Error("database size probe failed", "err", err)
		return
	}
	s.storage.set(size, settings.DatabaseAlarmBytes)
	if settings.DatabaseAlarmBytes > 0 && size.TotalBytes > settings.DatabaseAlarmBytes {
		s.logger.Warn("database is larger than its alarm size",
			"total_bytes", size.TotalBytes, "alarm_bytes", settings.DatabaseAlarmBytes,
			"retention_on", settings.RetentionOn())
	}
	s.reportLargestTeams(ctx, settings)
}

func (s *Server) maintainRetainedData(ctx context.Context) {
	operator := s.operator
	if _, err := operator.PruneEgressUsage(ctx); err != nil {
		s.logger.Error("egress usage prune failed", "err", err)
		return
	}
	retained, err := operator.MaintainRetention(ctx, store.RetentionRequest{Limit: 5000})
	if err != nil {
		s.logger.Error("storage retention failed", "err", err)
		return
	}
	if retained.Metrics > 0 || retained.Records > 0 || retained.Invitations > 0 || retained.Sessions > 0 || retained.AuditEvents > 0 {
		s.logger.Info("expired retained data", "metrics", retained.Metrics, "records", retained.Records, "invitations", retained.Invitations, "sessions", retained.Sessions, "audit_events", retained.AuditEvents)
	}
	if _, err := operator.SealAbandonedLogStreams(ctx, 5000); err != nil {
		s.logger.Error("seal abandoned log streams failed", "err", err)
		return
	}
	if err := s.maintainDataObjects(ctx); err != nil {
		s.logger.Error("data storage maintenance failed", "err", err)
	}
	if !s.deployment.Metering() {
		return
	}
	billed, err := operator.ChargeRetainedStorage(ctx)
	if err != nil {
		s.logger.Error("charging retained storage failed", "err", err)
		return
	}
	for _, charge := range billed.Charges {
		s.logger.Info("charged retained storage",
			"team", charge.Team, "bytes", charge.StorageBytes,
			"seconds", charge.Seconds, "amount_micro", charge.AmountMicro)
	}
}

func (s *Server) reportLargestTeams(ctx context.Context, settings store.StorageSettings) {
	if settings.DefaultTier == "" {
		quotas, err := s.operator.ListStorageQuotas(ctx)
		if err != nil {
			s.logger.Error("storage quota list failed", "err", err)
			return
		}
		if len(quotas) == 0 {
			return
		}
	}
	month := store.StorageMonth(time.Now().UTC())
	top, err := s.operator.TopStorageTeams(ctx, month, storageReportTeams)
	if err != nil {
		s.logger.Error("largest-teams report failed", "err", err)
		return
	}
	for _, team := range top {
		s.logger.Info("storage by team",
			"month", month, "team", team.Team,
			"bytes", team.Bytes, "objects", team.Objects)
	}
}

type storageQuotaJSON struct {
	Team                  store.Team `json:"team"`
	Tier                  string     `json:"tier,omitempty"`
	MaxBytesPerRun        int64      `json:"max_bytes_per_run"`
	MaxBytesPerMonth      int64      `json:"max_bytes_per_month"`
	MaxObjectsPerRun      int64      `json:"max_objects_per_run"`
	StorageAllowanceBytes int64      `json:"storage_allowance_bytes"`
}

type storageAllowanceJSON struct {
	StorageAllowanceBytes int64 `json:"storage_allowance_bytes"`
}

// safety: the quota route replaces every limit the body leaves out, so the
// allowance is not one of the fields it takes; its own route is the only
// writer and a quota rewrite cannot drop what a team asked to keep.
type setStorageQuotaJSON struct {
	Tier             string `json:"tier,omitempty"`
	MaxBytesPerRun   int64  `json:"max_bytes_per_run"`
	MaxBytesPerMonth int64  `json:"max_bytes_per_month"`
	MaxObjectsPerRun int64  `json:"max_objects_per_run"`
}

type storageUsageJSON struct {
	Month        string `json:"month"`
	MonthBytes   int64  `json:"month_bytes"`
	MonthObjects int64  `json:"month_objects"`
	// safety: historical usage survives deletion, so retained bytes come from committed inventory.
	RetainedBytes int64 `json:"retained_bytes"`
}

type storageTeamJSON struct {
	Team    store.Team `json:"team"`
	Bytes   int64      `json:"bytes"`
	Objects int64      `json:"objects"`
}

type storageSettingsJSON = controllerwire.StorageSettings

type storageStateJSON struct {
	Settings storageSettingsJSON `json:"settings"`
	Quota    storageQuotaJSON    `json:"quota"`
	Usage    storageUsageJSON    `json:"usage"`
	Database *store.DatabaseSize `json:"database,omitempty"`
	Alarm    bool                `json:"alarm"`
	Quotas   []storageQuotaJSON  `json:"quotas,omitempty"`
	Teams    []storageTeamJSON   `json:"largest_teams,omitempty"`
	Team     *teamStandingJSON   `json:"team,omitempty"`
}

func (s *Server) handleStorageShow(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	ctx := r.Context()
	settings, err := s.operator.StorageSettings(ctx)
	if err != nil {
		return engineLookupError(err)
	}
	tenant, err := s.reportingTenant(r, a)
	if err != nil {
		return engineLookupError(err)
	}
	quota, err := tenant.StorageQuota(ctx)
	if err != nil {
		return engineLookupError(err)
	}
	month := store.StorageMonth(time.Now().UTC())
	usage, err := tenant.StorageUsageFor(ctx, "", month)
	if err != nil {
		return engineLookupError(err)
	}
	retained, err := tenant.StorageRetainedBytes(ctx)
	if err != nil {
		return engineLookupError(err)
	}
	_, _, alarm, _ := s.storage.read()
	out := storageStateJSON{
		Settings: storageSettingsToJSON(settings),
		Quota:    storageQuotaToJSON(quota),
		Usage: storageUsageJSON{
			Month: usage.Month, MonthBytes: usage.MonthBytes, MonthObjects: usage.MonthObjects,
			RetainedBytes: retained,
		},
		Alarm: alarm,
	}
	if out.Team, err = s.teamStorageStanding(r, tenant.Team()); err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) appendAdminStorage(ctx context.Context, out *storageStateJSON, month string) error {
	quotas, err := s.operatorSettings.ListStorageQuotas(ctx)
	if err != nil {
		return err
	}
	for _, q := range quotas {
		out.Quotas = append(out.Quotas, storageQuotaToJSON(q))
	}
	teams, err := s.operatorSettings.TopStorageTeams(ctx, month, storageReportTeams)
	if err != nil {
		return err
	}
	for _, team := range teams {
		out.Teams = append(out.Teams, storageTeamJSON{
			Team: team.Team, Bytes: team.Bytes, Objects: team.Objects,
		})
	}
	return nil
}

func (s *Server) handleSetStorageSettings(w http.ResponseWriter, r *http.Request, authorized capability.Authorized) error {
	peer := authorized.Access.Credential == capability.CredentialLocalPeer
	if peer {
		if s.deployment.MultiTeam() {
			return capability.RequiredAuthority(hosterr.ReasonMissingGrant, []capability.Grant{capability.OperatorObjectStore}, []capability.Grant{capability.OperatorConsole})
		}
		if _, ok := localhostwire.LocalSocketPeer(r.Context()); !ok {
			return hosterr.Authorization(hosterr.ReasonBinding, "local retention updates require the local API socket")
		}
	}
	var body struct {
		RunRetentionDays        storageReplacementField[*int64] `json:"run_retention_days"`
		NodeMetricRetentionDays storageReplacementField[*int64] `json:"node_metric_retention_days"`
		AuditRetentionDays      storageReplacementField[int64]  `json:"audit_retention_days"`
		DatabaseAlarmBytes      storageReplacementField[int64]  `json:"database_alarm_bytes"`
		DefaultTier             storageReplacementField[string] `json:"default_tier"`
		Retention               json.RawMessage                 `json:"retention"`
	}
	if err := decodeJSON(r, &body); err != nil {
		return &apierr.Error{Code: apierr.BadRequest, Message: "invalid storage settings request"}
	}
	hasReplacementFields := body.AuditRetentionDays.present || body.DatabaseAlarmBytes.present || body.DefaultTier.present
	if peer && hasReplacementFields {
		return &apierr.Error{Code: apierr.BadRequest, Message: "local owners can change only run and node metric retention"}
	}
	if body.Retention != nil {
		var update controllerwire.StorageRetentionUpdate
		decoder := json.NewDecoder(bytes.NewReader(body.Retention))
		decoder.DisallowUnknownFields()
		if hasReplacementFields || body.RunRetentionDays.present || body.NodeMetricRetentionDays.present || decoder.Decode(&update) != nil {
			return &apierr.Error{Code: apierr.BadRequest, Message: "invalid storage settings request"}
		}
		return s.updateStorageRetention(w, r, authorized, update)
	}
	if peer {
		return s.updateStorageRetention(w, r, authorized, controllerwire.StorageRetentionUpdate{
			RunRetentionDays: body.RunRetentionDays.value, NodeMetricRetentionDays: body.NodeMetricRetentionDays.value,
		})
	}
	settings := store.StorageSettings{
		AuditRetentionDays:      body.AuditRetentionDays.value,
		RunRetentionDays:        storageSettingValue(body.RunRetentionDays.value),
		NodeMetricRetentionDays: storageSettingValue(body.NodeMetricRetentionDays.value),
		DatabaseAlarmBytes:      body.DatabaseAlarmBytes.value,
		DefaultTier:             body.DefaultTier.value,
	}
	if settings.AuditRetentionDays < 0 || settings.RunRetentionDays < 0 || settings.NodeMetricRetentionDays < 0 || settings.DatabaseAlarmBytes < 0 || !validStorageTier(settings.DefaultTier) {
		return &apierr.Error{Code: apierr.BadRequest, Message: "storage settings require nonnegative limits and a known tier"}
	}
	if max(settings.AuditRetentionDays, settings.RunRetentionDays, settings.NodeMetricRetentionDays) > store.MaxRetentionDays {
		return retentionDaysLimitError()
	}
	writer, err := s.settingsWriter()
	if err != nil {
		return err
	}
	if err := writer.WriteStorageSettings(r.Context(), authorized, settings); err != nil {
		return operatorSettingsError(err)
	}
	s.writeStorageSettingsResponse(w, settings)
	return nil
}

type storageReplacementField[T int64 | string | *int64] struct {
	value   T
	present bool
}

func (f *storageReplacementField[T]) UnmarshalJSON(data []byte) error {
	f.present = true
	return json.Unmarshal(data, &f.value)
}

func storageSettingValue(field *int64) int64 {
	if field != nil {
		return *field
	}
	return 0
}

func (s *Server) updateStorageRetention(w http.ResponseWriter, r *http.Request, authorized capability.Authorized, body controllerwire.StorageRetentionUpdate) error {
	if body.RunRetentionDays == nil && body.NodeMetricRetentionDays == nil {
		return &apierr.Error{Code: apierr.BadRequest, Message: "specify at least one retention window"}
	}
	if (body.RunRetentionDays != nil && *body.RunRetentionDays < 0) ||
		(body.NodeMetricRetentionDays != nil && *body.NodeMetricRetentionDays < 0) {
		return &apierr.Error{Code: apierr.BadRequest, Message: "storage settings require nonnegative limits and a known tier"}
	}
	if max(storageSettingValue(body.RunRetentionDays), storageSettingValue(body.NodeMetricRetentionDays)) > store.MaxRetentionDays {
		return retentionDaysLimitError()
	}
	writer, err := s.settingsWriter()
	if err != nil {
		return err
	}
	settings, err := writer.UpdateStorageRetention(r.Context(), authorized, body.RunRetentionDays, body.NodeMetricRetentionDays)
	if err != nil {
		return operatorSettingsError(err)
	}
	s.writeStorageSettingsResponse(w, settings)
	return nil
}

func retentionDaysLimitError() error {
	return &apierr.Error{Code: apierr.BadRequest, Message: fmt.Sprintf("retention requires at most %d days", store.MaxRetentionDays)}
}

func (s *Server) writeStorageSettingsResponse(w http.ResponseWriter, settings store.StorageSettings) {
	s.logger.Info("storage settings updated",
		"run_retention_days", settings.RunRetentionDays,
		"node_metric_retention_days", settings.NodeMetricRetentionDays,
		"database_alarm_bytes", settings.DatabaseAlarmBytes,
		"default_tier", settings.DefaultTier)
	writeJSON(w, http.StatusOK, storageSettingsToJSON(settings))
}

func (s *Server) handleSetStorageQuota(w http.ResponseWriter, r *http.Request, authorized capability.Authorized) error {
	team := store.Team(authorized.Target.Team)
	if team == "" {
		return &apierr.Error{Code: apierr.BadRequest, Message: "invalid quota team"}
	}
	writer, err := s.settingsWriter()
	if err != nil {
		return engineLookupError(err)
	}
	var body setStorageQuotaJSON
	if err := decodeJSON(r, &body); err != nil {
		return &apierr.Error{Code: apierr.BadRequest, Message: "invalid storage settings request"}
	}
	quota := store.StorageQuota{
		Tier:             body.Tier,
		MaxBytesPerRun:   body.MaxBytesPerRun,
		MaxBytesPerMonth: body.MaxBytesPerMonth,
		MaxObjectsPerRun: body.MaxObjectsPerRun,
	}
	if body.MaxBytesPerRun < 0 || body.MaxBytesPerMonth < 0 || body.MaxObjectsPerRun < 0 || !validStorageTier(body.Tier) {
		return &apierr.Error{Code: apierr.BadRequest, Message: "storage quota requires nonnegative limits and a known tier"}
	}
	stored, err := writer.WriteStorageQuota(r.Context(), authorized, quota)
	if err != nil {
		return operatorSettingsError(err)
	}
	s.logger.Info("storage quota updated", "team", team, "tier", stored.Tier,
		"max_bytes_per_run", stored.MaxBytesPerRun, "max_bytes_per_month", stored.MaxBytesPerMonth,
		"max_objects_per_run", stored.MaxObjectsPerRun,
		"storage_allowance_bytes", stored.AllowanceBytes)
	writeJSON(w, http.StatusOK, storageQuotaToJSON(stored))
	return nil
}

func storageSettingsToJSON(in store.StorageSettings) storageSettingsJSON {
	return storageSettingsJSON{
		AuditRetentionDays:      in.AuditRetentionDays,
		RunRetentionDays:        in.RunRetentionDays,
		NodeMetricRetentionDays: in.NodeMetricRetentionDays,
		DatabaseAlarmBytes:      in.DatabaseAlarmBytes,
		DefaultTier:             in.DefaultTier,
	}
}

func storageQuotaToJSON(in store.StorageQuota) storageQuotaJSON {
	return storageQuotaJSON{
		Team:                  in.Team,
		Tier:                  in.Tier,
		MaxBytesPerRun:        in.MaxBytesPerRun,
		MaxBytesPerMonth:      in.MaxBytesPerMonth,
		MaxObjectsPerRun:      in.MaxObjectsPerRun,
		StorageAllowanceBytes: in.AllowanceBytes,
	}
}

func (s *Server) handleSetStorageAllowance(w http.ResponseWriter, r *http.Request, authorized capability.Authorized) error {
	team := store.Team(authorized.Target.Team)
	if team == "" {
		return &apierr.Error{Code: apierr.BadRequest, Message: "invalid quota team"}
	}
	writer, err := s.settingsWriter()
	if err != nil {
		return engineLookupError(err)
	}
	var body storageAllowanceJSON
	if err := decodeJSON(r, &body); err != nil {
		return &apierr.Error{Code: apierr.BadRequest, Message: "invalid storage settings request"}
	}
	if body.StorageAllowanceBytes < 0 {
		return &apierr.Error{Code: apierr.BadRequest, Message: "storage allowance must not be negative"}
	}
	stored, err := writer.WriteStorageAllowance(r.Context(), authorized, body.StorageAllowanceBytes)
	if err != nil {
		return operatorSettingsError(err)
	}
	s.logger.Info("storage allowance updated",
		"team", team, "storage_allowance_bytes", stored.AllowanceBytes)
	writeJSON(w, http.StatusOK, storageQuotaToJSON(stored))
	return nil
}

func validStorageTier(tier string) bool {
	if tier == "" {
		return true
	}
	_, ok := store.TierQuota(tier)
	return ok
}
