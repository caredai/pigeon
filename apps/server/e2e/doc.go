// Package e2e holds the end-to-end test of the Phase 1a loop (roadmap
// Phase 1a exit criteria) against the deploy/compose stack: create a
// project, connect through the Neon proxy (which wakes a compute) and run
// SQL, create and drop a role on the running compute (apply_config through
// compute_ctl /configure, with no restart), create a branch with its own
// compute and query it, let the compute suspend on idle, and wake it again
// with concurrent connections. The wake-up must start exactly one compute:
// all connections reach one PostgreSQL instance, and the Docker events
// since the suspend show one create and one start of the endpoint's
// container (read from the Docker API, which the test needs). It also measures branch creation,
// excluding compute start, and checks its p95. With the storcon topology
// (compose.yaml's default) it checks that the project's and the branch's
// computes stream WAL to the safekeepers storage_controller placed their
// timelines on, with its generation: Pigeon recorded them at timeline
// creation and the compute spec took them from there. TestPageserverMove
// moves a running compute's tenant to compose.yaml's other pageserver
// with the storage controller's migrate API and checks that the same
// PostgreSQL instance switches to it (notify-attach, then apply_config)
// and keeps reading and writing. TestProjectSuspension suspends a project
// and checks that the proxy refuses new connections within seconds and
// that the open session ends. TestPrewarm checks that a restarted compute
// prewarms its LFC from the state the old one offloaded to
// endpoint_storage. TestSnapshots takes a snapshot
// of a root branch, writes more, restores it to a new branch
// (detach_ancestor makes that timeline a root in storage) and onto the
// root branch, checks that the backup branch keeps the later writes, and
// deletes the snapshot. TestAnonymize creates a table of personal data
// and one that references it, creates an anonymized branch with masking
// rules (the compute image's anon extension, which Pigeon preloads on the
// branch's computes), and checks that the values are masked, that the foreign key still holds
// and is validated, that the internal role is gone, and that the parent is
// unchanged; then it replaces the rules and masks the branch again.
// TestDataAPI enables the Data API with an Ed25519
// JWKS and checks row-level security per user through the gateway
// (architecture §4.7); it needs postgrest/postgrest:v16.7 locally.
// TestWebhooks checks that the stack's webhook-sink receives signed
// operation.status webhooks of a new project and a usage.batch with its
// compute usage. TestTelemetryExport points a project's metrics export at
// the sink's OTLP receiver and waits for its compute_ctl metrics.
//
// The test runs only with PIGEON_TEST_E2E=1, and skips when the Neon
// storage image or the compute image is not present locally. It never
// starts, stops or pulls anything: it talks to a running stack. From the
// repository root:
//
//	# Images, once (see the header of deploy/compose/compose.yaml):
//	#   neon:local and pigeon/compute-node-v19:local
//	mkdir -p deploy/compose/secrets
//	test -s deploy/compose/secrets/signing-key.pem ||
//	  openssl genpkey -algorithm ed25519 -out deploy/compose/secrets/signing-key.pem
//	docker compose -f deploy/compose/compose.yaml up -d --pull never --build
//	cd apps/server && PIGEON_TEST_E2E=1 go test -count=1 -v -timeout 30m ./e2e/
//	docker compose -f deploy/compose/compose.yaml down -v
//
// The test waits up to two minutes for Pigeon's /readyz, so it can run
// right after `up`. The variables of compose.yaml (NEON_IMAGE, PROXY_IMAGE, COMPUTE_TAG,
// COMPUTE_IMAGE, PIGEON_API_TOKEN, PIGEON_PORT, PROXY_PORT, ...) select
// the images the test checks and the addresses it uses, with the same
// defaults. The test reads:
//
//	PIGEON_TEST_E2E            1 to run
//	PIGEON_E2E_API_URL         API base URL (http://127.0.0.1:$PIGEON_PORT, port 8080)
//	PIGEON_API_TOKEN           API key (dev-api-token)
//	PROXY_PORT                 proxy port on 127.0.0.1 (5432)
//	PIGEON_E2E_PROXY_HOST      address the test dials for the proxy
//	                           (127.0.0.1); the endpoint name still goes in
//	                           the TLS SNI
//	PIGEON_E2E_TOPOLOGY        storcon (default, compose.yaml) or static (with
//	                           compose.static.yaml): static skips the
//	                           safekeeper check
//	PIGEON_E2E_STORCON_URL     storage controller (http://127.0.0.1:$STORCON_PORT,
//	                           port 1234)
//	PIGEON_E2E_SIGNING_KEY_FILE  the stack's signing key, to sign the storage
//	                           controller tokens (storcon topology only;
//	                           ../../../deploy/compose/secrets/signing-key.pem)
//	PIGEON_E2E_PG_VERSION      project pg_version (19; 17 with a baseline image
//	                           and PIGEON_ALLOW_BASELINE=true on the stack)
//	PIGEON_E2E_BRANCH_RUNS     branch creations to measure (20)
//	PIGEON_E2E_BRANCH_P95      p95 the measurement must stay under (1s)
//	PIGEON_E2E_SUSPEND_WAIT    how long to wait for the idle suspend beyond the
//	                           60 s suspend timeout (5m)
//	PIGEON_E2E_WAKE_CONNS      concurrent connections for the wake-up (20)
//	PIGEON_E2E_WEBHOOK_SINK_URL  webhook-sink (http://127.0.0.1:$WEBHOOK_SINK_PORT,
//	                           port 8090)
//	PIGEON_E2E_USAGE_WAIT      how long to wait for the usage webhook and the
//	                           OTLP push (3m)
//	PIGEON_E2E_OTLP_RECEIVER   the sink's OTLP receiver as Pigeon reaches it
//	                           (http://webhook-sink:8090/otlp)
//	PIGEON_E2E_RUNTIME         docker (default, deploy/compose) or neonvm
//	                           (deploy/k3d): neonvm counts new VirtualMachines
//	                           instead of Docker events and checks the Data
//	                           API's PostgREST Deployment instead of its
//	                           container
//	PIGEON_E2E_KUBECONFIG      kubeconfig for neonvm ($KUBECONFIG, else
//	                           ~/.kube/config)
//	PIGEON_E2E_NEONVM_NAMESPACE  namespace of the compute VMs and PostgREST
//	                           Deployments (pigeon-computes)
//	PIGEON_E2E_MAX_COLD_WAKE   bound on a cold wake-up through the proxy (2s;
//	                           a VM boots first, so NeonVM needs more)
//	PIGEON_E2E_COLD_RUNS       runs of TestColdStart, which is skipped unless
//	                           this is set
//	PIGEON_E2E_COLD_P99        p99 TestColdStart must stay under (unset: only
//	                           reported)
//
// The connection URIs use <endpoint_id>.localtest.me, a public name for
// 127.0.0.1. The test does not resolve it: it dials PIGEON_E2E_PROXY_HOST
// and sends the name only as SNI, so a host proxy tool with fake-IP DNS
// (AGENTS.md) does not break it. Clients such as psql still resolve it.
package e2e
