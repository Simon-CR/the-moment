package main

import (
	"os"
	"testing"
	"time"
)

// TestParseRealSlicerFile runs the filament parser against a genuine
// binary G-code file captured from PrusaSlicer 2.9.6 sending to a Core One.
//
// This matters because the gateway receives whatever the slicer sends, and what
// it sends is .bgcode, not ASCII. The parser's regex operates on raw bytes and
// relies on PrusaSlicer writing metadata uncompressed — if a future slicer
// compresses those blocks the regex finds nothing and reports zero grams, which
// is indistinguishable from "plenty of filament left".
//
// Gated behind THE_MOMENT_TEST_GCODE, following the same convention as the
// live Moonraker test, so CI never depends on a file only one machine has.
// Point it at any slicer-produced .bgcode:
//
//	THE_MOMENT_TEST_GCODE=/path/to/file.bgcode go test -run RealBgcode ./...
func TestParseRealSlicerFile(t *testing.T) {
	path := os.Getenv("THE_MOMENT_TEST_GCODE")
	if path == "" {
		t.Skip("THE_MOMENT_TEST_GCODE not set")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("captured bgcode not readable: %v", err)
	}

	// Accept either encoding. Binary carries the GCDE magic; ASCII starts with
	// a comment. Both reach the gateway in practice — a Core One on PrusaSlicer
	// sends binary, a Voron on OrcaSlicer sends ASCII — and the same parser has
	// to cope with both.
	encoding := "ascii"
	if len(content) >= 4 && string(content[:4]) == "GCDE" {
		encoding = "binary bgcode"
	}
	t.Logf("%s, %d bytes", encoding, len(content))

	client := &PrusaLinkClient{}
	startFull := time.Now()
	usage, err := client.ParseGcodeFilamentUsage(content)
	fullElapsed := time.Since(startFull)
	if err != nil {
		t.Fatalf("ParseGcodeFilamentUsage on real bgcode: %v", err)
	}

	if len(usage) == 0 {
		t.Fatal("no filament usage parsed from binary gcode — a sufficiency check " +
			"would silently see zero required and let any job through")
	}

	// Assert the property rather than one file's numbers, so this works against
	// any .bgcode someone points it at. Verified against a Core One file whose
	// metadata reads "filament used [g]=0.76" / "[mm]=254.05", and the parser
	// returned exactly those.
	// The gateway parses a window rather than the whole file, so the window must
	// produce identical numbers. If it ever misses the metadata the result is
	// zero required filament, which reads as "plenty left" and waves the job
	// through — the exact failure the gateway exists to prevent, and silent.
	startWindow := time.Now()
	windowed, err := client.ParseGcodeFilamentUsage(gcodeMetadataWindow(content))
	windowElapsed := time.Since(startWindow)
	if err != nil {
		t.Fatalf("parsing the metadata window: %v", err)
	}
	t.Logf("parse cost: whole file %v, window %v", fullElapsed, windowElapsed)
	if len(windowed) != len(usage) {
		t.Fatalf("window found %d toolhead(s), whole file found %d", len(windowed), len(usage))
	}
	for tool, full := range usage {
		win, ok := windowed[tool]
		if !ok {
			t.Errorf("toolhead %d missing when parsing the window", tool)
			continue
		}
		if win != full {
			t.Errorf("toolhead %d: window gave %+v, whole file gave %+v", tool, win, full)
		}
	}

	for tool, got := range usage {
		t.Logf("toolhead %d: %.2f g, %.2f mm", tool, got.Grams, got.MM)
		if got.Grams <= 0 && got.MM <= 0 {
			t.Errorf("toolhead %d parsed as zero on both mass and length", tool)
		}
	}
}
