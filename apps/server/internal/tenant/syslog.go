package tenant

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/metric"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/caredai/pigeon/libs/core"
)

// ReceiverConfig configures a Receiver. Zero limits take the defaults.
type ReceiverConfig struct {
	// Addr is the TCP address to listen on, such as ":10514".
	Addr     string
	Targets  Targets
	Computes Computes
	Exporter *Exporter
	// Refresh is how often the receiver relearns which compute has which
	// address and which projects export logs (default 15 s).
	Refresh time.Duration
	// FlushInterval is how long records wait for a fuller batch
	// (default 5 s).
	FlushInterval time.Duration
	// MaxBatch is the most records in one export request (default 1000).
	MaxBatch int
	// MaxBuffered is the most records buffered per project; more are
	// dropped (default 10000).
	MaxBuffered int
	// MaxConns bounds the open connections (default 4096).
	MaxConns int
	// MaxLineBytes bounds one syslog message; longer ones are cut
	// (default 64 KiB).
	MaxLineBytes int
	// MaxExports bounds the export requests in flight (default 16).
	MaxExports int
	// TLSConfig, when non-nil, wraps the syslog listener in TLS.
	TLSConfig *tls.Config
	// MaxLogsPerSecond caps sustained log records per project per second
	// (default 1000; negative disables rate limiting).
	MaxLogsPerSecond float64
	// LogBurst caps burst log records per project (default 2000).
	LogBurst int
	// Retry configures the retries and the buffer of failed exports.
	Retry         RetryConfig
	Log           *slog.Logger
	MeterProvider metric.MeterProvider
	Now           func() time.Time
}

// Receiver is the collector at a compute's logs_export_host: compute_ctl
// configures rsyslogd to forward the Postgres log over plain TCP, one RFC
// 5424 message per line (../neon compute_tools/src/config_template/
// compute_rsyslog_postgres_export_template.conf, RSYSLOG_SyslogProtocol23Format).
// The stream carries no tenant identity and no credentials, so the
// receiver tells computes apart by source address: it accepts only
// connections from the Postgres address of a running compute whose
// project exports logs, and closes a connection once its address no
// longer maps to the same compute. Records are batched per project and
// pushed to the project's OTLP /v1/logs; when a receiver is slow or down
// the batches are retried and kept for later flushes, within the bounds
// of RetryConfig, never without bound.
type Receiver struct {
	cfg ReceiverConfig
	m   *instruments
	out *outbox

	ln net.Listener

	mu      sync.RWMutex
	sources map[netip.Addr]core.ComputeInstance
	dests   map[string]dest // by project ID

	bufMu    sync.Mutex
	bufs     map[string]*logBuffer
	flushNow chan struct{}

	connMu sync.Mutex
	conns  map[net.Conn]struct{}
	connWG sync.WaitGroup

	exportSem chan struct{}
	exportWG  sync.WaitGroup
}

type logBuffer struct {
	recs       []logEntry
	inflight   bool
	tokens     float64
	lastRefill time.Time
}

type logEntry struct {
	src core.ComputeInstance
	rec *logspb.LogRecord
}

// NewReceiver returns a Receiver; Listen or Run binds it.
func NewReceiver(cfg ReceiverConfig) (*Receiver, error) {
	if cfg.Targets == nil || cfg.Computes == nil || cfg.Exporter == nil || cfg.Addr == "" {
		return nil, errors.New("tenant: log receiver needs Addr, Targets, Computes and an Exporter")
	}
	if cfg.Refresh <= 0 {
		cfg.Refresh = 15 * time.Second
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}
	if cfg.MaxBatch <= 0 {
		cfg.MaxBatch = 1000
	}
	if cfg.MaxBuffered <= 0 {
		cfg.MaxBuffered = 10000
	}
	if cfg.MaxConns <= 0 {
		cfg.MaxConns = 4096
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = 64 << 10
	}
	if cfg.MaxExports <= 0 {
		cfg.MaxExports = 16
	}
	if cfg.MaxLogsPerSecond == 0 {
		cfg.MaxLogsPerSecond = 1000
	}
	if cfg.MaxLogsPerSecond > 0 && cfg.LogBurst <= 0 {
		cfg.LogBurst = max(1, int(cfg.MaxLogsPerSecond*2))
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	m, err := newInstruments(cfg.MeterProvider)
	if err != nil {
		return nil, err
	}
	return &Receiver{
		cfg: cfg, m: m, out: newOutbox(cfg.Retry, signalLogs, LogsPath, cfg.Exporter, m, cfg.Log, cfg.Now),
		sources: map[netip.Addr]core.ComputeInstance{}, dests: map[string]dest{},
		bufs: map[string]*logBuffer{}, flushNow: make(chan struct{}, 1),
		conns: map[net.Conn]struct{}{}, exportSem: make(chan struct{}, cfg.MaxExports),
	}, nil
}

// Listen binds the receiver's address.
func (r *Receiver) Listen() error {
	if r.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", r.cfg.Addr)
	if err != nil {
		return fmt.Errorf("tenant: log receiver: %w", err)
	}
	if r.cfg.TLSConfig != nil {
		ln = tls.NewListener(ln, r.cfg.TLSConfig)
	}
	r.ln = ln
	return nil
}

// Close releases the listener; Run closes it too when it returns.
func (r *Receiver) Close() {
	if r.ln != nil {
		_ = r.ln.Close()
	}
}

// Addr is the bound address, after Listen.
func (r *Receiver) Addr() net.Addr { return r.ln.Addr() }

// Run serves until ctx ends, then closes the connections and flushes what
// is buffered.
func (r *Receiver) Run(ctx context.Context) error {
	if err := r.Listen(); err != nil {
		return err
	}
	if err := r.refresh(ctx); err != nil {
		r.cfg.Log.WarnContext(ctx, "tenant logs: refresh failed", "error", err)
	}
	accepted := make(chan error, 1)
	go func() { accepted <- r.accept(ctx) }()

	refresh := time.NewTicker(r.cfg.Refresh)
	defer refresh.Stop()
	flush := time.NewTicker(r.cfg.FlushInterval)
	defer flush.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = r.ln.Close()
			<-accepted
			r.closeConns()
			r.connWG.Wait()
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			r.flush(fctx)
			r.exportWG.Wait()
			cancel()
			return nil
		case err := <-accepted:
			r.closeConns()
			r.connWG.Wait()
			r.exportWG.Wait()
			return fmt.Errorf("tenant: log receiver: %w", err)
		case <-refresh.C:
			if err := r.refresh(ctx); err != nil {
				r.cfg.Log.WarnContext(ctx, "tenant logs: refresh failed", "error", err)
			}
		case <-flush.C:
			r.flush(ctx)
		case <-r.flushNow:
			r.flush(ctx)
		}
	}
}

// refresh relearns the address of every running compute whose project
// exports logs.
func (r *Receiver) refresh(ctx context.Context) error {
	targets, err := r.cfg.Targets(ctx)
	if err != nil {
		return err
	}
	dests := map[string]dest{}
	want := map[string]bool{} // endpoint ID + compute ID
	for _, t := range targets {
		if !t.Export.Logs || t.Err != nil {
			continue
		}
		dests[t.Export.ProjectID] = dest{
			endpoint:      t.Export.OTLPEndpoint,
			protocol:      t.Export.Protocol,
			headers:       t.Headers,
			resourceAttrs: t.Export.ResourceAttributes,
		}
		for _, ep := range t.Endpoints {
			want[ep.ID+"/"+ep.ComputeID] = true
		}
	}
	sources := map[netip.Addr]core.ComputeInstance{}
	if len(dests) > 0 {
		computes, err := r.cfg.Computes(ctx)
		if err != nil {
			return err
		}
		for _, c := range computes {
			if c.Phase != core.ComputePhaseRunning || !want[c.EndpointID+"/"+c.ComputeID] {
				continue
			}
			if _, ok := dests[c.ProjectID]; !ok {
				continue
			}
			host, _, err := net.SplitHostPort(c.PostgresAddr)
			if err != nil {
				continue
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				continue
			}
			sources[ip.Unmap()] = c
			if c.SecondaryIP != "" {
				if secIP, err := netip.ParseAddr(c.SecondaryIP); err == nil {
					sources[secIP.Unmap()] = c
				}
			}
		}
	}
	r.mu.Lock()
	r.sources, r.dests = sources, dests
	r.mu.Unlock()
	return nil
}

// lookup returns the compute that has addr and whether its project
// exports logs.
func (r *Receiver) lookup(addr netip.Addr) (core.ComputeInstance, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.sources[addr]
	return c, ok
}

func (r *Receiver) accept(ctx context.Context) error {
	sem := make(chan struct{}, r.cfg.MaxConns)
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			r.m.conn(ctx, resultDropped)
			_ = conn.Close()
			continue
		}
		ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
		src, ok := r.lookup(ap.Addr().Unmap())
		if err != nil || !ok {
			r.m.conn(ctx, resultRejected)
			<-sem
			_ = conn.Close()
			continue
		}
		r.m.conn(ctx, resultOK)
		r.connMu.Lock()
		r.conns[conn] = struct{}{}
		r.connMu.Unlock()
		r.connWG.Go(func() {
			defer func() {
				r.connMu.Lock()
				delete(r.conns, conn)
				r.connMu.Unlock()
				_ = conn.Close()
				<-sem
			}()
			r.serve(ctx, conn, ap.Addr().Unmap(), src)
		})
	}
}

func (r *Receiver) closeConns() {
	r.connMu.Lock()
	defer r.connMu.Unlock()
	for c := range r.conns {
		_ = c.Close()
	}
}

// serve reads one compute's messages, one per line, reassembling
// PostgreSQL split-syslog chunks ([<seq>-<chunk>] <body>) per connection.
func (r *Receiver) serve(ctx context.Context, conn net.Conn, addr netip.Addr, src core.ComputeInstance) {
	br := bufio.NewReaderSize(conn, 16<<10)
	reasm := &pgSyslogReassembler{maxBytes: r.cfg.MaxLineBytes}
	flushPending := func() {
		for _, rec := range reasm.flushAll() {
			r.add(ctx, src, rec)
		}
	}
	defer flushPending()
	for {
		line, err := readLine(br, r.cfg.MaxLineBytes)
		if len(line) > 0 {
			// The address may have moved to another compute since the
			// connection opened; its records must not reach the old
			// compute's project.
			if cur, ok := r.lookup(addr); !ok || cur.ComputeID != src.ComputeID {
				r.m.conn(ctx, resultRejected)
				return
			}
			for _, rec := range reasm.push(parseSyslog(line, r.cfg.Now())) {
				r.add(ctx, src, rec)
			}
		}
		if err != nil {
			return
		}
	}
}

// pgSyslogReassembler reassembles consecutive PostgreSQL split-syslog chunks
// emitted by write_syslog() (src/backend/utils/error/elog.c):
//
//	"[<seq>-1] <first chunk>"
//	"[<seq>-2] <second chunk>"
//
// Messages without a [<seq>-<chunk>] prefix pass through immediately after
// flushing any pending split message for the same procid.
type pgSyslogReassembler struct {
	maxBytes int
	pending  map[string]*pgPendingMsg // keyed by syslog.procid (or "")
	order    []string
}

type pgPendingMsg struct {
	seq       string
	lastChunk int
	rec       *logspb.LogRecord
	body      strings.Builder
}

func (a *pgSyslogReassembler) push(rec *logspb.LogRecord) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	proc := attrString(rec.GetAttributes(), "syslog.procid")
	seq, chunk, text, split := parsePGChunkPrefix(rec.GetBody().GetStringValue())
	if a.pending == nil {
		a.pending = map[string]*pgPendingMsg{}
	}
	cur := a.pending[proc]
	if !split {
		if cur != nil {
			out = append(out, a.finish(proc))
		}
		return append(out, rec)
	}
	if cur != nil && cur.seq == seq && chunk == cur.lastChunk+1 {
		if cur.body.Len()+1+len(text) <= a.maxBytes {
			cur.body.WriteByte('\n')
			cur.body.WriteString(text)
		}
		cur.lastChunk = chunk
		return out
	}
	if cur != nil {
		out = append(out, a.finish(proc))
	}
	p := &pgPendingMsg{seq: seq, lastChunk: chunk, rec: rec}
	p.body.WriteString(text)
	a.pending[proc] = p
	a.order = append(a.order, proc)
	return out
}

func (a *pgSyslogReassembler) finish(proc string) *logspb.LogRecord {
	p := a.pending[proc]
	delete(a.pending, proc)
	if idx := slices.Index(a.order, proc); idx >= 0 {
		a.order = slices.Delete(a.order, idx, idx+1)
	}
	p.rec.Body = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: p.body.String()}}
	return p.rec
}

func (a *pgSyslogReassembler) flushAll() []*logspb.LogRecord {
	if len(a.order) == 0 {
		return nil
	}
	keys := slices.Clone(a.order)
	out := make([]*logspb.LogRecord, 0, len(keys))
	for _, k := range keys {
		out = append(out, a.finish(k))
	}
	return out
}

// parsePGChunkPrefix parses PostgreSQL's "[<seq>-<chunk>] <body>" prefix.
func parsePGChunkPrefix(s string) (seq string, chunk int, body string, ok bool) {
	if !strings.HasPrefix(s, "[") {
		return "", 0, s, false
	}
	closeIdx := strings.IndexByte(s, ']')
	if closeIdx < 4 || closeIdx > 32 || closeIdx+1 >= len(s) || s[closeIdx+1] != ' ' {
		return "", 0, s, false
	}
	inner := s[1:closeIdx]
	dash := strings.IndexByte(inner, '-')
	if dash <= 0 || dash >= len(inner)-1 {
		return "", 0, s, false
	}
	seqPart, chunkPart := inner[:dash], inner[dash+1:]
	for _, c := range seqPart {
		if c < '0' || c > '9' {
			return "", 0, s, false
		}
	}
	n, err := strconv.Atoi(chunkPart)
	if err != nil || n <= 0 {
		return "", 0, s, false
	}
	return seqPart, n, s[closeIdx+2:], true
}

// readLine reads up to '\n', keeping at most max bytes of the line.
func readLine(br *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if room := max - len(line); room > 0 {
			line = append(line, chunk[:min(len(chunk), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimRight(line, "\r\n"), err
	}
}

// add buffers a record for its project, dropping it when the per-project
// rate limit or buffer is exceeded.
func (r *Receiver) add(ctx context.Context, src core.ComputeInstance, rec *logspb.LogRecord) {
	now := r.cfg.Now()
	r.bufMu.Lock()
	b := r.bufs[src.ProjectID]
	if b == nil {
		b = &logBuffer{tokens: float64(r.cfg.LogBurst), lastRefill: now}
		r.bufs[src.ProjectID] = b
	}
	if r.cfg.MaxLogsPerSecond > 0 {
		if b.lastRefill.IsZero() {
			b.tokens = float64(r.cfg.LogBurst)
			b.lastRefill = now
		} else if elapsed := now.Sub(b.lastRefill).Seconds(); elapsed > 0 {
			b.tokens = min(float64(r.cfg.LogBurst), b.tokens+elapsed*r.cfg.MaxLogsPerSecond)
			b.lastRefill = now
		}
		if b.tokens < 1 {
			r.bufMu.Unlock()
			r.m.record(ctx, resultDropped, 1)
			return
		}
		b.tokens--
	}
	if len(b.recs) >= r.cfg.MaxBuffered {
		r.bufMu.Unlock()
		r.m.record(ctx, resultDropped, 1)
		return
	}
	b.recs = append(b.recs, logEntry{src: src, rec: rec})
	full := len(b.recs) >= r.cfg.MaxBatch && !b.inflight
	r.bufMu.Unlock()
	r.m.record(ctx, resultOK, 1)
	if full {
		select {
		case r.flushNow <- struct{}{}:
		default:
		}
	}
}

// flush starts an export for every project with buffered records, or
// batches due for a retry, and no export in flight.
func (r *Receiver) flush(ctx context.Context) {
	r.mu.RLock()
	dests := r.dests
	r.mu.RUnlock()
	// Projects that stopped exporting logs lose their failed batches.
	r.out.retain(ctx, func(pid string) bool { _, ok := dests[pid]; return ok })
	due := r.out.due()
	r.bufMu.Lock()
	defer r.bufMu.Unlock()
	for _, pid := range due {
		if r.bufs[pid] == nil {
			r.bufs[pid] = &logBuffer{}
		}
	}
	for pid, b := range r.bufs {
		if b.inflight {
			continue
		}
		d, ok := dests[pid]
		if !ok {
			// The project stopped exporting logs.
			r.m.record(ctx, resultDropped, len(b.recs))
			delete(r.bufs, pid)
			continue
		}
		if len(b.recs) == 0 && !slices.Contains(due, pid) {
			delete(r.bufs, pid)
			continue
		}
		recs := b.recs
		b.recs, b.inflight = nil, true
		r.exportWG.Go(func() {
			r.exportSem <- struct{}{}
			defer func() { <-r.exportSem }()
			r.export(ctx, pid, d, recs)
			r.bufMu.Lock()
			b.inflight = false
			r.bufMu.Unlock()
		})
	}
}

// export queues one project's records in batches of MaxBatch and sends
// what the project has queued.
func (r *Receiver) export(ctx context.Context, projectID string, d dest, recs []logEntry) {
	for len(recs) > 0 {
		n := min(len(recs), r.cfg.MaxBatch)
		if err := r.out.add(ctx, projectID, logsRequest(recs[:n], d.resourceAttrs)); err != nil {
			r.cfg.Log.WarnContext(ctx, "tenant logs: encode failed", "project_id", projectID, "error", err)
			r.m.record(ctx, resultDropped, n)
		}
		recs = recs[n:]
	}
	r.out.send(ctx, projectID, d)
}

// logsRequest groups records by compute.
func logsRequest(recs []logEntry, extraAttrs map[string]string) *collogspb.ExportLogsServiceRequest {
	req := &collogspb.ExportLogsServiceRequest{}
	byCompute := map[string]*logspb.ScopeLogs{}
	for _, e := range recs {
		sl := byCompute[e.src.ComputeID]
		if sl == nil {
			sl = &logspb.ScopeLogs{Scope: &commonpb.InstrumentationScope{Name: "pigeon/postgres"}}
			byCompute[e.src.ComputeID] = sl
			req.ResourceLogs = append(req.ResourceLogs, &logspb.ResourceLogs{
				Resource: instanceResource(&e.src, extraAttrs), ScopeLogs: []*logspb.ScopeLogs{sl},
			})
		}
		sl.LogRecords = append(sl.LogRecords, e.rec)
	}
	return req
}

// Syslog severities (RFC 5424 §6.2.1) as OTLP severities.
var severities = [8]struct {
	text string
	num  logspb.SeverityNumber
}{
	{"emerg", logspb.SeverityNumber_SEVERITY_NUMBER_FATAL4},
	{"alert", logspb.SeverityNumber_SEVERITY_NUMBER_FATAL3},
	{"crit", logspb.SeverityNumber_SEVERITY_NUMBER_FATAL},
	{"err", logspb.SeverityNumber_SEVERITY_NUMBER_ERROR},
	{"warning", logspb.SeverityNumber_SEVERITY_NUMBER_WARN},
	{"notice", logspb.SeverityNumber_SEVERITY_NUMBER_INFO2},
	{"info", logspb.SeverityNumber_SEVERITY_NUMBER_INFO},
	{"debug", logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG},
}

// parseSyslog converts one RFC 5424 message to a log record. A line that
// does not parse is kept whole as the body, without severity.
func parseSyslog(line []byte, now time.Time) *logspb.LogRecord {
	rec := &logspb.LogRecord{ObservedTimeUnixNano: unixNano(now)}
	s := string(line)
	msg, ok := parse5424(s, rec)
	if !ok {
		msg = s
		rec.TimeUnixNano, rec.SeverityNumber, rec.SeverityText, rec.Attributes = 0, 0, "", nil
	}
	msg = strings.TrimPrefix(msg, "\ufeff")
	if !utf8.ValidString(msg) {
		// Protobuf strings must be UTF-8; the database encoding may not be.
		msg = strings.ToValidUTF8(msg, "\ufffd")
	}
	rec.Body = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: msg}}
	if rec.TimeUnixNano == 0 {
		rec.TimeUnixNano = rec.ObservedTimeUnixNano
	}
	return rec
}

// parse5424 fills rec from the header of s and returns the message.
func parse5424(s string, rec *logspb.LogRecord) (string, bool) {
	if !strings.HasPrefix(s, "<") {
		return "", false
	}
	end := strings.IndexByte(s, '>')
	if end < 2 || end > 4 {
		return "", false
	}
	pri, err := strconv.Atoi(s[1:end])
	if err != nil || pri < 0 || pri > 191 {
		return "", false
	}
	s = s[end+1:]
	// VERSION TIMESTAMP HOSTNAME APP-NAME PROCID MSGID
	f := make([]string, 6)
	for i := range f {
		sp := strings.IndexByte(s, ' ')
		if sp < 0 {
			return "", false
		}
		f[i], s = s[:sp], s[sp+1:]
	}
	if f[0] != "1" {
		return "", false
	}
	sev := severities[pri%8]
	rec.SeverityNumber, rec.SeverityText = sev.num, sev.text
	if f[1] != "-" {
		if t, err := time.Parse(time.RFC3339Nano, f[1]); err == nil {
			rec.TimeUnixNano = unixNano(t)
		}
	}
	if f[3] != "-" {
		rec.Attributes = append(rec.Attributes, strAttr("syslog.appname", validUTF8(f[3])))
	}
	if f[4] != "-" {
		rec.Attributes = append(rec.Attributes, strAttr("syslog.procid", validUTF8(f[4])))
	}
	// STRUCTURED-DATA: "-" or one or more [elements].
	switch {
	case strings.HasPrefix(s, "-"):
		s = s[1:]
	case strings.HasPrefix(s, "["):
		n, ok := skipSD(s)
		if !ok {
			return "", false
		}
		s = s[n:]
	default:
		return "", false
	}
	return strings.TrimPrefix(s, " "), true
}

// skipSD returns the length of the structured-data elements at the start
// of s.
func skipSD(s string) (int, bool) {
	i := 0
	for i < len(s) && s[i] == '[' {
		end := sdEnd(s, i+1)
		if end < 0 {
			return 0, false
		}
		i = end + 1
	}
	return i, true
}

// sdEnd returns the index of the ']' that closes the element whose body
// starts at i, skipping quoted parameter values, or -1.
func sdEnd(s string, i int) int {
	inQuote := false
	for ; i < len(s); i++ {
		switch c := s[i]; {
		case inQuote && c == '\\':
			i++
		case c == '"':
			inQuote = !inQuote
		case !inQuote && c == ']':
			return i
		}
	}
	return -1
}

func validUTF8(s string) string { return strings.ToValidUTF8(s, "\ufffd") }
