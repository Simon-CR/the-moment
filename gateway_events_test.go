package main

import (
	"strings"
	"testing"
)

// Successes have to be recorded, not just failures. The gateway's whole job is
// the check, and until now a pass was the one outcome that left no trace
// anywhere — every refusal was logged, the success was silent.

func TestGatewayEvent_RecordsASuccess(t *testing.T) {
	b := newTestBridge(t)

	ev := &GatewayEvent{
		PrinterID:   "prusa-1",
		PrinterName: "Prusa Core One",
		SizeBytes:   2347788,
	}
	if err := b.BeginGatewayEvent(ev); err != nil {
		t.Fatalf("BeginGatewayEvent: %v", err)
	}
	if ev.ID == 0 {
		t.Fatal("no id assigned")
	}

	ev.Filename = "part.bgcode"
	ev.Material = "PLA"
	ev.GramsRequired = 76.01
	ev.Checked = "needs 76 g PLA, Sunlu Black has 412 g"
	ev.Status = GatewayStatusSent
	ev.Detail = "sent, printing started"
	if err := b.FinishGatewayEvent(ev); err != nil {
		t.Fatalf("FinishGatewayEvent: %v", err)
	}

	events, err := b.RecentGatewayEvents(10)
	if err != nil {
		t.Fatalf("RecentGatewayEvents: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	got := events[0]
	if got.Status != GatewayStatusSent {
		t.Fatalf("status %q, want sent", got.Status)
	}
	if got.Checked == "" {
		t.Fatal("what was checked was not recorded — a pass must say what it compared")
	}
	if got.FinishedAt == nil {
		t.Fatal("finished_at not set")
	}
	if got.GramsRequired != 76.01 {
		t.Fatalf("grams %v, want 76.01", got.GramsRequired)
	}
}

func TestGatewayEvent_StatsCountBothOutcomes(t *testing.T) {
	b := newTestBridge(t)

	record := func(status string, grams float64) {
		ev := &GatewayEvent{PrinterID: "p", PrinterName: "P"}
		if err := b.BeginGatewayEvent(ev); err != nil {
			t.Fatalf("begin: %v", err)
		}
		ev.GramsRequired = grams
		ev.Status = status
		if err := b.FinishGatewayEvent(ev); err != nil {
			t.Fatalf("finish: %v", err)
		}
	}

	record(GatewayStatusSent, 100)
	record(GatewayStatusSent, 50)
	record(GatewayStatusRefused, 900)
	record(GatewayStatusHeld, 30)

	s, err := b.GatewayEventStats()
	if err != nil {
		t.Fatalf("GatewayEventStats: %v", err)
	}
	if s.Sent != 2 || s.Refused != 1 || s.Held != 1 {
		t.Fatalf("counts sent=%d refused=%d held=%d, want 2/1/1", s.Sent, s.Refused, s.Held)
	}
	if s.GramsSent != 150 {
		t.Fatalf("grams sent %v, want 150", s.GramsSent)
	}
	// The number worth having: material a refusal stopped from being wasted.
	if s.GramsStopped != 930 {
		t.Fatalf("grams stopped %v, want 930", s.GramsStopped)
	}
	if s.Since == nil {
		t.Fatal("no start of record reported")
	}
}

// A job in flight when the process dies must not stay "receiving" forever.
func TestGatewayEvent_StaleInFlightIsSwept(t *testing.T) {
	b := newTestBridge(t)

	ev := &GatewayEvent{PrinterID: "p", PrinterName: "P", Filename: "x.bgcode"}
	if err := b.BeginGatewayEvent(ev); err != nil {
		t.Fatalf("begin: %v", err)
	}

	events, _ := b.RecentGatewayEvents(10)
	if events[0].Status != GatewayStatusInFlight {
		t.Fatalf("status %q, want in_flight before the sweep", events[0].Status)
	}

	if err := b.sweepStaleGatewayEvents(); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	events, _ = b.RecentGatewayEvents(10)
	if events[0].Status != GatewayStatusInterrupted {
		t.Fatalf("status %q, want interrupted after the sweep", events[0].Status)
	}
	if !strings.Contains(events[0].Detail, "restarted") {
		t.Fatalf("detail %q does not explain what happened", events[0].Detail)
	}
}

// The summary is what makes a pass legible, so it must name both sides of the
// comparison rather than only the requirement.
func TestGatewayCheck_SummaryNamesBothSides(t *testing.T) {
	c := GatewayCheck{
		Material: "PLA", GramsRequired: 76,
		SpoolID: 15, SpoolName: "Sunlu Black", GramsRemaining: 412,
	}
	got := c.Summary()
	for _, want := range []string{"76", "PLA", "Sunlu Black", "412"} {
		if !strings.Contains(got, want) {
			t.Fatalf("summary %q is missing %q", got, want)
		}
	}

	// With nothing assigned, say so rather than implying a comparison happened.
	none := GatewayCheck{Material: "PLA", GramsRequired: 76}
	if !strings.Contains(none.Summary(), "no spool assigned") {
		t.Fatalf("unassigned summary %q does not say so", none.Summary())
	}
}
