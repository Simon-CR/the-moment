package main

// The print gateway: an OctoPrint-compatible listener that stands between a
// slicer and a printer, so filament sufficiency is checked BEFORE the machine
// commits rather than reported once it is already heating.
//
// Why it impersonates OctoPrint: PrusaSlicer and OrcaSlicer both ship a
// "Physical Printer" host type for it, so the user's workflow does not change —
// still "Send to printer", it just lands here first. No save-to-disk-then-upload
// detour, and nothing to install on the slicer side.
//
// It is strictly opt-in and the listener is only ever created when enabled, so
// witness mode is enforced by the socket not existing rather than by a flag that
// could be misread. It runs on its own port because The Moment already answers
// GET /api/version with its own payload for the OctoPrint plugin, and a slicer
// needs an OctoPrint-shaped response at that exact path.
//
// The Moment is NOT a G-code repository. A file that arrives is parsed,
// evaluated, and either forwarded to the printer or dropped. Nothing is written
// to disk. The one exception is a job held for a spool decision, which lives in
// memory with a TTL and does not survive a restart.

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxGatewayUploadBytes bounds what will be read into memory. The whole file is
// buffered because it has to be parsed before any forwarding decision, and both
// upload protocols want a complete body. 200 MB is generous next to a typical
// 6 MB job while still refusing something absurd.
const maxGatewayUploadBytes = 200 << 20

// gatewayDeps is the slice of the bridge the gateway needs. Kept narrow and
// interface-shaped so the listener can be exercised without a database, a
// Spoolman, or a printer.
type gatewayDeps interface {
	// PrinterByGatewayKey resolves the target printer from the API key the
	// slicer sent. This is how one listener serves many printers: each printer
	// gets its own key, and the key the user pastes into the slicer decides
	// where the job goes.
	PrinterByGatewayKey(key string) (printerID string, config PrinterConfig, ok bool)

	// EvaluateJob reports why a job should not run, or nil if it should, plus
	// what it compared so a pass can be recorded rather than being silent.
	EvaluateJob(printerID string, config PrinterConfig, job *GatewayJob) ([]GatewayProblem, []GatewayCheck, error)

	// BeginGatewayEvent and FinishGatewayEvent record the decision. Both
	// successes and refusals, so "did the check run" has an answer and the
	// counts exist at all.
	BeginGatewayEvent(ev *GatewayEvent) error
	FinishGatewayEvent(ev *GatewayEvent) error

	// UploaderFor returns the client that can push a file to this printer.
	UploaderFor(printerID string, config PrinterConfig) (GcodeUploader, error)

	// GetConfigValue reads a setting.
	GetConfigValue(key string) (string, error)
}

// GatewayJob is one submitted file, after parsing but before any decision.
type GatewayJob struct {
	Filename string
	Content  []byte

	// StartPrint mirrors the slicer's "start print after upload" checkbox.
	// PrusaSlicer sends it as the multipart field "print".
	StartPrint bool

	// RequiredByTool is filament needed per toolhead, from the file's own
	// metadata. Present for both ASCII and binary G-code.
	RequiredByTool map[int]FilamentGcodeUsage

	// Material is the slicer's filament_type ("PLA", "ABS", "PETG"). Unlike
	// profile names and notes, this survives into binary G-code, so it is the
	// one identity field available for every file format.
	Material string
}

// GatewayProblemKind separates problems the user can fix on the spot from those
// they cannot. Only the fixable ones are eligible to be held.
type GatewayProblemKind string

const (
	// GatewayProblemSpool covers no spool assigned, not enough left, or the
	// wrong material. All are corrected by changing a spool assignment, which
	// is something The Moment can offer to do.
	GatewayProblemSpool GatewayProblemKind = "spool"

	// GatewayProblemFatal covers everything else: an unparseable file, an
	// unknown printer, a printer that cannot be reached. Always rejected.
	GatewayProblemFatal GatewayProblemKind = "fatal"
)

// GatewayProblem is one reason a job should not run, phrased for the person who
// sent it rather than for a log.
type GatewayProblem struct {
	Kind    GatewayProblemKind
	Message string
}

// GatewayServer is the listener. A nil *GatewayServer is a working witness-mode
// gateway: every method is safe to call and does nothing.
type GatewayServer struct {
	deps   gatewayDeps
	held   *heldJobStore
	server *http.Server
	port   string
}

// NewGatewayServer builds the listener without starting it. It returns nil when
// the gateway is disabled, which is the default — witness mode is a supported
// configuration, not a degraded one.
func NewGatewayServer(deps gatewayDeps) *GatewayServer {
	enabled, _ := deps.GetConfigValue(ConfigKeyGatewayEnabled)
	// Only an explicit "true" enables it. A typo or an unreadable database must
	// not put The Moment in the path of every print.
	if !strings.EqualFold(strings.TrimSpace(enabled), "true") {
		return nil
	}

	port, _ := deps.GetConfigValue(ConfigKeyGatewayPort)
	if strings.TrimSpace(port) == "" {
		port = DefaultGatewayPort
	}

	ttl := DefaultGatewayHoldTTLMinutes
	if raw, _ := deps.GetConfigValue(ConfigKeyGatewayHoldTTLMinutes); raw != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
			ttl = n
		}
	}

	return &GatewayServer{
		deps: deps,
		held: newHeldJobStore(time.Duration(ttl) * time.Minute),
		port: strings.TrimSpace(port),
	}
}

// Start begins listening. Safe to call on a nil receiver, which is what witness
// mode looks like from the caller's side.
func (g *GatewayServer) Start(host string) error {
	if g == nil {
		return nil
	}

	mux := http.NewServeMux()
	// A slicer in OctoPrint mode only ever touches these two paths — verified
	// by reading every make_url call in PrusaSlicer's OctoPrint.cpp. Anything
	// else is logged rather than silently 404ed, because a request we did not
	// anticipate is worth knowing about.
	mux.HandleFunc("/api/version", g.handleVersion)
	mux.HandleFunc("/api/files/local", g.handleUpload)
	mux.HandleFunc("/", g.handleUnknown)

	g.server = &http.Server{
		Addr:    host + ":" + g.port,
		Handler: mux,
		// A slicer uploading a large file over a slow link needs room, but an
		// abandoned connection must not pin memory forever.
		ReadHeaderTimeout: 20 * time.Second,
		WriteTimeout:      2 * time.Minute,
	}

	log.Printf("🚪 [Gateway] listening on %s — slicers can send here as an OctoPrint host", g.server.Addr)
	if err := g.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("gateway listener: %w", err)
	}
	return nil
}

// Stop shuts the listener down and drops any held jobs. Safe on a nil receiver.
func (g *GatewayServer) Stop() {
	if g == nil || g.server == nil {
		return
	}
	_ = g.server.Close()
	g.held.clear()
}

// handleVersion answers the slicer's connection test.
//
// The shape is dictated by OctoPrint::validate_version_text in the slicer: the
// JSON must carry an "api" key, and if "text" is present it must start with
// "OctoPrint" or the host is rejected as a mismatched type. The slicer re-runs
// this before every upload, not just when the Test button is pressed.
func (g *GatewayServer) handleVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"api":"0.1","server":"1.10.3","text":"OctoPrint 1.10.3 (The Moment %s)"}`, AppVersion)
}

func (g *GatewayServer) handleUnknown(w http.ResponseWriter, r *http.Request) {
	log.Printf("🚪 [Gateway] unhandled %s %s from %s", r.Method, r.URL.Path, r.RemoteAddr)
	http.Error(w, "not found", http.StatusNotFound)
}

// refuse sends a rejection the slicer will display verbatim.
//
// The status code is arbitrary as far as the slicer is concerned — it never
// branches on it and never parses the body — so 409 is chosen for HTTP
// correctness and the reason goes in the body as plain text. formatRefusal
// handles the escaping and length rules that were measured against the slicer's
// HTML renderer.
func (g *GatewayServer) refuse(w http.ResponseWriter, lines ...string) {
	body := formatRefusal(lines...)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_, _ = io.WriteString(w, body)
}

// accept sends the response OctoPrint gives for a stored file.
func (g *GatewayServer) accept(w http.ResponseWriter, filename string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, `{"done":true,"files":{"local":{"name":%q,"origin":"local"}}}`, filename)
}
