package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"time"
)

// Roles of the Data API (architecture §4.7). Users cannot create spec
// roles of these names (ValidateRoleName): a spec role joins
// neon_superuser with BYPASSRLS, which would defeat row-level security.
const (
	// DataAPIAuthenticatorRole is the LOGIN role PostgREST connects as,
	// through the proxy. The spec lists it in local_proxy_config, so
	// compute_ctl creates it as a plain role, outside neon_superuser
	// (compute_tools/src/spec_apply.rs). It can only SET ROLE to the
	// roles below.
	DataAPIAuthenticatorRole = "authenticator"
	// DataAPIAnonymousRole is the default role of requests without a
	// JWT (db-anon-role), DataAPIAuthenticatedRole the role of requests
	// whose JWT names it (the role claim). Pigeon creates both NOLOGIN
	// with SQL, as Neon's Data API does.
	DataAPIAnonymousRole     = "anonymous"
	DataAPIAuthenticatedRole = "authenticated"
	// DataAPIAdminRole is Pigeon's internal role on a branch with a Data
	// API: a spec role (a neon_superuser member) whose password only
	// Pigeon knows, sealed in the DataAPI. Pigeon connects as it
	// directly to the compute, not through the proxy (which knows no
	// such role), to set the database up and to run the advisors.
	DataAPIAdminRole = "pigeon_data_api"
)

// DataAPIStatus is the state of a branch's Data API.
type DataAPIStatus string

const (
	// DataAPIProvisioning: enabled; apply_data_api has not finished.
	DataAPIProvisioning DataAPIStatus = "provisioning"
	// DataAPIReady: PostgREST runs with the stored configuration.
	DataAPIReady DataAPIStatus = "ready"
	// DataAPIFailed: the last apply_data_api failed; Error says why.
	DataAPIFailed DataAPIStatus = "failed"
	// DataAPIDisabled: turned off. The row stays so later specs drop the
	// Data API's login roles.
	DataAPIDisabled DataAPIStatus = "disabled"
)

// DataAPI is a branch's managed Data API: a PostgREST instance serving
// one database of the branch over HTTP, authenticating requests with
// JWTs from external identity providers (architecture §4.7).
type DataAPI struct {
	BranchID  string
	ProjectID string
	// Database is the one database it serves.
	Database string
	// ProviderName names the identity provider, for display.
	ProviderName string
	// JWKSURLs are https URLs of the providers' JSON Web Key Sets; JWKS
	// is an inline public key set. Pigeon merges both into PostgREST's
	// jwt-secret when it applies the configuration.
	JWKSURLs []string
	JWKS     []byte
	// JWTAudience, if set, must be the JWT's aud claim.
	JWTAudience string
	// JWTAudiences lists all accepted JWT aud values (superset of JWTAudience).
	JWTAudiences []string
	// Schemas are the exposed schemas, the first one the default.
	Schemas []string
	// AnonRole is the role of requests without a JWT.
	AnonRole string
	// MaxRows caps the rows a request returns; 0 is unlimited.
	MaxRows int32
	// SchemaAutoReload reloads PostgREST's schema cache after every DDL
	// statement (an event trigger with NOTIFY pgrst). PostgREST then
	// holds a LISTEN connection that keeps the compute from suspending.
	SchemaAutoReload bool
	Status           DataAPIStatus
	Error            string
	// Generation grows with every change of the configuration, so an
	// apply_data_api only records the status of what it applied.
	Generation int64
	// AuthenticatorVerifier and AdminVerifier are the SCRAM verifiers of
	// the two login roles; the sealed passwords are their plaintexts,
	// sealed by a SecretBox (DataAPISecretAAD).
	AuthenticatorVerifier       string
	SealedAuthenticatorPassword []byte
	AdminVerifier               string
	SealedAdminPassword         []byte
	CreatedAt                   time.Time
	UpdatedAt                   time.Time
}

// Enabled reports whether the Data API should run.
func (d *DataAPI) Enabled() bool { return d.Status != DataAPIDisabled }

// EffectiveAudiences returns the deduplicated list of accepted JWT audiences,
// combining JWTAudiences and the single JWTAudience field.
func (d *DataAPI) EffectiveAudiences() []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range d.JWTAudiences {
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	if d.JWTAudience != "" && !seen[d.JWTAudience] {
		out = append(out, d.JWTAudience)
	}
	return out
}

// DataAPISecretAAD binds a sealed Data API password to its branch and
// role.
func DataAPISecretAAD(branchID, role string) []byte {
	return []byte("pigeon/data-api/" + branchID + "/" + role)
}

// DataAPIStore is the part of Tx that holds Data APIs.
type DataAPIStore interface {
	// GetDataAPI returns a branch's Data API, or ErrNotFound.
	GetDataAPI(ctx context.Context, branchID string) (DataAPI, error)
	// PutDataAPI creates or replaces a branch's Data API; the branch must
	// exist. CreatedAt is kept on a replace.
	PutDataAPI(ctx context.Context, d *DataAPI) error
	// SetDataAPIStatus writes Status and Error if the stored Generation is
	// still generation, and reports whether it did.
	SetDataAPIStatus(ctx context.Context, branchID string, generation int64, status DataAPIStatus, errMsg string, at time.Time) (bool, error)
	// DeleteDataAPI deletes a branch's Data API; deleting none is not an
	// error.
	DeleteDataAPI(ctx context.Context, branchID string) error
	// ListDataAPIs returns the Data APIs of a project's branches, in
	// branch ID order.
	ListDataAPIs(ctx context.Context, projectID string) ([]DataAPI, error)
}

// DataAPIRuntime runs one PostgREST per branch with a Data API (Docker:
// a container on the compute network; NeonVM: a Deployment and Service
// in the compute namespace).
type DataAPIRuntime interface {
	// ApplyDataAPI ensures the branch's PostgREST runs l. It is
	// idempotent: an instance with the same configuration is kept,
	// another one is replaced. It returns once the instance is
	// scheduled, not when it is ready (DataAPIInstance.AdminAddr serves
	// /ready).
	ApplyDataAPI(ctx context.Context, l DataAPILaunch) (DataAPIInstance, error)
	// InspectDataAPI returns the branch's instance, or ErrNotFound.
	InspectDataAPI(ctx context.Context, branchID string) (DataAPIInstance, error)
	// ReloadDataAPISchema makes the branch's PostgREST reload its schema
	// cache. ErrNotFound when the branch has no instance.
	ReloadDataAPISchema(ctx context.Context, branchID string) error
	// StopDataAPI removes the branch's instance; none is not an error.
	StopDataAPI(ctx context.Context, branchID string) error
	// ListDataAPIs returns every instance the runtime manages, so the
	// reaper finds the ones whose Data API is gone.
	ListDataAPIs(ctx context.Context) ([]DataAPIInstance, error)
}

// DataAPILaunch is a PostgREST configuration: Config holds its settings
// by PostgREST name (db-schemas, jwt-aud, ...), Secrets the ones that
// carry credentials (db-uri, jwt-secret), which a runtime keeps out of
// plain sight where it can (a Kubernetes Secret).
type DataAPILaunch struct {
	ProjectID string
	BranchID  string
	// Image overrides the runtime's PostgREST image; empty uses it.
	Image   string
	Config  map[string]string
	Secrets map[string]string
}

// Hash identifies the launch's configuration: an instance runs it when
// its hash is the same.
func (l *DataAPILaunch) Hash() string {
	h := sha256.New()
	write := func(kind string, m map[string]string) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			_, _ = h.Write([]byte(kind + "\x00" + k + "\x00" + m[k] + "\x00"))
		}
	}
	_, _ = h.Write([]byte(l.Image + "\x00"))
	write("c", l.Config)
	write("s", l.Secrets)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// DataAPIInstance is a branch's PostgREST as a runtime reports it.
type DataAPIInstance struct {
	ProjectID string
	BranchID  string
	// ConfigHash is the DataAPILaunch.Hash it runs.
	ConfigHash string
	Phase      ComputePhase
	// Addr is PostgREST's API (host:port), set while some replica
	// serves, also during a rollout. AdminAddr is its admin server
	// (/ready, /live), set only once the current configuration runs. Both
	// are reachable by Pigeon; empty until then.
	Addr      string
	AdminAddr string
	Error     string
}

// DataAPIDatabase is a database on a running compute and the credentials
// of DataAPIAdminRole there.
type DataAPIDatabase struct {
	// Addr is the compute's PostgreSQL host:port.
	Addr     string
	Database string
	User     string
	Password string
}

// DataAPISetup is what the database of a Data API needs.
type DataAPISetup struct {
	// Roles are the NOLOGIN roles the authenticator may switch to: the
	// anonymous and authenticated roles, and AnonRole when it is another.
	Roles []string
	// Schemas are the exposed schemas, for the advisors.
	Schemas []string
	// AutoReload installs the event trigger that reloads PostgREST's
	// schema cache after DDL; false removes it.
	AutoReload bool
}

// AdvisorLevel is how serious an advisor finding is, as in Neon's and
// Supabase's database advisors.
type AdvisorLevel string

const (
	AdvisorError AdvisorLevel = "ERROR"
	AdvisorWarn  AdvisorLevel = "WARN"
	AdvisorInfo  AdvisorLevel = "INFO"
)

// AdvisorFinding is one problem a database advisor lint found.
type AdvisorFinding struct {
	// Lint names the check, after Supabase's splinter lints
	// (rls_disabled_in_public, ...).
	Lint  string
	Level AdvisorLevel
	// Schema and Object locate the finding (Object may be "schema.name"
	// of a function with its arguments).
	Schema string
	Object string
	// Detail says what is wrong, Remediation what to do.
	Detail      string
	Remediation string
}

// DataAPIAdmin runs the Data API's SQL on a branch's compute
// (libs/neon/dataapi).
type DataAPIAdmin interface {
	// SetupDataAPI prepares t.Database idempotently: pg_session_jwt and
	// its auth schema, the NOLOGIN roles granted to the authenticator,
	// and the schema reload trigger.
	SetupDataAPI(ctx context.Context, t DataAPIDatabase, s DataAPISetup) error
	// LintDataAPI runs the security advisor lints over the exposed
	// schemas.
	LintDataAPI(ctx context.Context, t DataAPIDatabase, s DataAPISetup) ([]AdvisorFinding, error)
}

// Limits of a Data API's configuration.
const (
	MaxDataAPIJWKSURLs   = 4
	MaxDataAPISchemas    = 16
	MaxDataAPIJWKSBytes  = 64 << 10
	maxDataAPIURLLen     = 2048
	maxDataAPIAudience   = 256
	maxDataAPIProvider   = 64
	MaxDataAPIJWKSKeys   = 32
	MaxDataAPIMaxRows    = 1_000_000
	dataAPIProviderChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 ._-"
)

// ValidateDataAPI checks a Data API's configuration on its own: at least
// one key source, https JWKS URLs, a public JWKS, valid identifiers.
func ValidateDataAPI(d *DataAPI) error {
	if err := ValidateDatabaseName(d.Database); err != nil {
		return err
	}
	if len(d.JWKSURLs) == 0 && len(d.JWKS) == 0 {
		return invalidf("a Data API needs jwks_urls, jwks or both")
	}
	if len(d.JWKSURLs) > MaxDataAPIJWKSURLs {
		return invalidf("at most %d jwks_urls", MaxDataAPIJWKSURLs)
	}
	for _, s := range d.JWKSURLs {
		if err := validateJWKSURL(s); err != nil {
			return err
		}
	}
	if len(d.JWKS) > 0 {
		if _, err := ParsePublicJWKS(d.JWKS); err != nil {
			return err
		}
	}
	if len(d.ProviderName) > maxDataAPIProvider {
		return invalidf("provider_name is longer than %d bytes", maxDataAPIProvider)
	}
	for _, r := range d.ProviderName {
		if !bytes.ContainsRune([]byte(dataAPIProviderChars), r) {
			return invalidf("provider_name may contain only letters, digits, spaces, '.', '_' and '-'")
		}
	}
	if len(d.JWTAudience) > maxDataAPIAudience {
		return invalidf("jwt_audience is longer than %d bytes", maxDataAPIAudience)
	}
	for _, r := range d.JWTAudience {
		if r < 0x20 || r == 0x7f {
			return invalidf("jwt_audience contains a control character")
		}
	}
	if len(d.JWTAudiences) > 16 {
		return invalidf("at most 16 jwt_audiences")
	}
	for _, a := range d.JWTAudiences {
		if a == "" || len(a) > maxDataAPIAudience {
			return invalidf("jwt_audiences entries must be 1–%d bytes", maxDataAPIAudience)
		}
		for _, r := range a {
			if r < 0x20 || r == 0x7f {
				return invalidf("jwt_audiences entry contains a control character")
			}
		}
	}
	if len(d.Schemas) == 0 || len(d.Schemas) > MaxDataAPISchemas {
		return invalidf("a Data API exposes 1–%d schemas", MaxDataAPISchemas)
	}
	seen := map[string]bool{}
	for _, s := range d.Schemas {
		if err := validateIdentifier("schema", s); err != nil {
			return err
		}
		if s == "auth" || s == "information_schema" || len(s) >= 3 && s[:3] == "pg_" {
			return invalidf("schema %q cannot be exposed", s)
		}
		if seen[s] {
			return invalidf("schema %q given twice", s)
		}
		seen[s] = true
	}
	if err := validateIdentifier("role", d.AnonRole); err != nil {
		return err
	}
	if d.AnonRole != DataAPIAnonymousRole && d.AnonRole != DataAPIAuthenticatedRole && ValidateRoleName(d.AnonRole) != nil {
		return invalidf("db_anon_role %q is reserved", d.AnonRole)
	}
	if d.MaxRows < 0 || d.MaxRows > MaxDataAPIMaxRows {
		return invalidf("db_max_rows must be 0 (unlimited) to %d", MaxDataAPIMaxRows)
	}
	return nil
}

func validateJWKSURL(s string) error {
	if s == "" || len(s) > maxDataAPIURLLen {
		return invalidf("jwks_urls must be 1–%d bytes", maxDataAPIURLLen)
	}
	u, err := url.Parse(s)
	if err != nil {
		return invalidf("jwks_urls: %v", err)
	}
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return invalidf("jwks_urls must be https URLs with a host and no user info or fragment")
	}
	return nil
}

// JWK is the part of a JSON Web Key Pigeon checks; the key itself is
// kept as given.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv,omitempty"`
	Kid string `json:"kid,omitempty"`
	// Private parts: a public key set has none of them.
	D  string `json:"d,omitempty"`
	P  string `json:"p,omitempty"`
	Q  string `json:"q,omitempty"`
	DP string `json:"dp,omitempty"`
	DQ string `json:"dq,omitempty"`
	QI string `json:"qi,omitempty"`
	K  string `json:"k,omitempty"`
}

// ParsePublicJWKS parses a JSON Web Key Set ({"keys": [...]}) and checks
// that it holds 1–MaxDataAPIJWKSKeys public asymmetric keys: OKP Ed25519
// (EdDSA), EC P-256/P-384/P-521 or RSA. It returns the keys as given.
func ParsePublicJWKS(b []byte) ([]json.RawMessage, error) {
	if len(b) > MaxDataAPIJWKSBytes {
		return nil, invalidf("jwks is larger than %d bytes", MaxDataAPIJWKSBytes)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(b, &set); err != nil {
		return nil, invalidf("jwks is not a JSON Web Key Set: %v", err)
	}
	if len(set.Keys) == 0 || len(set.Keys) > MaxDataAPIJWKSKeys {
		return nil, invalidf("jwks must hold 1–%d keys", MaxDataAPIJWKSKeys)
	}
	for i, raw := range set.Keys {
		var k JWK
		if err := json.Unmarshal(raw, &k); err != nil {
			return nil, invalidf("jwks key %d: %v", i, err)
		}
		if k.D != "" || k.P != "" || k.Q != "" || k.DP != "" || k.DQ != "" || k.QI != "" || k.K != "" {
			return nil, invalidf("jwks key %d holds private or symmetric key material; give public keys only", i)
		}
		switch k.Kty {
		case "OKP":
			if k.Crv != "Ed25519" {
				return nil, invalidf("jwks key %d: OKP keys must be Ed25519", i)
			}
		case "EC":
			if k.Crv != "P-256" && k.Crv != "P-384" && k.Crv != "P-521" {
				return nil, invalidf("jwks key %d: EC keys must be P-256, P-384 or P-521", i)
			}
		case "RSA":
		default:
			return nil, invalidf("jwks key %d: kty must be OKP, EC or RSA", i)
		}
	}
	return set.Keys, nil
}
