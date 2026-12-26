package e2e

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/caredai/pigeon/libs/pgident"
	branchv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/branch/v1"
	endpointv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/endpoint/v1"
	projectv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/project/v1"
)

// TestAnonymize creates an anonymized branch of a database with personal
// data and a foreign key, masks it with anon, and checks the masked
// values, the foreign key, and the untouched parent; then replaces the
// rules and masks again.
func TestAnonymize(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	pgVersion := integer(t, "PIGEON_E2E_PG_VERSION", 19)

	created, err := s.projects.CreateProject(ctx, projectv1.CreateProjectRequest_builder{
		Name:      proto.String(fmt.Sprintf("e2e-anon-%d", time.Now().Unix())),
		PgVersion: proto.Int32(int32(pgVersion)),
		Limits:    projectv1.ProjectLimits_builder{MaxCu: proto.Float64(2)}.Build(),
		Defaults: projectv1.ProjectDefaults_builder{
			MinCu: proto.Float64(0.25), MaxCu: proto.Float64(1),
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	projectID, epID := created.GetProject().GetId(), created.GetEndpoint().GetId()
	t.Cleanup(func() {
		// After a failure, the operations the failed one blocked may still
		// be settling: retry while the project is locked.
		var err error
		for range 30 {
			_, err = s.projects.DeleteProject(context.Background(), projectv1.DeleteProjectRequest_builder{ProjectId: proto.String(projectID)}.Build())
			if connect.CodeOf(err) != connect.CodeAborted {
				break
			}
			time.Sleep(2 * time.Second)
		}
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
	pu, err := url.Parse(uri)
	if err != nil || created.GetPassword() == "" {
		t.Fatalf("CreateProject returned no usable connection URI (%v)", err)
	}
	domain := strings.TrimPrefix(pu.Hostname(), epID+".")
	role, database := created.GetRole().GetName(), created.GetDatabase().GetName()

	c, _ := s.conn(ctx, t, uri)
	defer func() { _ = c.Close(ctx) }()
	for _, q := range []string{
		"CREATE TABLE users (id text PRIMARY KEY, email text NOT NULL UNIQUE, name text)",
		"CREATE TABLE orders (id int PRIMARY KEY, user_id text NOT NULL REFERENCES users (id) ON DELETE CASCADE, note text)",
		"INSERT INTO users SELECT 'user-' || g, 'person' || g || '@corp.example', 'Person ' || g FROM generate_series(1, 50) g",
		"INSERT INTO orders SELECT g, 'user-' || (g % 50 + 1), 'ship to street ' || g FROM generate_series(1, 200) g",
	} {
		exec(ctx, t, c, q)
	}
	parentBefore := snapshotPII(ctx, t, c)

	rule := func(table, column, fn, value string) *branchv1.MaskingRule {
		b := branchv1.MaskingRule_builder{
			DatabaseName: proto.String(database), SchemaName: proto.String("public"),
			TableName: proto.String(table), ColumnName: proto.String(column),
		}
		if fn != "" {
			b.MaskingFunction = proto.String(fn)
		} else {
			b.MaskingValue = proto.String(value)
		}
		return b.Build()
	}
	rules := []*branchv1.MaskingRule{
		rule("users", "id", "pg_catalog.concat('u-', anon.dummy_uuidv4())", ""),
		rule("users", "email", "pg_catalog.concat(anon.dummy_uuidv4(), '@example.com')", ""),
		rule("orders", "note", "", "'REDACTED'"),
	}
	br, err := s.anonymization.CreateAnonymizedBranch(ctx, branchv1.CreateAnonymizedBranchRequest_builder{
		ProjectId:          proto.String(projectID),
		Name:               proto.String("anon"),
		MaskingRules:       rules,
		StartAnonymization: proto.Bool(true),
		Endpoint: endpointv1.ComputeSettings_builder{
			SuspendTimeoutSeconds: proto.Int64(int64(suspendTimeout / time.Second)),
		}.Build(),
	}.Build())
	if err != nil {
		t.Fatalf("create anonymized branch: %v", err)
	}
	branchID := br.GetBranch().GetId()
	if k := br.GetBranch().GetKind(); k != branchv1.Kind_KIND_ANONYMIZED {
		t.Errorf("branch kind %v", k)
	}
	if len(br.GetEndpoints()) != 1 {
		t.Fatalf("anonymized branch has %d endpoints", len(br.GetEndpoints()))
	}
	brEpID := br.GetEndpoints()[0].GetId()
	start := time.Now()
	octx, cancel = context.WithTimeout(ctx, 10*time.Minute)
	err = s.wait(octx, projectID, br.GetOperations(), time.Second)
	cancel()
	if err != nil {
		t.Fatalf("anonymized branch operations: %v", err)
	}
	t.Logf("anonymized branch masked in %v", time.Since(start))
	s.checkAnonymized(ctx, t, projectID, branchID)

	bc, _ := s.conn(ctx, t, pgident.ConnString(role, created.GetPassword(), brEpID, domain, database, false))
	masked := snapshotPII(ctx, t, bc)
	if masked.users != 50 || masked.orders != 200 {
		t.Errorf("anonymized branch has %d users and %d orders, want 50 and 200", masked.users, masked.orders)
	}
	if masked.plainIDs != 0 || masked.plainEmails != 0 || masked.notes != "REDACTED" {
		t.Errorf("not masked: %d plain ids, %d plain emails, notes %q", masked.plainIDs, masked.plainEmails, masked.notes)
	}
	if masked.orphans != 0 || masked.orderUsers != parentBefore.orderUsers {
		t.Errorf("foreign key broken: %d orphan orders, %d distinct users with orders (parent %d)", masked.orphans, masked.orderUsers, parentBefore.orderUsers)
	}
	if masked.fkDef != parentBefore.fkDef || !masked.fkValid {
		t.Errorf("foreign key %q (valid %v), parent has %q", masked.fkDef, masked.fkValid, parentBefore.fkDef)
	}
	if masked.names != parentBefore.names {
		t.Errorf("unmasked column changed: names %q, parent %q", masked.names, parentBefore.names)
	}
	if masked.restoreRoles != 0 {
		t.Errorf("internal role left on the anonymized branch: %d", masked.restoreRoles)
	}
	if after := snapshotPII(ctx, t, c); after != parentBefore {
		t.Errorf("parent changed:\n before %+v\n after  %+v", parentBefore, after)
	}
	_ = bc.Close(ctx)

	// Replace the rules (names too) and mask again: the endpoint is stopped
	// for the run and starts again on the next connection.
	rules = append(rules, rule("users", "name", "", "'anonymous'"))
	up, err := s.anonymization.UpdateMaskingRules(ctx, branchv1.UpdateMaskingRulesRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID), MaskingRules: rules,
	}.Build())
	if err != nil {
		t.Fatalf("update masking rules: %v", err)
	}
	if !up.GetStatus().GetRulesPending() || len(up.GetMaskingRules()) != 4 {
		t.Errorf("updated rules: pending %v, %d rules", up.GetStatus().GetRulesPending(), len(up.GetMaskingRules()))
	}
	st, err := s.anonymization.StartAnonymization(ctx, branchv1.StartAnonymizationRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil {
		t.Fatalf("start anonymization: %v", err)
	}
	octx, cancel = context.WithTimeout(ctx, 10*time.Minute)
	err = s.wait(octx, projectID, st.GetOperations(), time.Second)
	cancel()
	if err != nil {
		t.Fatalf("second masking: %v", err)
	}
	s.checkAnonymized(ctx, t, projectID, branchID)
	got, err := s.anonymization.GetMaskingRules(ctx, branchv1.GetMaskingRulesRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil || got.GetRulesPending() || len(got.GetMaskingRules()) != 4 {
		t.Errorf("rules after masking: %d rules, pending %v, %v", len(got.GetMaskingRules()), got.GetRulesPending(), err)
	}

	bc, _ = s.conn(ctx, t, pgident.ConnString(role, created.GetPassword(), brEpID, domain, database, false))
	defer func() { _ = bc.Close(ctx) }()
	again := snapshotPII(ctx, t, bc)
	if again.names != "anonymous" || again.orphans != 0 || !again.fkValid || again.plainEmails != 0 || again.notes != "REDACTED" {
		t.Errorf("second masking: %+v", again)
	}
	if again.ids == masked.ids {
		t.Error("second masking kept the keys of the first")
	}
	if after := snapshotPII(ctx, t, c); after != parentBefore {
		t.Errorf("parent changed by the second masking:\n before %+v\n after  %+v", parentBefore, after)
	}
}

// checkAnonymized checks the branch's anonymization status.
func (s *stack) checkAnonymized(ctx context.Context, t *testing.T, projectID, branchID string) {
	t.Helper()
	res, err := s.anonymization.GetAnonymizationStatus(ctx, branchv1.GetAnonymizationStatusRequest_builder{
		ProjectId: proto.String(projectID), BranchId: proto.String(branchID),
	}.Build())
	if err != nil {
		t.Fatalf("anonymization status: %v", err)
	}
	st := res.GetStatus()
	if st.GetState() != branchv1.AnonymizationStatus_STATE_ANONYMIZED || st.GetRulesPending() || !st.HasAnonymizedTime() {
		t.Fatalf("anonymization status: %v (%s), pending %v", st.GetState(), st.GetStatusMessage(), st.GetRulesPending())
	}
}

// pii summarizes the tables of TestAnonymize.
type pii struct {
	users, orders, orphans, orderUsers int
	plainIDs, plainEmails              int
	ids, names, notes                  string
	fkDef                              string
	fkValid                            bool
	restoreRoles                       int
}

func snapshotPII(ctx context.Context, t *testing.T, c *pgx.Conn) pii {
	t.Helper()
	var p pii
	for _, q := range []struct {
		sql  string
		dest []any
	}{
		{
			"SELECT count(*), count(*) FILTER (WHERE id LIKE 'user-%'), count(*) FILTER (WHERE email LIKE '%@corp.example'), md5(string_agg(id, ',' ORDER BY id)) FROM users",
			[]any{&p.users, &p.plainIDs, &p.plainEmails, &p.ids},
		},
		{"SELECT CASE WHEN bool_and(name = 'anonymous') THEN 'anonymous' ELSE md5(string_agg(name, ',' ORDER BY name)) END FROM users", []any{&p.names}},
		{"SELECT count(*), count(DISTINCT user_id), coalesce(string_agg(DISTINCT note, ','), '') FROM orders", []any{&p.orders, &p.orderUsers, &p.notes}},
		{"SELECT count(*) FROM orders o LEFT JOIN users u ON u.id = o.user_id WHERE u.id IS NULL", []any{&p.orphans}},
		{"SELECT pg_get_constraintdef(oid), convalidated FROM pg_constraint WHERE conrelid = 'public.orders'::regclass AND contype = 'f'", []any{&p.fkDef, &p.fkValid}},
		{"SELECT count(*) FROM pg_roles WHERE rolname = 'pigeon_schema_restore'", []any{&p.restoreRoles}},
	} {
		if err := c.QueryRow(ctx, q.sql).Scan(q.dest...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	return p
}
