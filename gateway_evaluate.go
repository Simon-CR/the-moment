package main

// The bridge's side of the gateway: which printer a job is for, whether it
// should run, and how to send it.
//
// This is where the feature actually earns its place. Everything else is
// plumbing to get a file here with enough context to answer one question:
// given what this job needs and what is loaded on that printer, should it
// start?

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
)

// GatewayKeyFor returns the API key a slicer should use to send jobs to this
// printer. It is shown in the printer's settings and pasted into the slicer's
// API Key field, where it both identifies the target and authenticates.
//
// One key, one printer. Keys are STORED, not derived.
//
// They used to be an HMAC of the printer ID, which needed no schema change but
// tied the key to the printer's identity — and that ID is the printer's name.
// Renaming a printer therefore changed its key, and jobs from the slicer
// profile you set up last month started being refused with nothing pointing at
// the rename as the cause. A stored key survives renames, and issuing a new one
// for a single printer no longer means re-pasting keys for all of them.
//
// Generated on first request rather than at printer creation, so printers that
// predate this need no backfill.
func (b *FilamentBridge) GatewayKeyFor(printerID string) (string, error) {
	configs, err := b.GetAllPrinterConfigs()
	if err != nil {
		return "", fmt.Errorf("reading printer configs: %w", err)
	}
	config, ok := configs[printerID]
	if !ok {
		return "", fmt.Errorf("unknown printer %q", printerID)
	}
	if key := strings.TrimSpace(config.GatewayKey); key != "" {
		return key, nil
	}

	key, err := newGatewayKey()
	if err != nil {
		return "", err
	}
	config.GatewayKey = key
	if err := b.SavePrinterConfig(printerID, config); err != nil {
		return "", fmt.Errorf("storing gateway key: %w", err)
	}
	return key, nil
}

// newGatewayKey mints a key. Ten random bytes is 80 bits — far beyond guessing,
// and short enough to retype off a screen without hating it.
func newGatewayKey() (string, error) {
	var buf [10]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generating gateway key: %w", err)
	}
	return "tm_" + hex.EncodeToString(buf[:]), nil
}

// RegenerateGatewayKey issues a new key for one printer, invalidating the old
// one. Any slicer profile still holding it will be refused until updated.
func (b *FilamentBridge) RegenerateGatewayKey(printerID string) (string, error) {
	configs, err := b.GetAllPrinterConfigs()
	if err != nil {
		return "", fmt.Errorf("reading printer configs: %w", err)
	}
	config, ok := configs[printerID]
	if !ok {
		return "", fmt.Errorf("unknown printer %q", printerID)
	}
	key, err := newGatewayKey()
	if err != nil {
		return "", err
	}
	config.GatewayKey = key
	if err := b.SavePrinterConfig(printerID, config); err != nil {
		return "", fmt.Errorf("storing gateway key: %w", err)
	}
	return key, nil
}

// PrinterByGatewayKey resolves the target printer from the key the slicer sent.
//
// Comparison is constant-time. The key is the only thing standing between the
// open internet and "print this file", so it is treated as a credential rather
// than an identifier.
//
// One pass over the configs already in hand — no per-printer database read, and
// no key derivation. An empty stored key never matches, so a printer that has
// never been issued one cannot be hit by an empty or missing header.
func (b *FilamentBridge) PrinterByGatewayKey(key string) (string, PrinterConfig, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", PrinterConfig{}, false
	}
	printers, err := b.GetAllPrinterConfigs()
	if err != nil {
		return "", PrinterConfig{}, false
	}
	for printerID, config := range printers {
		stored := strings.TrimSpace(config.GatewayKey)
		if stored == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(stored), []byte(key)) == 1 {
			return printerID, config, true
		}
	}
	return "", PrinterConfig{}, false
}

// EvaluateJob reports every reason this job should not run, or nil to send it.
//
// All problems are collected rather than returning at the first: someone with a
// two-toolhead printer should learn about both spools in one message, not
// discover the second only after fixing the first.
// It also returns what it compared, per tool. The evaluation used to hand back
// only its complaints, so a clean pass produced an empty slice and there was
// nothing to record or show — the check that mattered most left no evidence it
// had happened. The checks are returned whether or not anything was wrong.
func (b *FilamentBridge) EvaluateJob(printerID string, config PrinterConfig, job *GatewayJob) ([]GatewayProblem, []GatewayCheck, error) {
	spoolByTool, err := b.assignedSpools(printerID, config.Name)
	if err != nil {
		return nil, nil, err
	}

	spools, err := b.spoolman.GetAllSpools()
	if err != nil {
		return nil, nil, fmt.Errorf("could not reach Spoolman: %w", err)
	}
	byID := make(map[int]SpoolmanSpool, len(spools))
	for _, s := range spools {
		byID[s.ID] = s
	}

	var problems []GatewayProblem
	var checks []GatewayCheck
	for tool, required := range job.RequiredByTool {
		toolLabel := fmt.Sprintf("T%d", tool)
		if config.Toolheads <= 1 {
			// Naming a toolhead on a single-extruder machine is noise.
			toolLabel = "this printer"
		}

		check := GatewayCheck{
			Tool:          tool,
			Material:      job.Material,
			GramsRequired: required.Grams,
		}

		spoolID, assigned := spoolByTool[tool]
		if !assigned || spoolID <= 0 {
			checks = append(checks, check)
			problems = append(problems, GatewayProblem{
				Kind:    GatewayProblemSpool,
				Message: fmt.Sprintf("%s has no spool assigned, and the job needs %.0f g.", toolLabel, required.Grams),
			})
			continue
		}
		check.SpoolID = spoolID

		spool, found := byID[spoolID]
		if !found {
			checks = append(checks, check)
			// Assigned to something Spoolman no longer knows about. Fixable by
			// reassigning, so it counts as a spool problem.
			problems = append(problems, GatewayProblem{
				Kind:    GatewayProblemSpool,
				Message: fmt.Sprintf("%s is assigned spool %d, which no longer exists in Spoolman.", toolLabel, spoolID),
			})
			continue
		}

		check.SpoolName = spool.Name
		check.SpoolMaterial = spool.Filament.Material
		check.GramsRemaining = spool.RemainingWeight
		checks = append(checks, check)

		problems = append(problems, materialProblem(toolLabel, job.Material, spool)...)
		problems = append(problems, quantityProblem(toolLabel, required, spool)...)
	}

	return problems, checks, nil
}

// materialProblem catches the mismatch that motivated this feature: a job
// sliced for one material running on a spool of another. The slicer's own
// filament_type is compared against the spool's material, and this is the one
// identity field present in every file format including binary G-code.
//
// Only an outright disagreement is reported. An unknown material on either side
// is silence rather than a guess, because a false refusal here is worse than no
// check — it would block a legitimate print with no way to override.
func materialProblem(toolLabel, jobMaterial string, spool SpoolmanSpool) []GatewayProblem {
	if materialsAgree(jobMaterial, spool.Material) {
		return nil
	}
	return []GatewayProblem{{
		Kind: GatewayProblemSpool,
		Message: fmt.Sprintf("%s is loaded with %s but the job was sliced for %s.",
			toolLabel, spool.Material, jobMaterial),
	}}
}

// materialsAgree compares a slicer's filament_type against a Spoolman material.
//
// The two vocabularies do not line up. A slicer writes a bare polymer ("PETG"),
// while Spoolman holds whatever the user typed — "PETG", "petg", "PLA+",
// "Generic PETG", "PLA Matte". Comparing the strings directly, or reducing each
// to its first word, both produce confident and wrong answers: "Generic PETG"
// would reduce to "GENERIC" and refuse a perfectly good PETG job.
//
// So agreement is decided by whether the two share any token. This errs towards
// agreeing, deliberately: a missed mismatch costs a wasted print, while a false
// refusal blocks a correct one with no override, and the person is standing at
// the slicer wondering why the printer is refusing a job it can plainly do.
// An unknown material on either side agrees with everything.
func materialsAgree(jobMaterial, spoolMaterial string) bool {
	job := materialTokens(jobMaterial)
	loaded := materialTokens(spoolMaterial)
	if len(job) == 0 || len(loaded) == 0 {
		return true
	}
	for _, j := range job {
		for _, l := range loaded {
			if j == l {
				return true
			}
		}
	}
	return false
}

// materialTokens reduces a material name to comparable parts: upper case, split
// on separators, with a trailing "+" removed so "PLA+" matches "PLA".
func materialTokens(s string) []string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.NewReplacer("-", " ", "_", " ", "/", " ").Replace(s)

	var out []string
	for _, field := range strings.Fields(s) {
		field = strings.TrimSuffix(field, "+")
		if field != "" {
			out = append(out, field)
		}
	}
	return out
}

// quantityProblem reports a spool that cannot cover the job.
func quantityProblem(toolLabel string, required FilamentGcodeUsage, spool SpoolmanSpool) []GatewayProblem {
	if required.Grams <= 0 || spool.RemainingWeight >= required.Grams {
		return nil
	}
	name := spool.Name
	if name == "" {
		name = fmt.Sprintf("spool %d", spool.ID)
	}
	return []GatewayProblem{{
		Kind: GatewayProblemSpool,
		Message: fmt.Sprintf("%s needs %.0f g but %s has about %.0f g left.",
			toolLabel, required.Grams, name, spool.RemainingWeight),
	}}
}

// assignedSpools maps toolhead index to spool ID, preferring live NFC
// assignments and falling back to the older toolhead mappings, which is the
// same precedence the existing sufficiency check uses.
func (b *FilamentBridge) assignedSpools(printerID, printerName string) (map[int]int, error) {
	byTool := make(map[int]int)

	assignments, err := b.GetAllCurrentAssignments(printerID)
	if err == nil {
		for _, a := range assignments {
			byTool[a.ToolheadIndex] = a.SpoolmanSpoolID
		}
	}
	if len(byTool) > 0 {
		return byTool, nil
	}

	mappings, err := b.GetToolheadMappings(printerName)
	if err != nil {
		return byTool, nil // no assignment is a reportable problem, not an error
	}
	for tool, m := range mappings {
		if m.SpoolID > 0 {
			byTool[tool] = m.SpoolID
		}
	}
	return byTool, nil
}

// UploaderFor returns the client that can push a file to this printer.
//
// PrusaLink only. A virtual printer has nowhere to send to, and refusing
// clearly beats accepting a job that then vanishes.
//
// Klipper is deliberately NOT handled here even though Moonraker can accept an
// upload. Klipper refuses an unaffordable job from inside PRINT_START, which is
// better than a gateway on every count: the macro fires on every start path -
// Mainsail, Fluidd, KlipperScreen, the job queue, a reprint from history -
// while a gateway only ever sees what the slicer routes through it. Running
// both would mean two implementations of the same rule, disagreeing eventually.
func (b *FilamentBridge) UploaderFor(printerID string, config PrinterConfig) (GcodeUploader, error) {
	if config.IsVirtual {
		return nil, fmt.Errorf("%s is a virtual printer and cannot receive files", config.Name)
	}

	switch config.PrinterType {
	case PrinterTypePrusaLink, "":
		return NewPrusaLinkClient(
			config.IPAddress,
			config.APIKey,
			b.config.PrusaLinkTimeout,
			b.config.PrusaLinkFileDownloadTimeout,
		), nil

	case PrinterTypeMoonraker:
		return nil, fmt.Errorf(
			"%s is a Klipper printer - the gateway does not send to it. "+
				"Klipper checks the spool itself at PRINT_START, on every start "+
				"path rather than only slicer uploads", config.Name)

	default:
		return nil, fmt.Errorf("%s printers cannot receive uploads from The Moment", config.PrinterType)
	}
}
