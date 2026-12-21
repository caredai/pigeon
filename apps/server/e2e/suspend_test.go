package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// maxSuspendReject bounds the time from UpdateProject(limits.suspended)
// until the proxy refuses new connections to the project (roadmap Phase
// 1b: "suspension rejects all proxy auth within seconds").
const maxSuspendReject = 5 * time.Second

// TestProjectSuspension suspends a project whose compute is running and
// whose access control the proxy has cached, and checks that the proxy
// refuses new connections within maxSuspendReject, that suspend_project
// closes the open session and stops the compute, and that lifting the
// suspension lets clients in again.
func TestProjectSuspension(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	limits := func(suspended bool) *projectv1.ProjectLimits {
		return projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2), Suspended: proto.Bool(suspended)}.Build()
	}

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:   proto.String(fmt.Sprintf("e2e-suspend-%d", time.Now().Unix())),
		Limits: limits(false),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, epID := created.GetProject().GetId(), created.GetEndpoint().GetId()
	t.Cleanup(func() {
		_, err := s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
		if err != nil {
			t.Errorf("delete project %s: %v", projectID, err)
		}
	})
	octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	err = s.wait(octx, projectID, created.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("project operations: %v", err)
	}
	var uri string
	for _, u := range created.GetConnectionUris() {
		if !u.GetPooled() {
			uri = u.GetUri()
		}
	}
	if uri == "" {
		t.Fatal("CreateProject returned no connection URI (is PIGEON_PROXY_DOMAIN set?)")
	}

	// Two connections: the first wakes the compute, the second finds the
	// role secret, the endpoint's access control and its address in the
	// proxy's caches. The second stays open.
	first, _ := s.conn(ctx, t, uri)
	_ = first.Close(ctx)
	open, _ := s.conn(ctx, t, uri)
	defer func() { _ = open.Close(context.Background()) }()
	exec(ctx, t, open, "SELECT 1")

	suspended := time.Now()
	upd, err := s.projects.UpdateProject(ctx, projectv1.UpdateProjectRequest_builder{
		ProjectId: proto.String(projectID),
		Limits:    limits(true),
	}.Build())
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}

	// New connections are refused, by the proxy's own answer rather than
	// a timeout, and stay refused.
	var refused time.Duration
	for {
		c, _, err := s.dial(ctx, uri, 3*time.Second)
		if err != nil {
			refused = time.Since(suspended)
			t.Logf("connection refused %v after the suspension: %v", refused, err)
			break
		}
		_ = c.Close(ctx)
		if time.Since(suspended) > time.Minute {
			t.Fatal("the proxy still accepts connections a minute after the suspension")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if refused > maxSuspendReject {
		t.Errorf("the proxy refused connections only %v after the suspension, want at most %v", refused, maxSuspendReject)
	}
	for range 3 {
		if c, _, err := s.dial(ctx, uri, 5*time.Second); err == nil {
			_ = c.Close(ctx)
			t.Fatal("a connection after the first refusal succeeded")
		}
	}

	// suspend_project stops the compute, which ends the open session.
	octx, cancel = context.WithTimeout(ctx, 3*time.Minute)
	err = s.wait(octx, projectID, upd.GetOperations(), 200*time.Millisecond)
	cancel()
	if err != nil {
		t.Fatalf("suspend operations: %v", err)
	}
	st, err := s.endpointState(ctx, projectID, epID)
	if err != nil {
		t.Fatal(err)
	}
	if st != endpointv1.ComputeState_COMPUTE_STATE_IDLE {
		t.Errorf("endpoint %s is %s after suspend_project, want idle", epID, st)
	}
	if _, err := open.Exec(ctx, "SELECT 1"); err == nil {
		t.Error("the session opened before the suspension still runs queries")
	}
	t.Logf("suspend_project finished %v after the suspension", time.Since(suspended))

	// Lifting the suspension lets clients in again; the proxy cached the
	// refusal for a while at most.
	if _, err := s.projects.UpdateProject(ctx, projectv1.UpdateProjectRequest_builder{
		ProjectId: proto.String(projectID),
		Limits:    limits(false),
	}.Build()); err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumed := time.Now()
	for {
		c, _, err := s.dial(ctx, uri, time.Minute)
		if err == nil {
			exec(ctx, t, c, "SELECT 1")
			_ = c.Close(ctx)
			break
		}
		if time.Since(resumed) > time.Minute {
			t.Fatalf("still refused a minute after lifting the suspension: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	back := time.Since(resumed)
	t.Logf("connections accepted again %v after lifting the suspension", back)
	// The project update tells the proxy to drop the endpoint's cached
	// address, so the wake-up is a plain cold start, without the proxy's
	// 2 s connect timeout against the suspended compute.
	if back > s.maxColdWake {
		t.Errorf("resumed after %v, more than %v", back, s.maxColdWake)
	}
}
