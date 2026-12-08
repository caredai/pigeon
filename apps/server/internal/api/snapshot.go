package api

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	snapshotv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/snapshot/v1"
)

type snapshotServer struct{ *Handler }

func snapshotToProto(sn *core.Snapshot) *snapshotv1.Snapshot {
	out := &snapshotv1.Snapshot{}
	out.SetId(sn.ID)
	out.SetProjectId(sn.ProjectID)
	out.SetName(sn.Name)
	out.SetSourceBranchId(sn.SourceBranchID)
	if sn.Lsn.IsValid() {
		out.SetLsn(sn.Lsn.String())
	}
	out.SetState(enumValue[snapshotv1.State](snapshotv1.State_value, "STATE_", string(sn.State)))
	if sn.SourceTimestamp != nil {
		out.SetSourceTimestamp(timestamp(*sn.SourceTimestamp))
	}
	if sn.Frequency != "" {
		out.SetFrequency(enumValue[snapshotv1.Frequency](snapshotv1.Frequency_value, "FREQUENCY_", string(sn.Frequency)))
	}
	if sn.ExpiresAt != nil {
		out.SetExpireTime(timestamp(*sn.ExpiresAt))
	}
	out.SetCreateTime(timestamp(sn.CreatedAt))
	out.SetUpdateTime(timestamp(sn.UpdatedAt))
	return out
}

func backupSchedulesToProto(ss []core.BackupSchedule) []*snapshotv1.BackupSchedule {
	out := make([]*snapshotv1.BackupSchedule, len(ss))
	for i, s := range ss {
		p := &snapshotv1.BackupSchedule{}
		p.SetFrequency(enumValue[snapshotv1.Frequency](snapshotv1.Frequency_value, "FREQUENCY_", string(s.Frequency)))
		p.SetHour(int32(s.Hour))             //nolint:gosec // 0–23
		p.SetWeekday(int32(s.Weekday))       //nolint:gosec // 0–7
		p.SetDayOfMonth(int32(s.DayOfMonth)) //nolint:gosec // 0–28
		p.SetRetention(durationpb.New(s.Retention))
		p.SetNextSnapshotTime(timestamp(s.NextAt))
		out[i] = p
	}
	return out
}

func (s snapshotServer) CreateSnapshot(ctx context.Context, req *snapshotv1.CreateSnapshotRequest) (*snapshotv1.CreateSnapshotResponse, error) {
	in := control.CreateSnapshotInput{
		ProjectID: req.GetProjectId(),
		BranchID:  req.GetBranchId(),
		Name:      req.GetName(),
		ExpiresIn: req.GetExpiresIn().AsDuration(),
	}
	if req.HasLsn() {
		lsn, err := pgident.ParseLsn(req.GetLsn())
		if err != nil {
			return nil, fmt.Errorf("%w: lsn: %w", core.ErrInvalidArgument, err)
		}
		in.Lsn = lsn
	}
	if req.HasTimestamp() {
		ts := req.GetTimestamp()
		if err := ts.CheckValid(); err != nil {
			return nil, fmt.Errorf("%w: timestamp: %w", core.ErrInvalidArgument, err)
		}
		in.Timestamp = ts.AsTime()
	}
	res, err := s.svc.CreateSnapshot(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.CreateSnapshotResponse{}
	out.SetSnapshot(snapshotToProto(&res.Snapshot))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s snapshotServer) GetSnapshot(ctx context.Context, req *snapshotv1.GetSnapshotRequest) (*snapshotv1.GetSnapshotResponse, error) {
	sn, err := s.svc.GetSnapshot(ctx, req.GetProjectId(), req.GetSnapshotId())
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.GetSnapshotResponse{}
	out.SetSnapshot(snapshotToProto(&sn))
	return out, nil
}

func (s snapshotServer) ListSnapshots(ctx context.Context, req *snapshotv1.ListSnapshotsRequest) (*snapshotv1.ListSnapshotsResponse, error) {
	sns, err := s.svc.ListSnapshots(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	list := make([]*snapshotv1.Snapshot, len(sns))
	for i := range sns {
		list[i] = snapshotToProto(&sns[i])
	}
	out := &snapshotv1.ListSnapshotsResponse{}
	out.SetSnapshots(list)
	return out, nil
}

func (s snapshotServer) UpdateSnapshot(ctx context.Context, req *snapshotv1.UpdateSnapshotRequest) (*snapshotv1.UpdateSnapshotResponse, error) {
	in := control.UpdateSnapshotInput{ProjectID: req.GetProjectId(), SnapshotID: req.GetSnapshotId()}
	if req.HasName() {
		v := req.GetName()
		in.Name = &v
	}
	if req.HasExpiresIn() {
		v := req.GetExpiresIn().AsDuration()
		in.ExpiresIn = &v
	}
	sn, err := s.svc.UpdateSnapshot(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.UpdateSnapshotResponse{}
	out.SetSnapshot(snapshotToProto(&sn))
	return out, nil
}

func (s snapshotServer) DeleteSnapshot(ctx context.Context, req *snapshotv1.DeleteSnapshotRequest) (*snapshotv1.DeleteSnapshotResponse, error) {
	res, err := s.svc.DeleteSnapshot(ctx, idempotency(ctx), req.GetProjectId(), req.GetSnapshotId())
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.DeleteSnapshotResponse{}
	out.SetSnapshot(snapshotToProto(&res.Snapshot))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s snapshotServer) RestoreSnapshot(ctx context.Context, req *snapshotv1.RestoreSnapshotRequest) (*snapshotv1.RestoreSnapshotResponse, error) {
	in := control.RestoreSnapshotInput{
		ProjectID:         req.GetProjectId(),
		SnapshotID:        req.GetSnapshotId(),
		TargetBranchID:    req.GetTargetBranchId(),
		Name:              req.GetName(),
		PreserveUnderName: req.GetPreserveUnderName(),
	}
	if req.HasEndpoint() {
		cs := settingsFromProto(req.GetEndpoint())
		in.Endpoint = &cs
	}
	res, err := s.svc.RestoreSnapshot(ctx, idempotency(ctx), in)
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.RestoreSnapshotResponse{}
	out.SetBranch(branchToProto(&res.Branch))
	out.SetEndpoints(endpointsToProto(res.Endpoints))
	out.SetOperations(operationsToProto(res.Operations))
	return out, nil
}

func (s snapshotServer) GetBackupSchedule(ctx context.Context, req *snapshotv1.GetBackupScheduleRequest) (*snapshotv1.GetBackupScheduleResponse, error) {
	ss, err := s.svc.GetBackupSchedule(ctx, req.GetProjectId(), req.GetBranchId())
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.GetBackupScheduleResponse{}
	out.SetSchedules(backupSchedulesToProto(ss))
	return out, nil
}

func (s snapshotServer) UpdateBackupSchedule(ctx context.Context, req *snapshotv1.UpdateBackupScheduleRequest) (*snapshotv1.UpdateBackupScheduleResponse, error) {
	entries := make([]control.BackupScheduleEntry, 0, len(req.GetSchedules()))
	for _, e := range req.GetSchedules() {
		r := e.GetRetention()
		if err := r.CheckValid(); err != nil {
			return nil, fmt.Errorf("%w: retention: %w", core.ErrInvalidArgument, err)
		}
		entries = append(entries, control.BackupScheduleEntry{
			Frequency:  core.BackupFrequency(enumString("FREQUENCY_", e.GetFrequency())),
			Hour:       int(e.GetHour()),
			Weekday:    int(e.GetWeekday()),
			DayOfMonth: int(e.GetDayOfMonth()),
			Retention:  r.AsDuration(),
		})
	}
	ss, err := s.svc.UpdateBackupSchedule(ctx, idempotency(ctx), req.GetProjectId(), req.GetBranchId(), entries)
	if err != nil {
		return nil, err
	}
	out := &snapshotv1.UpdateBackupScheduleResponse{}
	out.SetSchedules(backupSchedulesToProto(ss))
	return out, nil
}
