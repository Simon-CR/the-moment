package main

import (
	"os"
	"testing"
)

// TestParseRealBgcodeFromSlicer runs the filament parser against a genuine
// binary G-code file captured from PrusaSlicer 2.9.6 sending to a Core One.
//
// This matters because the gateway receives whatever the slicer sends, and what
// it sends is .bgcode, not ASCII. The parser's regex operates on raw bytes and
// relies on PrusaSlicer writing metadata uncompressed — if a future slicer
// compresses those blocks the regex finds nothing and reports zero grams, which
// is indistinguishable from "plenty of filament left".
//
// Gated behind THE_MOMENT_TEST_BGCODE, following the same convention as the
// live Moonraker test, so CI never depends on a file only one machine has.
// Point it at any slicer-produced .bgcode:
//
//	THE_MOMENT_TEST_BGCODE=/path/to/file.bgcode go test -run RealBgcode ./...
func TestParseRealBgcodeFromSlicer(t *testing.T) {
	path := os.Getenv("THE_MOMENT_TEST_BGCODE")
	if path == "" {
		t.Skip("THE_MOMENT_TEST_BGCODE not set")
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("captured bgcode not readable: %v", err)
	}

	if len(content) < 4 || string(content[:4]) != "GCDE" {
		t.Fatalf("expected a binary bgcode file, got magic %q", content[:min(4, len(content))])
	}

	client := &PrusaLinkClient{}
	usage, err := client.ParseGcodeFilamentUsage(content)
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
	for tool, got := range usage {
		t.Logf("toolhead %d: %.2f g, %.2f mm", tool, got.Grams, got.MM)
		if got.Grams <= 0 && got.MM <= 0 {
			t.Errorf("toolhead %d parsed as zero on both mass and length", tool)
		}
	}
}
