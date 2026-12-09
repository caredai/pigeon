package computespec

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/caredai/pigeon/libs/pgident"
)

// Input is everything the control plane knows about one compute start.
type Input struct {
	ProjectID  string
	BranchID   string
	EndpointID string
	// OperationID is the Operation that starts or reconfigures the compute.
	OperationID string

	TenantID   pgident.TenantID
	TimelineID pgident.TimelineID
	Mode       Mode
	// PgVersion is the PostgreSQL major version of the project; it selects
	// the per-version defaults (defaults.go).
	PgVersion int

	// Pageservers holds one entry per shard; an unsharded tenant has one
	// shard with Number 0 and Count 0.
	Pageservers []Shard
	// StripeSize is the shard stripe size in 8 KiB pages; 0 leaves it unset.
	StripeSize uint32

	// Safekeepers are host:port addresses. A primary needs at least one.
	Safekeepers           []string
	SafekeepersGeneration uint32
	// StorageAuthToken is the JWT the compute presents to the pageserver
	// and safekeepers.
	StorageAuthToken string

	Roles     []Role
	Databases []Database
	// DeleteRoles and DeleteDatabases are dropped on a primary with
	// delta operations. They must not also be in Roles or Databases.
	DeleteRoles     []string
	DeleteDatabases []string
	// Settings are postgresql.conf settings on top of compute_ctl's own
	// and the defaults in defaults.go, which they override.
	Settings map[string]string
	// PgBouncer settings, written to pgbouncer.ini by compute_ctl.
	PgBouncer map[string]string

	// SuspendTimeoutSeconds: -1 never suspends; 0 uses compute_ctl's default.
	SuspendTimeoutSeconds int64
	SkipPgCatalogUpdates  bool
	DropSubscriptions     bool
	SwapSizeBytes         uint64
	DiskQuotaBytes        uint64

	// EndpointStorageAddr is endpoint_storage's host:port and
	// EndpointStorageToken the compute's token for it; with them,
	// Autoprewarm loads the LFC state saved there on start, and
	// OffloadLFCIntervalSeconds (0: never) saves it periodically.
	EndpointStorageAddr       string
	EndpointStorageToken      string
	Autoprewarm               bool
	OffloadLFCIntervalSeconds uint64

	// LogsExportHost (host:port), if set, makes compute_ctl forward the
	// compute's Postgres logs there: it sets log_destination to
	// 'stderr,syslog' and has rsyslogd send them over plain TCP in RFC
	// 5424 format (../neon compute_tools/src/rsyslog.rs and
	// config_template/compute_rsyslog_postgres_export_template.conf).
	// compute_ctl fails the start when rsyslogd is not running, as in
	// the Docker compute image.
	LogsExportHost string

	// DefaultPreloadLibraries are the deployment's preloads (Neon's
	// default set is neon, pg_stat_statements, pg_cron and pg_partman_bgw,
	// plus pg_stash_advice on PostgreSQL 19). They are added after
	// PreloadLibraries; one the compute's PostgreSQL version does not
	// have is left out (PreloadableLibraries).
	DefaultPreloadLibraries []string
	// ExtraPreloadLibraries are added to shared_preload_libraries after
	// DefaultPreloadLibraries; only preloadable names are accepted. An
	// anonymized branch's computes preload anon, whose SECURITY LABEL
	// provider and masking functions need it; an endpoint with
	// auto_explain pg_settings preloads auto_explain.
	ExtraPreloadLibraries []string
	// PlainRoles lists roles of Roles that compute_ctl must create as
	// plain roles, outside neon_superuser and without BYPASSRLS: the
	// Data API's authenticator. They go into local_proxy_config, with
	// the provider of the Data API (JWKS).
	PlainRoles []string
	JWKS       *JWKSSettings

	// RemoteExtensions, if set, lets the compute download these
	// extensions on demand; compute_ctl needs --remote-ext-base-url too.
	RemoteExtensions *RemoteExtSpec
}

// preloadable are the libraries a compute may preload, with the first
// PostgreSQL major version whose compute image has them (../neon
// compute/compute-node.Dockerfile).
var preloadable = map[string]int{
	"anon":               17,
	"auto_explain":       14,
	"pg_cron":            14,
	"pg_partman_bgw":     14,
	"pg_stash_advice":    19,
	"pg_stat_statements": 14,
}

// PreloadableLibraries returns the libraries computes of PostgreSQL
// pgVersion may preload, sorted.
func PreloadableLibraries(pgVersion int) []string {
	var out []string
	for lib, v := range preloadable {
		if v <= pgVersion {
			out = append(out, lib)
		}
	}
	slices.Sort(out)
	return out
}

// IsPreloadable reports whether lib is a library some compute may
// preload.
func IsPreloadable(lib string) bool { _, ok := preloadable[lib]; return ok }

// Shard is the pageserver of one tenant shard.
type Shard struct {
	Number, Count uint8
	PageserverID  uint64
	// LibpqURL is postgresql://host:port.
	LibpqURL string
}

// reservedSettings are written by compute_ctl from the spec's typed fields
// (compute_tools/src/config.rs) or must stay under its control; a user
// setting with one of these names would duplicate or override them. Some
// (listen_addresses, shared_preload_libraries) come from the defaults in
// defaults.go, which a user setting must not replace either.
var reservedSettings = map[string]bool{
	"neon.tenant_id":              true,
	"neon.timeline_id":            true,
	"neon.pageserver_connstring":  true,
	"neon.stripe_size":            true,
	"neon.safekeepers":            true,
	"neon.safekeepers_generation": true,
	"neon.project_id":             true,
	"neon.branch_id":              true,
	"neon.endpoint_id":            true,
	"neon.compute_mode":           true,
	"neon.extension_server_port":  true,
	"neon.auth_token":             true,
	"log_destination":             true,
	"hot_standby":                 true,
	"recovery_target_lsn":         true,
	"primary_conninfo":            true,
	"primary_slot_name":           true,
	"listen_addresses":            true,
	"port":                        true,
	"shared_preload_libraries":    true,
	"ssl":                         true,
	"ssl_cert_file":               true,
	"ssl_key_file":                true,
	"include":                     true,
	"include_dir":                 true,
	"include_if_exists":           true,
}

var (
	settingName = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*)?$`)
	optionName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
	identName   = regexp.MustCompile(`^[^\x00]{1,63}$`)
	// Values compute_ctl may write unquoted: integers and reals with an
	// optional unit, and booleans.
	plainValue = regexp.MustCompile(`^(-?[0-9]+(\.[0-9]+)?[a-zA-Z]{0,3}|on|off|true|false)$`)
)

// Build assembles and validates the ComputeSpec for in.
func Build(in Input) (*Spec, error) {
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if in.ProjectID == "" || in.BranchID == "" {
		fail("project and branch ids are required")
	}
	if err := pgident.ValidateEndpointID(in.EndpointID); err != nil {
		fail("endpoint id: %w", err)
	}
	if in.TenantID.IsZero() || in.TimelineID.IsZero() {
		fail("tenant and timeline ids are required")
	}
	switch in.Mode.Kind {
	case ModePrimary:
		if len(in.Safekeepers) == 0 {
			fail("a primary compute needs safekeepers")
		}
	case ModeStatic:
		if !in.Mode.Lsn.IsValid() {
			fail("a static compute needs an LSN")
		}
	case ModeReplica:
	default:
		fail("unknown compute mode %d", in.Mode.Kind)
	}
	if in.SuspendTimeoutSeconds < -1 {
		fail("suspend timeout %d < -1", in.SuspendTimeoutSeconds)
	}
	if in.LogsExportHost != "" {
		if err := ValidateHostPort(in.LogsExportHost); err != nil {
			fail("logs export host: %w", err)
		}
	}
	if in.RemoteExtensions != nil {
		if err := in.RemoteExtensions.Validate(); err != nil {
			fail("%w", err)
		}
	}
	for _, name := range in.PlainRoles {
		if !slices.ContainsFunc(in.Roles, func(r Role) bool { return r.Name == name }) {
			fail("plain role %q is not a role of the spec", name)
		}
	}

	ps, err := pageservers(in.Pageservers, in.StripeSize)
	if err != nil {
		errs = append(errs, err)
	}

	roles := make([]Role, 0, len(in.Roles))
	seenRole := map[string]bool{}
	for _, r := range in.Roles {
		if !identName.MatchString(r.Name) || seenRole[r.Name] {
			fail("role %q: invalid or duplicate name", r.Name)
		}
		seenRole[r.Name] = true
		if r.EncryptedPassword != nil && !strings.HasPrefix(*r.EncryptedPassword, "SCRAM-SHA-256$") {
			fail("role %q: password is not a SCRAM-SHA-256 verifier", r.Name)
		}
		if err := checkOptions(r.Options); err != nil {
			fail("role %q: %w", r.Name, err)
		}
		if r.Options == nil {
			r.Options = []GenericOption{}
		}
		roles = append(roles, r)
	}
	dbs := make([]Database, 0, len(in.Databases))
	seenDB := map[string]bool{}
	for _, d := range in.Databases {
		if !identName.MatchString(d.Name) || seenDB[d.Name] {
			fail("database %q: invalid or duplicate name", d.Name)
		}
		seenDB[d.Name] = true
		if !seenRole[d.Owner] {
			fail("database %q: owner %q is not a role of this spec", d.Name, d.Owner)
		}
		if err := checkOptions(d.Options); err != nil {
			fail("database %q: %w", d.Name, err)
		}
		if d.Options == nil {
			d.Options = []GenericOption{}
		}
		dbs = append(dbs, d)
	}

	var delta []DeltaOp
	for _, name := range in.DeleteDatabases {
		if !identName.MatchString(name) || seenDB[name] {
			fail("deleted database %q: invalid name or still listed", name)
		}
		delta = append(delta, DeltaOp{Action: DeltaDeleteDB, Name: name})
	}
	for _, name := range in.DeleteRoles {
		if !identName.MatchString(name) || seenRole[name] {
			fail("deleted role %q: invalid name or still listed", name)
		}
		delta = append(delta, DeltaOp{Action: DeltaDeleteRole, Name: name})
	}

	merged, ok := baseSettings(in.PgVersion, in.Mode.Kind)
	if !ok {
		fail("PostgreSQL version %d: no compute defaults", in.PgVersion)
		merged = map[string]string{}
	}
	preload := func(lib string) {
		if cur := merged["shared_preload_libraries"]; !slices.Contains(strings.Split(cur, ","), lib) {
			merged["shared_preload_libraries"] = cur + "," + lib
		}
	}
	for _, lib := range in.DefaultPreloadLibraries {
		v, ok := preloadable[lib]
		switch {
		case !ok:
			fail("default preload library %q is not allowed", lib)
		case v <= in.PgVersion:
			preload(lib)
		}
	}
	for _, lib := range in.ExtraPreloadLibraries {
		if v, ok := preloadable[lib]; !ok || v > in.PgVersion {
			fail("preload library %q is not allowed on PostgreSQL %d", lib, in.PgVersion)
			continue
		}
		preload(lib)
	}
	for name, v := range in.Settings {
		if !settingName.MatchString(name) || reservedSettings[name] {
			fail("setting %q: invalid or managed by compute_ctl", name)
			continue
		}
		merged[name] = v
	}
	settings := make([]GenericOption, 0, len(merged))
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		settings = append(settings, Setting(name, merged[name]))
	}
	for name, v := range in.PgBouncer {
		if !settingName.MatchString(name) || strings.ContainsAny(v, "\x00\r\n") {
			fail("pgbouncer setting %q: invalid name or value", name)
		}
	}

	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("computespec: %w", err)
	}

	tenant, timeline := in.TenantID, in.TimelineID
	s := &Spec{
		FormatVersion:                FormatVersion,
		Features:                     []string{},
		Cluster:                      Cluster{ClusterID: ptr(in.EndpointID), Name: ptr(in.EndpointID), Roles: roles, Databases: dbs, Settings: settings},
		SkipPgCatalogUpdate:          in.SkipPgCatalogUpdates,
		TenantID:                     &tenant,
		TimelineID:                   &timeline,
		PageserverConnectionInfo:     ps,
		ProjectID:                    ptr(in.ProjectID),
		BranchID:                     ptr(in.BranchID),
		EndpointID:                   ptr(in.EndpointID),
		SafekeeperConnstrings:        slices.Clone(in.Safekeepers),
		Mode:                         in.Mode,
		PgbouncerSettings:            maps.Clone(in.PgBouncer),
		ReconfigureConcurrency:       1,
		DropSubscriptionsBeforeStart: in.DropSubscriptions,
		SuspendTimeoutSeconds:        in.SuspendTimeoutSeconds,
		DeltaOperations:              delta,
	}
	if s.SafekeeperConnstrings == nil {
		s.SafekeeperConnstrings = []string{}
	}
	if in.OperationID != "" {
		s.OperationUUID = ptr(in.OperationID)
	}
	if in.SafekeepersGeneration != 0 {
		s.SafekeepersGeneration = ptr(in.SafekeepersGeneration)
	}
	if in.StorageAuthToken != "" {
		s.StorageAuthToken = ptr(in.StorageAuthToken)
	}
	if (in.Autoprewarm || in.OffloadLFCIntervalSeconds != 0) && (in.EndpointStorageAddr == "" || in.EndpointStorageToken == "") {
		return nil, fmt.Errorf("computespec: prewarm and LFC offload need an endpoint_storage address and token")
	}
	if in.EndpointStorageAddr != "" {
		s.EndpointStorageAddr = ptr(in.EndpointStorageAddr)
	}
	if in.EndpointStorageToken != "" {
		s.EndpointStorageToken = ptr(in.EndpointStorageToken)
	}
	if in.LogsExportHost != "" {
		s.LogsExportHost = ptr(in.LogsExportHost)
	}
	s.RemoteExtensions = in.RemoteExtensions
	if len(in.PlainRoles) > 0 {
		j := JWKSSettings{ID: "pigeon", ProviderName: "pigeon", JWKSURL: "https://localhost/.well-known/jwks.json"}
		if in.JWKS != nil {
			j = *in.JWKS
		}
		j.RoleNames = slices.Clone(in.PlainRoles)
		s.LocalProxyConfig = &LocalProxySpec{JWKS: []JWKSSettings{j}}
	}
	s.Autoprewarm = in.Autoprewarm
	if in.OffloadLFCIntervalSeconds != 0 {
		s.OffloadLFCIntervalSeconds = ptr(in.OffloadLFCIntervalSeconds)
	}
	if in.SwapSizeBytes != 0 {
		s.SwapSizeBytes = ptr(in.SwapSizeBytes)
	}
	if in.DiskQuotaBytes != 0 {
		s.DiskQuotaBytes = ptr(in.DiskQuotaBytes)
	}
	return s, nil
}

// Setting returns the GenericOption for one postgresql.conf setting. Values
// that are plain numbers or booleans keep their literal form; everything
// else is typed "string", which compute_ctl quotes and escapes, so a value
// can never inject further lines into postgresql.conf.
func Setting(name, value string) GenericOption {
	vartype := "string"
	if plainValue.MatchString(value) {
		vartype = "integer"
		if value == "on" || value == "off" || value == "true" || value == "false" {
			vartype = "bool"
		}
	}
	return GenericOption{Name: name, Value: ptr(value), Vartype: vartype}
}

// checkOptions rejects role and database options that compute_ctl would
// splice into SQL unescaped: it quotes a value only when vartype is
// "string" (compute_tools/src/pg_helpers.rs, to_pg_option).
func checkOptions(opts []GenericOption) error {
	for _, o := range opts {
		if !optionName.MatchString(o.Name) {
			return fmt.Errorf("option %q: invalid name", o.Name)
		}
		if o.Value != nil && o.Vartype != "string" && !plainValue.MatchString(*o.Value) {
			return fmt.Errorf("option %q: value %q must have vartype string", o.Name, *o.Value)
		}
	}
	return nil
}

func pageservers(shards []Shard, stripe uint32) (*PageserverConnectionInfo, error) {
	if len(shards) == 0 {
		return nil, errors.New("at least one pageserver shard is required")
	}
	count := shards[0].Count
	want := max(int(count), 1)
	info := &PageserverConnectionInfo{
		ShardCount:     count,
		Shards:         make(map[string]ShardServer, len(shards)),
		PreferProtocol: "libpq",
	}
	if stripe != 0 {
		info.StripeSize = ptr(stripe)
	}
	for _, sh := range shards {
		if sh.Count != count || int(sh.Number) >= want {
			return nil, fmt.Errorf("shard %d/%d does not belong to a %d-shard tenant", sh.Number, sh.Count, count)
		}
		if !strings.HasPrefix(sh.LibpqURL, "postgresql://") && !strings.HasPrefix(sh.LibpqURL, "postgres://") {
			return nil, fmt.Errorf("shard %d: pageserver URL %q is not a postgresql:// URL", sh.Number, sh.LibpqURL)
		}
		key := ShardKey(sh.Number, sh.Count)
		if _, dup := info.Shards[key]; dup {
			return nil, fmt.Errorf("shard %s listed twice", key)
		}
		info.Shards[key] = ShardServer{Pageservers: []PageserverConn{{ID: ptr(sh.PageserverID), LibpqURL: ptr(sh.LibpqURL)}}}
	}
	if len(info.Shards) != want {
		return nil, fmt.Errorf("got %d of %d shards", len(info.Shards), want)
	}
	return info, nil
}

func ptr[T any](v T) *T { return &v }

// ValidateHostPort checks a host:port the way compute_ctl's rsyslog
// configuration takes it: a host name or IP literal and a port 1–65535,
// with no character that would break the generated config.
func ValidateHostPort(hp string) error {
	host, port, err := net.SplitHostPort(hp)
	if err != nil {
		return fmt.Errorf("%q: %w", hp, err)
	}
	if host == "" || strings.ContainsAny(host, " \t\"'\\/\x00\r\n") {
		return fmt.Errorf("%q: invalid host", hp)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("%q: invalid port", hp)
	}
	return nil
}
