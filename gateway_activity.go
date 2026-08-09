package main

// A durable record of every job the gateway handled — passes as well as
// refusals.
//
// WHY THIS EXISTS:
//
// A job that passed the check was forwarded and released, and nothing anywhere
// said so. Every FAILURE was logged; the SUCCESS was not. That left the one
// thing the gateway exists to do as the only thing it never reported, and
// "the upload worked, so the check must have run" is an inference from reading
// the source rather than something the system tells you.
//
// It also throws away a useful number. How many jobs went through, how many
// were stopped before wasting filament, how much material was involved — all
// of that is free once decisions are written down, and impossible afterwards
// if they are not.
//
// WHAT IS STORED: the decision, never the file. Filename, size, material,
// grams, verdict, and what was compared against what. No G-code, so the "not a
// repository" property is untouched.

import (
	"database/sql"
	"fmt"
	"log"
	"strings"
	"time"
)

// Gateway outcomes.
const (
	GatewayStatusInFlight    = "in_flight"   // received, still being decided
	GatewayStatusSent        = "sent"        // checked and forwarded
	GatewayStatusHeld        = "held"        // waiting on a spool decision
	GatewayStatusRefused     = "refused"     // stopped, with a reason
	GatewayStatusInterrupted = "interrupted" // process died mid-decision
)

// GatewayCheck is one comparison the evaluation actually made.
//
// The evaluation used to return only its complaints, so a clean pass produced
// an empty slice and there was nothing to show. Recording what was compared
// makes a success as legible as a failure: "needs 76 g PLA, spool 15 has
// 412 g" rather than silence.
type GatewayCheck struct {
	Tool           int     `json:"tool"`
	Material       string  `json:"material,omitempty"`
	GramsRequired  float64 `json:"grams_required"`
	SpoolID        int     `json:"spool_id,omitempty"`
	SpoolName      string  `json:"spool_name,omitempty"`
	SpoolMaterial  string  `json:"spool_material,omitempty"`
	GramsRemaining float64 `json:"grams_remaining"`
}

// Summary renders one check for a log line or the dashboard.
func (c GatewayCheck) Summary() string {
	spool := c.SpoolName
	if spool == "" && c.SpoolID > 0 {
		spool = fmt.Sprintf("spool %d", c.SpoolID)
	}
	if spool == "" {
		return fmt.Sprintf("needs %.0f g %s, no spool assigned", c.GramsRequired, c.Material)
	}
	return fmt.Sprintf("needs %.0f g %s, %s has %.0f g",
		c.GramsRequired, c.Material, spool, c.GramsRemaining)
}

// SummariseChecks joins the per-tool summaries for display.
func SummariseChecks(checks []GatewayCheck) string {
	if len(checks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(checks))
	for _, c := range checks {
		parts = append(parts, c.Summary())
	}
	return strings.Join(parts, "; ")
}

// GatewayEvent is one handled job.
type GatewayEvent struct {
	ID            int64      `json:"id"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	PrinterID     string     `json:"printer_id"`
	PrinterName   string     `json:"printer_name"`
	Filename      string     `json:"filename,omitempty"`
	SizeBytes     int        `json:"size_bytes"`
	Material      string     `json:"material,omitempty"`
	GramsRequired float64    `json:"grams_required"`
	Status        string     `json:"status"`
	Detail        string     `json:"detail,omitempty"`
	Checked       string     `json:"checked,omitempty"`
}

// BeginGatewayEvent records a job as received and still being decided.
//
// Written before the body is read on purpose: a multi-megabyte file over a
// printer's own wireless takes the better part of a minute, and silence for
// that long is indistinguishable from nothing happening.
func (b *FilamentBridge) BeginGatewayEvent(ev *GatewayEvent) error {
	if ev == nil {
		return nil
	}
	ev.StartedAt = time.Now()
	ev.Status = GatewayStatusInFlight

	res, err := b.db.Exec(`
		INSERT INTO gateway_events
			(started_at, printer_id, printer_name, filename, size_bytes, status)
		VALUES (?, ?, ?, ?, ?, ?)`,
		ev.StartedAt, ev.PrinterID, ev.PrinterName, ev.Filename, ev.SizeBytes, ev.Status)
	if err != nil {
		return fmt.Errorf("recording gateway event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("reading gateway event id: %w", err)
	}
	ev.ID = id
	return nil
}

// FinishGatewayEvent stores the outcome.
func (b *FilamentBridge) FinishGatewayEvent(ev *GatewayEvent) error {
	if ev == nil || ev.ID == 0 {
		return nil
	}
	now := time.Now()
	ev.FinishedAt = &now

	_, err := b.db.Exec(`
		UPDATE gateway_events SET
			finished_at = ?, filename = ?, size_bytes = ?, material = ?,
			grams_required = ?, status = ?, detail = ?, checked = ?
		WHERE id = ?`,
		now, ev.Filename, ev.SizeBytes, ev.Material,
		ev.GramsRequired, ev.Status, ev.Detail, ev.Checked, ev.ID)
	if err != nil {
		return fmt.Errorf("finishing gateway event %d: %w", ev.ID, err)
	}
	return nil
}

// RecentGatewayEvents returns the newest events first.
func (b *FilamentBridge) RecentGatewayEvents(limit int) ([]GatewayEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := b.db.Query(`
		SELECT id, started_at, finished_at, printer_id, printer_name,
		       COALESCE(filename,''), COALESCE(size_bytes,0), COALESCE(material,''),
		       COALESCE(grams_required,0), status, COALESCE(detail,''),
		       COALESCE(checked,'')
		FROM gateway_events
		ORDER BY id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("reading gateway events: %w", err)
	}
	defer rows.Close()

	var out []GatewayEvent
	for rows.Next() {
		var ev GatewayEvent
		var finished sql.NullTime
		if err := rows.Scan(&ev.ID, &ev.StartedAt, &finished, &ev.PrinterID,
			&ev.PrinterName, &ev.Filename, &ev.SizeBytes, &ev.Material,
			&ev.GramsRequired, &ev.Status, &ev.Detail, &ev.Checked); err != nil {
			return nil, fmt.Errorf("scanning gateway event: %w", err)
		}
		if finished.Valid {
			t := finished.Time
			ev.FinishedAt = &t
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// GatewayStats is the tally worth having: how much went through, and how much
// was stopped before it wasted anything.
type GatewayStats struct {
	Sent         int     `json:"sent"`
	Held         int     `json:"held"`
	Refused      int     `json:"refused"`
	InFlight     int     `json:"in_flight"`
	GramsSent    float64 `json:"grams_sent"`
	GramsStopped float64 `json:"grams_stopped"`
	Since        *string `json:"since,omitempty"`
}

// GatewayEventStats aggregates every recorded decision.
func (b *FilamentBridge) GatewayEventStats() (GatewayStats, error) {
	var s GatewayStats
	rows, err := b.db.Query(`
		SELECT status, COUNT(*), COALESCE(SUM(grams_required),0)
		FROM gateway_events GROUP BY status`)
	if err != nil {
		return s, fmt.Errorf("reading gateway stats: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var n int
		var grams float64
		if err := rows.Scan(&status, &n, &grams); err != nil {
			return s, err
		}
		switch status {
		case GatewayStatusSent:
			s.Sent = n
			s.GramsSent = grams
		case GatewayStatusHeld:
			s.Held = n
			s.GramsStopped += grams
		case GatewayStatusRefused:
			s.Refused = n
			s.GramsStopped += grams
		case GatewayStatusInFlight:
			s.InFlight = n
		}
	}
	if err := rows.Err(); err != nil {
		return s, err
	}

	// Not MIN(started_at): an aggregate loses the column's type affinity, so
	// go-sqlite3 returns it as TEXT and the NullTime scan fails — silently,
	// because the error was being swallowed. Selecting the column keeps the
	// driver's conversion.
	var since sql.NullTime
	if err := b.db.QueryRow(
		`SELECT started_at FROM gateway_events ORDER BY id ASC LIMIT 1`,
	).Scan(&since); err == nil && since.Valid {
		v := since.Time.Format(time.RFC3339)
		s.Since = &v
	}
	return s, nil
}

// sweepStaleGatewayEvents marks jobs that were mid-decision when the process
// stopped. Without this they stay "in_flight" forever and the dashboard shows
// an upload that is permanently in progress.
func (b *FilamentBridge) sweepStaleGatewayEvents() error {
	res, err := b.db.Exec(`
		UPDATE gateway_events
		SET status = ?, detail = 'The Moment restarted while this job was being handled',
		    finished_at = ?
		WHERE status = ?`, GatewayStatusInterrupted, time.Now(), GatewayStatusInFlight)
	if err != nil {
		return fmt.Errorf("sweeping stale gateway events: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("🚪 [Gateway] marked %d interrupted job(s) from a previous run", n)
	}
	return nil
}
