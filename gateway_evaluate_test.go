package main

import (
	"strconv"
	"strings"
	"testing"
)

// TestMaterialsAgree covers the deliberate design decisions baked into
// materialsAgree: token-based comparison (not first-word, not exact-string),
// a trailing "+" stripped, and "unknown agrees with everything".
func TestMaterialsAgree(t *testing.T) {
	agreeCases := []struct {
		name       string
		job, spool string
	}{
		{"exact match", "PETG", "PETG"},
		{"case difference", "petg", "PETG"},
		{"whitespace", "  PETG  ", "PETG"},
		{"trailing plus on job", "PLA+", "PLA"},
		{"trailing plus on spool", "PLA", "PLA+"},
		{"generic prefix on spool - the key case", "Generic PETG", "PETG"},
		{"descriptive suffix on spool", "PLA Matte", "PLA"},
		{"hyphen separator", "PETG-CF", "PETG"},
		{"underscore separator", "PLA_Silk", "PLA"},
		{"empty job material", "", "PETG"},
		{"empty spool material", "PETG", ""},
		{"both empty", "", ""},
	}
	for _, tc := range agreeCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := materialsAgree(tc.job, tc.spool); got != true {
				t.Errorf("materialsAgree(%q, %q) = %v, want true", tc.job, tc.spool, got)
			}
		})
	}

	disagreeCases := []struct {
		name       string
		job, spool string
	}{
		{"petg vs abs", "PETG", "ABS"},
		{"pla vs petg", "PLA", "PETG"},
		{"abs vs asa", "ABS", "ASA"},
	}
	for _, tc := range disagreeCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := materialsAgree(tc.job, tc.spool); got != false {
				t.Errorf("materialsAgree(%q, %q) = %v, want false", tc.job, tc.spool, got)
			}
		})
	}
}

// TestMaterialTokens covers the tokenization rules: upper-casing, splitting on
// separators (space, hyphen, underscore, slash), trailing "+" removal, and
// empty/whitespace-only input producing no tokens.
func TestMaterialTokens(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{"single token", "PETG", []string{"PETG"}},
		{"generic prefix", "Generic PETG", []string{"GENERIC", "PETG"}},
		{"hyphen separator", "PETG-CF", []string{"PETG", "CF"}},
		{"trailing plus stripped", "PLA+", []string{"PLA"}},
		{"empty string", "", nil},
		{"whitespace only", "  ", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := materialTokens(tc.input)
			if len(got) != len(tc.want) {
				t.Fatalf("materialTokens(%q) = %v, want %v", tc.input, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("materialTokens(%q) = %v, want %v", tc.input, got, tc.want)
				}
			}
		})
	}
}

// TestMaterialProblem covers materialProblem's two outcomes: silence when
// materials agree, and exactly one spool-kind problem naming both materials
// when they do not.
func TestMaterialProblem(t *testing.T) {
	t.Run("agreeing materials produce no problem", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 1, Name: "Spool A", Material: "PETG"}
		got := materialProblem("T0", "PETG", spool)
		if len(got) != 0 {
			t.Errorf("materialProblem() = %v, want nil/empty", got)
		}
	})

	t.Run("mismatched materials produce one problem naming both materials", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 1, Name: "Spool A", Material: "ABS"}
		got := materialProblem("T0", "PETG", spool)
		if len(got) != 1 {
			t.Fatalf("materialProblem() = %v, want exactly 1 problem", got)
		}
		if got[0].Kind != GatewayProblemSpool {
			t.Errorf("materialProblem() Kind = %v, want %v", got[0].Kind, GatewayProblemSpool)
		}
		if !strings.Contains(got[0].Message, "ABS") {
			t.Errorf("materialProblem() Message %q does not contain spool material %q", got[0].Message, "ABS")
		}
		if !strings.Contains(got[0].Message, "PETG") {
			t.Errorf("materialProblem() Message %q does not contain job material %q", got[0].Message, "PETG")
		}
	})
}

// TestQuantityProblem covers quantityProblem's boundary (>= is enough),
// the "no data means no claim" rule for required.Grams == 0, and that a
// nameless spool is still identified by its numeric ID in the message.
func TestQuantityProblem(t *testing.T) {
	t.Run("enough filament produces no problem", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 1, Name: "Spool A", RemainingWeight: 500}
		required := FilamentGcodeUsage{Grams: 100}
		got := quantityProblem("T0", required, spool)
		if len(got) != 0 {
			t.Errorf("quantityProblem() = %v, want nil/empty", got)
		}
	})

	t.Run("exactly equal remaining and required is enough", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 1, Name: "Spool A", RemainingWeight: 100.0}
		required := FilamentGcodeUsage{Grams: 100.0}
		got := quantityProblem("T0", required, spool)
		if len(got) != 0 {
			t.Errorf("quantityProblem() = %v, want nil/empty (boundary: >= means enough)", got)
		}
	})

	t.Run("not enough filament produces one problem naming the spool", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 1, Name: "Spool A", RemainingWeight: 11.8}
		required := FilamentGcodeUsage{Grams: 24.3}
		got := quantityProblem("T0", required, spool)
		if len(got) != 1 {
			t.Fatalf("quantityProblem() = %v, want exactly 1 problem", got)
		}
		if got[0].Kind != GatewayProblemSpool {
			t.Errorf("quantityProblem() Kind = %v, want %v", got[0].Kind, GatewayProblemSpool)
		}
		if !strings.Contains(got[0].Message, "Spool A") {
			t.Errorf("quantityProblem() Message %q does not contain spool name %q", got[0].Message, "Spool A")
		}
	})

	t.Run("required.Grams == 0 produces no problem", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 1, Name: "Spool A", RemainingWeight: 0}
		required := FilamentGcodeUsage{Grams: 0}
		got := quantityProblem("T0", required, spool)
		if len(got) != 0 {
			t.Errorf("quantityProblem() = %v, want nil/empty (no data means no claim)", got)
		}
	})

	t.Run("nameless spool with not enough filament is identified by ID", func(t *testing.T) {
		spool := SpoolmanSpool{ID: 42, Name: "", RemainingWeight: 11.8}
		required := FilamentGcodeUsage{Grams: 24.3}
		got := quantityProblem("T0", required, spool)
		if len(got) != 1 {
			t.Fatalf("quantityProblem() = %v, want exactly 1 problem", got)
		}
		if !strings.Contains(got[0].Message, strconv.Itoa(spool.ID)) {
			t.Errorf("quantityProblem() Message %q does not identify spool by ID %d", got[0].Message, spool.ID)
		}
	})
}
