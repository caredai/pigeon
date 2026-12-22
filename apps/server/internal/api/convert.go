package api

import (
	"encoding/base64"
	"fmt"
	"strings"
	"time"
	"uuid"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	operationv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/operation/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// enumValue maps a core enum string to its proto value by name: core's
// "read_write" is PREFIX_READ_WRITE. Unknown values map to 0
// (UNSPECIFIED).
func enumValue[E ~int32](values map[string]int32, prefix, s string) E {
	return E(values[prefix+strings.ToUpper(s)])
}

// enumString is the inverse of enumValue; UNSPECIFIED maps to "".
func enumString[E interface{ String() string }](prefix string, e E) string {
	s, ok := strings.CutPrefix(e.String(), prefix)
	if !ok || s == "UNSPECIFIED" {
		return ""
	}
	return strings.ToLower(s)
}

func timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

func duration(s int64) time.Duration { return time.Duration(s) * time.Second }

// Page tokens are the base64 of the last ID of the previous page.

func pageToken(id string) string { return base64.RawURLEncoding.EncodeToString([]byte(id)) }

func parsePageToken(tok string) (string, error) {
	if tok == "" {
		return "", nil
	}
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return "", fmt.Errorf("%w: invalid page token", core.ErrInvalidArgument)
	}
	if _, err := uuid.Parse(string(b)); err != nil {
		return "", fmt.Errorf("%w: invalid page token", core.ErrInvalidArgument)
	}
	return string(b), nil
}

// nextPageToken returns a token when the page is full.
func nextPageToken(n, requested int, lastID string) string {
	size := requested
	switch {
	case size <= 0:
		size = control.DefaultPageSize
	case size > control.MaxPageSize:
		size = control.MaxPageSize
	}
	if n < size || n == 0 {
		return ""
	}
	return pageToken(lastID)
}

// Projects.

func projectToProto(p *core.Project) *projectv1.Project {
	out := &projectv1.Project{}
	out.SetId(p.ID)
	out.SetName(p.Name)
	out.SetRegionId(p.RegionID)
	out.SetPgVersion(int32(p.PgVersion))
	out.SetHistoryRetentionSeconds(seconds(p.HistoryRetention))
	out.SetLimits(limitsToProto(p.Limits))
	out.SetDefaults(defaultsToProto(p.Defaults))
	out.SetCreateTime(timestamp(p.CreatedAt))
	out.SetUpdateTime(timestamp(p.UpdatedAt))
	if p.DeletedAt != nil {
		out.SetDeleteTime(timestamp(*p.DeletedAt))
	}
	out.SetLogicalReplication(p.LogicalReplication)
	out.SetProtectedChildPasswords(p.ProtectedChildPasswords)
	if p.MaintenanceWindow != nil {
		out.SetMaintenanceWindow(maintenanceWindowToProto(p.MaintenanceWindow))
	}
	if p.MaintenanceScheduledFor != nil {
		out.SetMaintenanceScheduledFor(timestamp(*p.MaintenanceScheduledFor))
	}
	out.SetStorageUsedBytes(p.StorageUsedBytes)
	if len(p.PreloadLibraries) > 0 {
		out.SetPreloadLibraries(p.PreloadLibraries)
	}
	if p.CronDatabaseName != "" {
		out.SetCronDatabaseName(p.CronDatabaseName)
	}
	return out
}

func maintenanceWindowToProto(w *core.MaintenanceWindow) *projectv1.MaintenanceWindow {
	out := &projectv1.MaintenanceWindow{}
	days := make([]int32, len(w.Weekdays))
	for i, d := range w.Weekdays {
		days[i] = int32(d)
	}
	out.SetWeekdays(days)
	out.SetStartTime(core.FormatTimeOfDay(w.Start))
	out.SetEndTime(core.FormatTimeOfDay(w.End))
	return out
}

// maintenanceWindowFromProto converts a window; nil stays nil. The
// service validates it.
func maintenanceWindowFromProto(w *projectv1.MaintenanceWindow) (*core.MaintenanceWindow, error) {
	if w == nil {
		return nil, nil
	}
	out := &core.MaintenanceWindow{}
	for _, d := range w.GetWeekdays() {
		out.Weekdays = append(out.Weekdays, int(d))
	}
	var err error
	if out.Start, err = core.ParseTimeOfDay(w.GetStartTime()); err != nil {
		return nil, err
	}
	if out.End, err = core.ParseTimeOfDay(w.GetEndTime()); err != nil {
		return nil, err
	}
	return out, nil
}

func limitsToProto(l core.ProjectLimits) *projectv1.ProjectLimits {
	out := &projectv1.ProjectLimits{}
	out.SetMinCu(float64(l.MinCU))
	out.SetMaxCu(float64(l.MaxCU))
	out.SetAllowFixedSizeCompute(l.AllowFixedSizeCompute)
	out.SetSuspendTimeoutMinSeconds(seconds(l.SuspendTimeoutMin))
	out.SetSuspendTimeoutMaxSeconds(seconds(l.SuspendTimeoutMax))
	out.SetAllowDisableSuspend(l.AllowDisableSuspend)
	out.SetMaxActiveComputes(int32(l.MaxActiveComputes))
	out.SetHistoryRetentionMaxSeconds(seconds(l.HistoryRetentionMax))
	out.SetStorageQuotaBytes(l.StorageQuotaBytes)
	out.SetMaxSchemaOnlyBranchBytes(l.MaxSchemaOnlyBranchBytes)
	out.SetMaxBranches(int32(l.MaxBranches))
	out.SetMaxUnarchivedBranches(int32(l.MaxUnarchivedBranches))
	out.SetMaxRootBranches(int32(l.MaxRootBranches))
	out.SetMaxReadReplicasPerBranch(int32(l.MaxReadReplicasPerBranch))
	out.SetMaxRolesPerBranch(int32(l.MaxRolesPerBranch))
	out.SetSuspended(l.Suspended)
	out.SetMaxSnapshots(int32(l.MaxSnapshots))
	return out
}

func limitsFromProto(l *projectv1.ProjectLimits) core.ProjectLimits {
	return core.ProjectLimits{
		MinCU:                    computeplan.CU(l.GetMinCu()),
		MaxCU:                    computeplan.CU(l.GetMaxCu()),
		AllowFixedSizeCompute:    l.GetAllowFixedSizeCompute(),
		SuspendTimeoutMin:        duration(l.GetSuspendTimeoutMinSeconds()),
		SuspendTimeoutMax:        duration(l.GetSuspendTimeoutMaxSeconds()),
		AllowDisableSuspend:      l.GetAllowDisableSuspend(),
		MaxActiveComputes:        int(l.GetMaxActiveComputes()),
		HistoryRetentionMax:      duration(l.GetHistoryRetentionMaxSeconds()),
		StorageQuotaBytes:        l.GetStorageQuotaBytes(),
		MaxSchemaOnlyBranchBytes: l.GetMaxSchemaOnlyBranchBytes(),
		MaxBranches:              int(l.GetMaxBranches()),
		MaxUnarchivedBranches:    int(l.GetMaxUnarchivedBranches()),
		MaxRootBranches:          int(l.GetMaxRootBranches()),
		MaxReadReplicasPerBranch: int(l.GetMaxReadReplicasPerBranch()),
		MaxRolesPerBranch:        int(l.GetMaxRolesPerBranch()),
		Suspended:                l.GetSuspended(),
		MaxSnapshots:             int(l.GetMaxSnapshots()),
	}
}

func defaultsToProto(d core.ProjectDefaults) *projectv1.ProjectDefaults {
	out := &projectv1.ProjectDefaults{}
	out.SetMinCu(float64(d.Bounds.Min))
	out.SetMaxCu(float64(d.Bounds.Max))
	out.SetSuspendTimeoutSeconds(d.SuspendTimeoutSeconds)
	return out
}

func defaultsFromProto(d *projectv1.ProjectDefaults) core.ProjectDefaults {
	return core.ProjectDefaults{
		Bounds:                computeplan.Bounds{Min: computeplan.CU(d.GetMinCu()), Max: computeplan.CU(d.GetMaxCu())},
		SuspendTimeoutSeconds: d.GetSuspendTimeoutSeconds(),
	}
}

// Branches.

func branchToProto(b *core.Branch) *branchv1.Branch {
	out := &branchv1.Branch{}
	out.SetId(b.ID)
	out.SetProjectId(b.ProjectID)
	out.SetName(b.Name)
	out.SetKind(enumValue[branchv1.Kind](branchv1.Kind_value, "KIND_", string(b.Kind)))
	if b.ParentID != "" {
		out.SetParentId(b.ParentID)
	}
	out.SetDefault(b.Default)
	out.SetProtected(b.Protected)
	out.SetArchived(b.Archived)
	if b.ExpiresAt != nil {
		out.SetExpireTime(timestamp(*b.ExpiresAt))
	}
	out.SetCreateTime(timestamp(b.CreatedAt))
	out.SetUpdateTime(timestamp(b.UpdatedAt))
	if b.SnapshotRestoredAt != nil {
		out.SetSnapshotRestoreTime(timestamp(*b.SnapshotRestoredAt))
	}
	if b.SourceBranchID != "" {
		out.SetSourceBranchId(b.SourceBranchID)
	}
	return out
}

func branchesToProto(bs []core.Branch) []*branchv1.Branch {
	out := make([]*branchv1.Branch, len(bs))
	for i := range bs {
		out[i] = branchToProto(&bs[i])
	}
	return out
}

// Endpoints.

func boundsToProto(b computeplan.Bounds) *endpointv1.ComputeBounds {
	out := &endpointv1.ComputeBounds{}
	out.SetMinCu(float64(b.Min))
	out.SetMaxCu(float64(b.Max))
	return out
}

func boundsFromProto(b *endpointv1.ComputeBounds) computeplan.Bounds {
	return computeplan.Bounds{Min: computeplan.CU(b.GetMinCu()), Max: computeplan.CU(b.GetMaxCu())}
}

func endpointToProto(e *core.Endpoint) *endpointv1.Endpoint {
	out := &endpointv1.Endpoint{}
	out.SetId(e.ID)
	out.SetProjectId(e.ProjectID)
	out.SetBranchId(e.BranchID)
	out.SetType(enumValue[endpointv1.Type](endpointv1.Type_value, "TYPE_", string(e.Type)))
	out.SetBounds(boundsToProto(e.Bounds))
	out.SetSuspendTimeoutSeconds(e.SuspendTimeoutSeconds)
	out.SetState(enumValue[endpointv1.ComputeState](endpointv1.ComputeState_value, "COMPUTE_STATE_", string(e.State)))
	out.SetCreateTime(timestamp(e.CreatedAt))
	out.SetUpdateTime(timestamp(e.UpdatedAt))
	out.SetImageVersion(e.ImageVersion)
	if !e.LastStartedAt.IsZero() {
		out.SetLastStartTime(timestamp(e.LastStartedAt))
	}
	out.SetPgSettings(e.PgSettings)
	return out
}

func endpointsToProto(es []core.Endpoint) []*endpointv1.Endpoint {
	out := make([]*endpointv1.Endpoint, len(es))
	for i := range es {
		out[i] = endpointToProto(&es[i])
	}
	return out
}

// settingsFromProto converts optional compute settings; unset fields take
// the project defaults.
func settingsFromProto(s *endpointv1.ComputeSettings) control.ComputeSettings {
	var out control.ComputeSettings
	if s.HasBounds() {
		out.Bounds = boundsFromProto(s.GetBounds())
	}
	if s.HasSuspendTimeoutSeconds() {
		v := s.GetSuspendTimeoutSeconds()
		out.SuspendTimeoutSeconds = &v
	}
	if s.HasPgSettings() {
		out.PgSettings = s.GetPgSettings().GetValues()
	}
	return out
}

// Operations.

// OperationToProto converts op to its API message; the operation.status
// webhook carries the same message.
func OperationToProto(op *core.Operation) *operationv1.Operation {
	out := &operationv1.Operation{}
	out.SetId(op.ID)
	out.SetProjectId(op.ProjectID)
	if op.BranchID != "" {
		out.SetBranchId(op.BranchID)
	}
	if op.EndpointID != "" {
		out.SetEndpointId(op.EndpointID)
	}
	out.SetAction(enumValue[operationv1.Action](operationv1.Action_value, "ACTION_", string(op.Action)))
	out.SetStatus(enumValue[operationv1.Status](operationv1.Status_value, "STATUS_", string(op.Status)))
	if op.Error != "" {
		out.SetError(op.Error)
	}
	if op.DependsOn != "" {
		out.SetDependsOn(op.DependsOn)
	}
	out.SetCreateTime(timestamp(op.CreatedAt))
	out.SetUpdateTime(timestamp(op.UpdatedAt))
	return out
}

func operationsToProto(ops []core.Operation) []*operationv1.Operation {
	out := make([]*operationv1.Operation, len(ops))
	for i := range ops {
		out[i] = OperationToProto(&ops[i])
	}
	return out
}
