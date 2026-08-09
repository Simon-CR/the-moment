package main

// The gateway's decision path: what happens between a slicer pressing "Send to
// printer" and the file reaching the machine.
//
//	resolve printer  ->  parse file  ->  evaluate  ->  forward | refuse | hold
//
// Every refusal reason is written for the person at the slicer, because that is
// where it is displayed — verbatim, in a modal. A message that reads like a log
// line is a wasted opportunity to tell someone exactly which spool to change.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
)

// handleUpload receives a job from a slicer.
func (g *GatewayServer) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// --- resolve the target printer -------------------------------------
	//
	// The API key is what routes the job. One listener serves every printer;
	// the key the user pasted into the slicer decides which one this is for.
	// Without it there is no way to know, so this is checked before reading a
	// potentially large body.
	key := strings.TrimSpace(r.Header.Get("X-Api-Key"))
	if key == "" {
		g.refuse(w,
			"no API key was sent.",
			"In the slicer, set the printer's API Key to the gateway key shown in The Moment.")
		return
	}

	printerID, config, ok := g.deps.PrinterByGatewayKey(key)
	if !ok {
		log.Printf("🚪 [Gateway] rejected upload from %s: unknown API key", r.RemoteAddr)
		g.refuse(w,
			"this API key does not match any printer in The Moment.",
			"Copy the gateway key for the printer you want from its settings page.")
		return
	}

	// Recorded from here on, so the dashboard can show that something arrived
	// and is being worked on. Started before the body is read: a multi-megabyte
	// file over a printer's own wireless takes the better part of a minute, and
	// silence for that long looks like nothing happened.
	ev := &GatewayEvent{
		PrinterID:   printerID,
		PrinterName: config.Name,
		SizeBytes:   int(r.ContentLength),
	}
	if err := g.deps.BeginGatewayEvent(ev); err != nil {
		// Never fail a job because bookkeeping failed. A print that could have
		// run must not be refused over a log write.
		log.Printf("🚪 [Gateway] could not record the incoming job: %v", err)
	}

	// --- read and parse the file ----------------------------------------
	job, err := parseGatewayUpload(r)
	if err != nil {
		log.Printf("🚪 [Gateway] rejected upload for %s: %v", config.Name, err)
		g.finish(ev, GatewayStatusRefused, fmt.Sprintf("unreadable upload: %v", err))
		g.refuse(w, fmt.Sprintf("could not read the uploaded file: %v", err))
		return
	}
	ev.Filename = job.Filename
	ev.Material = job.Material
	ev.SizeBytes = len(job.Content)

	if len(job.RequiredByTool) == 0 {
		// Refusing here is the safe choice. Letting it through would mean
		// forwarding a job the gateway could not check, which defeats the only
		// reason the gateway is in the path at all.
		g.finish(ev, GatewayStatusRefused, "no filament data in the file")
		g.refuse(w,
			fmt.Sprintf("no filament data found in %s.", job.Filename),
			"The Moment cannot tell whether there is enough filament, so the job was not sent.",
			"Re-slice with filament estimates enabled, or send to the printer directly.")
		return
	}
	for _, usage := range job.RequiredByTool {
		ev.GramsRequired += usage.Grams
	}

	// --- evaluate --------------------------------------------------------
	problems, checks, err := g.deps.EvaluateJob(printerID, config, job)
	if err != nil {
		log.Printf("🚪 [Gateway] could not evaluate job for %s: %v", config.Name, err)
		g.finish(ev, GatewayStatusRefused, fmt.Sprintf("check failed: %v", err))
		g.refuse(w, fmt.Sprintf("could not check filament for %s: %v", config.Name, err))
		return
	}
	ev.Checked = SummariseChecks(checks)

	if len(problems) == 0 {
		// The passing case gets a line of its own. Previously every refusal was
		// logged and a pass was silent, so the check that mattered most left no
		// evidence it had run.
		log.Printf("🚪 [Gateway] %s passed for %s — %s",
			job.Filename, config.Name, ev.Checked)
		g.forward(w, printerID, config, job, ev)
		return
	}

	// --- refuse, or hold for a fixable problem ---------------------------
	if g.shouldHold(problems) {
		g.finish(ev, GatewayStatusHeld, strings.Join(problemMessages(problems), "; "))
		g.hold(w, printerID, config, job, problems)
		return
	}

	g.finish(ev, GatewayStatusRefused, strings.Join(problemMessages(problems), "; "))
	lines := append([]string{fmt.Sprintf("%s cannot run this job:", config.Name)}, problemMessages(problems)...)
	g.refuse(w, lines...)
}

// finish stores the outcome, and never lets a bookkeeping failure surface to
// the caller — the job's fate has already been decided by this point.
func (g *GatewayServer) finish(ev *GatewayEvent, status, detail string) {
	ev.Status = status
	ev.Detail = detail
	if err := g.deps.FinishGatewayEvent(ev); err != nil {
		log.Printf("🚪 [Gateway] could not record the outcome for %s: %v", ev.Filename, err)
	}
}

// forward pushes an approved job to the printer.
func (g *GatewayServer) forward(w http.ResponseWriter, printerID string, config PrinterConfig, job *GatewayJob, ev *GatewayEvent) {
	uploader, err := g.deps.UploaderFor(printerID, config)
	if err != nil {
		g.finish(ev, GatewayStatusRefused, err.Error())
		g.refuse(w, fmt.Sprintf("cannot send to %s: %v", config.Name, err))
		return
	}

	if err := uploader.UploadGcode(job.Filename, job.Content, job.StartPrint); err != nil {
		log.Printf("🚪 [Gateway] forwarding %s to %s failed: %v", job.Filename, config.Name, err)
		g.finish(ev, GatewayStatusRefused, fmt.Sprintf("printer refused it: %v", err))
		g.refuse(w, fmt.Sprintf("%s refused the file: %v", config.Name, err))
		return
	}

	log.Printf("🚪 [Gateway] sent %s to %s (start=%v)", job.Filename, config.Name, job.StartPrint)
	detail := "sent to the printer"
	if job.StartPrint {
		detail = "sent, printing started"
	}
	g.finish(ev, GatewayStatusSent, detail)
	g.accept(w, job.Filename)
}

// shouldHold reports whether these problems are all user-fixable AND the
// install has opted into holding.
//
// A mixed set is never held: if anything fatal is present the job cannot run
// even after the spool is corrected, so offering a "fix and send" button would
// be a lie.
func (g *GatewayServer) shouldHold(problems []GatewayProblem) bool {
	mode, _ := g.deps.GetConfigValue(ConfigKeyGatewaySpoolProblemMode)
	if !strings.EqualFold(strings.TrimSpace(mode), GatewaySpoolProblemHold) {
		return false
	}
	for _, p := range problems {
		if p.Kind != GatewayProblemSpool {
			return false
		}
	}
	return len(problems) > 0
}

// hold parks the job and tells the slicer where it went.
//
// The slicer is still answered immediately with an error rather than being left
// waiting: PrusaSlicer blocks its UI on the upload and would time out long
// before a person can walk to another screen and change a spool.
func (g *GatewayServer) hold(w http.ResponseWriter, printerID string, config PrinterConfig, job *GatewayJob, problems []GatewayProblem) {
	id := newHeldJobID()
	entry := g.held.put(id, printerID, job, problems)

	log.Printf("🚪 [Gateway] holding %s for %s (%d problem(s), expires %s)",
		job.Filename, config.Name, len(problems), entry.ExpiresAt.Format("15:04:05"))

	lines := append([]string{fmt.Sprintf("%s cannot run this job yet:", config.Name)}, problemMessages(problems)...)
	lines = append(lines,
		"",
		fmt.Sprintf("It is waiting in The Moment until %s.", entry.ExpiresAt.Format("15:04")),
		"Fix the spool there to send it, or cancel it. No need to re-slice.")
	g.refuse(w, lines...)
}

func problemMessages(problems []GatewayProblem) []string {
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		out = append(out, p.Message)
	}
	return out
}

// newHeldJobID returns an unguessable identifier, so a held job cannot be
// released by someone guessing a sequential number.
func newHeldJobID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// Not worth failing the request over: the ID only needs to be unique
		// within a short-lived in-memory map.
		return fmt.Sprintf("held-%d", len(buf))
	}
	return hex.EncodeToString(buf[:])
}

// filamentTypeRe pulls the slicer's material out of the file.
//
// This field survives into BINARY G-code, unlike profile names and notes, so it
// is the only filament identity available for every format a slicer produces.
// In binary form it appears without a ";" prefix and without spaces around "=",
// which is why both are optional here.
var filamentTypeRe = regexp.MustCompile(`;?\s*filament_type\s*=\s*([A-Za-z0-9+_-]+)`)

// parseGatewayUpload reads the multipart body a slicer sends.
//
// Field names are fixed by the slicers themselves: "file", "print" and "path".
// There is no "select" field despite what the OctoPrint API documents — neither
// PrusaSlicer nor OrcaSlicer sends one. OrcaSlicer adds "plateindex" for
// multi-plate 3MF, which is ignored here.
func parseGatewayUpload(r *http.Request) (*GatewayJob, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		return nil, fmt.Errorf("expected a multipart upload, got %q", r.Header.Get("Content-Type"))
	}

	job := &GatewayJob{}
	reader := multipart.NewReader(r.Body, params["boundary"])

	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("malformed upload: %w", err)
		}

		switch {
		case part.FileName() != "":
			content, err := io.ReadAll(io.LimitReader(part, maxGatewayUploadBytes+1))
			part.Close()
			if err != nil {
				return nil, fmt.Errorf("reading %s: %w", part.FileName(), err)
			}
			if len(content) > maxGatewayUploadBytes {
				return nil, fmt.Errorf("file is larger than %d MB", maxGatewayUploadBytes>>20)
			}
			job.Filename = sanitiseUploadName(part.FileName())
			job.Content = content

		case part.FormName() == "print":
			value, _ := io.ReadAll(io.LimitReader(part, 32))
			part.Close()
			// The slicer sends the literal strings "true" and "false".
			job.StartPrint = strings.EqualFold(strings.TrimSpace(string(value)), "true")

		default:
			// "path", "plateindex" and anything else are read to keep the
			// stream in sync, then discarded.
			_, _ = io.Copy(io.Discard, part)
			part.Close()
		}
	}

	if len(job.Content) == 0 {
		return nil, fmt.Errorf("no file was included in the upload")
	}

	// Filament figures come from the file's own metadata. The parser is a method
	// on PrusaLinkClient for historical reasons but reads slicer comments, not
	// anything PrusaLink-specific, and works on binary G-code too.
	//
	// It is given a window rather than the whole file. See gcodeMetadataWindow:
	// on a real 44 MB job this is the difference between 4.5 seconds and a few
	// milliseconds, and the slicer is blocked on this request the whole time.
	window := gcodeMetadataWindow(job.Content)
	usage, err := (&PrusaLinkClient{}).ParseGcodeFilamentUsage(window)
	if err == nil {
		job.RequiredByTool = usage
	}
	if match := filamentTypeRe.FindSubmatch(window); len(match) >= 2 {
		job.Material = string(match[1])
	}

	return job, nil
}

// Window sizes for metadata extraction. Both are far larger than needed, since
// the cost of being generous is a few milliseconds and the cost of being tight
// is silently reading zero required filament — which looks exactly like "plenty
// left" and would wave through the job this whole feature exists to stop.
const (
	// gcodeHeadWindow covers headers written at the top of the file.
	// OrcaSlicer's HEADER_BLOCK carries filament_density at byte 107; binary
	// G-code puts its metadata block near the start too.
	gcodeHeadWindow = 256 << 10

	// gcodeTailWindow covers the config dump slicers append at the end.
	// Measured on a real OrcaSlicer job: every filament field sat within the
	// last 24 KB. Two megabytes leaves room for many-extruder configs.
	gcodeTailWindow = 2 << 20
)

// gcodeMetadataWindow returns just the parts of a G-code file that carry
// metadata, so a large job is not copied and scanned in full.
//
// Slicers put their metadata at the two ends: a header block at the top and a
// full configuration dump at the bottom. The middle is extrusion moves, which
// hold nothing of interest here but are almost the entire file — 44 MB of a
// 44.4 MB job in the case this was measured against.
//
// The two pieces are joined with a newline so a pattern cannot accidentally
// match across the seam.
func gcodeMetadataWindow(content []byte) []byte {
	if len(content) <= gcodeHeadWindow+gcodeTailWindow {
		return content
	}

	window := make([]byte, 0, gcodeHeadWindow+gcodeTailWindow+1)
	window = append(window, content[:gcodeHeadWindow]...)
	window = append(window, '\n')
	return append(window, content[len(content)-gcodeTailWindow:]...)
}

// sanitiseUploadName strips any directory component a slicer may include, so a
// crafted filename cannot escape the printer's storage root.
func sanitiseUploadName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "job.gcode"
	}
	return name
}
