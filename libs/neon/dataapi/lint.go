package dataapi

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/core"
)

// lint is one security advisor check, named after Supabase's splinter
// lints that Neon's Data API advisors use. Its query takes the exposed
// schemas ($1) and the Data API's roles ($2), and returns the schema and
// object of each finding.
type lint struct {
	name        string
	level       core.AdvisorLevel
	detail      string // fmt with the object
	remediation string // fmt with the object
	query       string
}

// Common query parts: relations of the exposed schemas that are not part
// of an extension, and the Data API roles that exist (a CTE every query
// gets, so each one takes both parameters).
const (
	withRoles        = `WITH api_roles AS (SELECT rolname FROM pg_catalog.pg_roles WHERE rolname = ANY($2::text[])) `
	exposedRelations = `
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = ANY($1::text[])
		  AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d
		                  WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`
	apiRoles         = `api_roles`
	exposedFunctions = `
		FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = ANY($1::text[]) AND p.prokind IN ('f', 'p')
		  AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d
		                  WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')`
)

var lints = []lint{
	{
		name: "rls_disabled_in_public", level: core.AdvisorError,
		detail:      "Table %s is in an exposed schema and has row-level security disabled: every role with a grant on it reads and writes all of its rows.",
		remediation: "ALTER TABLE %s ENABLE ROW LEVEL SECURITY; then add policies.",
		query: `SELECT n.nspname, c.relname` + exposedRelations + `
		  AND c.relkind IN ('r', 'p') AND NOT c.relrowsecurity
		  AND NOT EXISTS (SELECT FROM pg_catalog.pg_policy pol WHERE pol.polrelid = c.oid)`,
	},
	{
		name: "policy_exists_rls_disabled", level: core.AdvisorError,
		detail:      "Table %s has row-level security policies, but row-level security is disabled, so they are not enforced.",
		remediation: "ALTER TABLE %s ENABLE ROW LEVEL SECURITY;",
		query: `SELECT n.nspname, c.relname` + exposedRelations + `
		  AND c.relkind IN ('r', 'p') AND NOT c.relrowsecurity
		  AND EXISTS (SELECT FROM pg_catalog.pg_policy pol WHERE pol.polrelid = c.oid)`,
	},
	{
		name: "rls_enabled_no_policy", level: core.AdvisorInfo,
		detail:      "Table %s has row-level security enabled but no policies: the Data API's roles see no rows.",
		remediation: "Create policies for %s, for example USING (auth.user_id() = user_id).",
		query: `SELECT n.nspname, c.relname` + exposedRelations + `
		  AND c.relkind IN ('r', 'p') AND c.relrowsecurity
		  AND NOT EXISTS (SELECT FROM pg_catalog.pg_policy pol WHERE pol.polrelid = c.oid)`,
	},
	{
		name: "rls_policy_always_true", level: core.AdvisorWarn,
		detail:      "A policy on %s that applies to writes has USING (true) or WITH CHECK (true), which allows every row.",
		remediation: "Restrict the policy on %s, for example to auth.user_id() = user_id.",
		query: `SELECT DISTINCT n.nspname, c.relname` + exposedRelations + `
		  AND EXISTS (SELECT FROM pg_catalog.pg_policy pol WHERE pol.polrelid = c.oid AND pol.polcmd <> 'r'
		    AND (pg_catalog.pg_get_expr(pol.polqual, pol.polrelid) = 'true'
		      OR pg_catalog.pg_get_expr(pol.polwithcheck, pol.polrelid) = 'true'))`,
	},
	{
		name: "security_definer_view", level: core.AdvisorError,
		detail:      "View %s runs with its owner's privileges (no security_invoker), bypassing the querying role's row-level security.",
		remediation: "ALTER VIEW %s SET (security_invoker = true);",
		query: `SELECT n.nspname, c.relname` + exposedRelations + `
		  AND c.relkind = 'v'
		  AND NOT COALESCE('security_invoker=true' = ANY(c.reloptions) OR 'security_invoker=on' = ANY(c.reloptions), false)
		  AND EXISTS (SELECT FROM ` + apiRoles + ` r WHERE pg_catalog.has_table_privilege(r.rolname, c.oid, 'SELECT'))`,
	},
	{
		name: "materialized_view_in_api", level: core.AdvisorWarn,
		detail:      "Materialized view %s is readable through the Data API; materialized views do not support row-level security.",
		remediation: "REVOKE SELECT ON %s FROM PUBLIC, anonymous, authenticated;",
		query: `SELECT n.nspname, c.relname` + exposedRelations + `
		  AND c.relkind = 'm'
		  AND EXISTS (SELECT FROM ` + apiRoles + ` r WHERE pg_catalog.has_table_privilege(r.rolname, c.oid, 'SELECT'))`,
	},
	{
		name: "security_definer_function", level: core.AdvisorWarn,
		detail:      "Function %s is SECURITY DEFINER and callable through the Data API (RPC): it runs with its owner's privileges.",
		remediation: "Make %s SECURITY INVOKER, move it to an unexposed schema, or revoke EXECUTE from the Data API's roles.",
		query: `SELECT n.nspname, p.proname || '(' || pg_catalog.pg_get_function_identity_arguments(p.oid) || ')'` + exposedFunctions + `
		  AND p.prosecdef
		  AND EXISTS (SELECT FROM ` + apiRoles + ` r WHERE pg_catalog.has_function_privilege(r.rolname, p.oid, 'EXECUTE'))`,
	},
	{
		name: "function_search_path_mutable", level: core.AdvisorWarn,
		detail:      "Function %s does not set search_path, so its behavior depends on the caller's search_path.",
		remediation: "ALTER FUNCTION %s SET search_path = '';",
		query: `SELECT n.nspname, p.proname || '(' || pg_catalog.pg_get_function_identity_arguments(p.oid) || ')'` + exposedFunctions + `
		  AND NOT EXISTS (SELECT FROM pg_catalog.unnest(p.proconfig) cfg WHERE cfg LIKE 'search_path=%')`,
	},
	{
		name: "extension_in_public", level: core.AdvisorWarn,
		detail:      "Extension %s is installed in an exposed schema, so its functions are callable through the Data API.",
		remediation: "Install %s in another schema (ALTER EXTENSION ... SET SCHEMA extensions, if it is relocatable).",
		query: `SELECT n.nspname, e.extname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace
		WHERE n.nspname = ANY($1::text[]) AND e.extname <> 'plpgsql'`,
	},
	{
		name: "schema_usage_missing", level: core.AdvisorInfo,
		detail:      "Role %s has no USAGE on an exposed schema, so its requests find nothing there.",
		remediation: "GRANT USAGE ON SCHEMA <schema> TO %s; if the role should reach it.",
		query: `SELECT n.nspname, r.rolname FROM pg_catalog.pg_namespace n CROSS JOIN ` + apiRoles + ` r
		WHERE n.nspname = ANY($1::text[]) AND NOT pg_catalog.has_schema_privilege(r.rolname, n.oid, 'USAGE')`,
	},
	{
		name: "table_grants_missing", level: core.AdvisorInfo,
		detail:      "Table %s grants no privileges to the Data API's roles, so the Data API cannot reach it.",
		remediation: "GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO authenticated; if it should be reachable.",
		query: `SELECT n.nspname, c.relname` + exposedRelations + `
		  AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
		  AND NOT EXISTS (SELECT FROM ` + apiRoles + ` r
		    WHERE pg_catalog.has_table_privilege(r.rolname, c.oid, 'SELECT, INSERT, UPDATE, DELETE'))`,
	},
}

// LintDataAPI implements core.DataAPIAdmin. The findings are ordered by
// lint (most severe checks first), then schema and object.
func (a Admin) LintDataAPI(ctx context.Context, t core.DataAPIDatabase, s core.DataAPISetup) ([]core.AdvisorFinding, error) {
	conn, err := a.connect(ctx, t)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	out := []core.AdvisorFinding{}
	for _, l := range lints {
		rows, err := conn.Query(ctx, withRoles+l.query+" ORDER BY 1, 2", s.Schemas, s.Roles)
		if err != nil {
			return nil, fmt.Errorf("dataapi: lint %s: %w", l.name, err)
		}
		var schema, object string
		_, err = pgx.ForEachRow(rows, []any{&schema, &object}, func() error {
			f := core.AdvisorFinding{Lint: l.name, Level: l.level, Schema: schema, Object: object}
			name := q(schema) + "." + q(object)
			switch l.name {
			case "schema_usage_missing":
				name = q(object)
			case "security_definer_function", "function_search_path_mutable":
				name = q(schema) + "." + object
			case "extension_in_public":
				name = object
			}
			f.Detail, f.Remediation = fmt.Sprintf(l.detail, name), fmt.Sprintf(l.remediation, name)
			out = append(out, f)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("dataapi: lint %s: %w", l.name, err)
		}
	}
	return out, nil
}
