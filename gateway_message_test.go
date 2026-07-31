// SPDX-License-Identifier: GPL-3.0-or-later
// The Moment — derived from FilaBridge (https://github.com/needo37/filabridge)
// Copyright (C) 2026 maudy2u

package main

// =============================================================================
// gateway_message_test.go
// =============================================================================
// Pins the message formatting rules in gateway_message.go against the
// PrusaSlicer behaviour documented there: only <, >, and & are escaped (and in
// that order), blank/whitespace-only lines and runs of internal whitespace are
// collapsed, and over-long messages are cut at a word boundary with a visible
// truncation notice rather than silently dropped by the slicer itself.
// =============================================================================

import (
	"strings"
	"testing"
)

func TestEscapeForSlicer(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"less than", "<", "&lt;"},
		{"greater than", ">", "&gt;"},
		{"ampersand", "&", "&amp;"},
		{
			"order matters: ampersand escaped before angle brackets",
			"a & b < c",
			"a &amp; b &lt; c",
		},
		{
			"already-escaped input is double-escaped by design",
			"&lt;",
			"&amp;lt;",
		},
		{
			"quotes and apostrophes are left alone",
			`it's "fine"`,
			`it's "fine"`,
		},
		{
			"utf-8 is untouched",
			"— à °C nº ± é",
			"— à °C nº ± é",
		},
		{"empty string", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := escapeForSlicer(tc.in); got != tc.want {
				t.Errorf("escapeForSlicer(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFormatRefusal(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{
			"multiple lines joined with newline",
			[]string{"first", "second"},
			"first\nsecond",
		},
		{
			"empty and whitespace-only lines dropped",
			[]string{"first", "", "   ", "\t", "second"},
			"first\nsecond",
		},
		{
			"runs of internal whitespace collapse to a single space",
			[]string{"Job needs:   24.3 g"},
			"Job needs: 24.3 g",
		},
		{
			"leading, trailing, and tab whitespace stripped",
			[]string{"\t  padded line  \t"},
			"padded line",
		},
		{
			"escaping applied per line",
			[]string{"remaining < required"},
			"remaining &lt; required",
		},
		{
			"no arguments returns empty string",
			nil,
			"",
		},
		{
			"realistic refusal",
			[]string{"not enough filament", "needs 24.3 g, spool 7 has 11.8 g"},
			"not enough filament\nneeds 24.3 g, spool 7 has 11.8 g",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatRefusal(tc.lines...); got != tc.want {
				t.Errorf("formatRefusal(%q) = %q, want %q", tc.lines, got, tc.want)
			}
		})
	}
}

func TestTruncateRefusal(t *testing.T) {
	t.Run("short message returned unchanged", func(t *testing.T) {
		msg := "short refusal message"
		if got := truncateRefusal(msg); got != msg {
			t.Errorf("truncateRefusal(%q) = %q, want unchanged", msg, got)
		}
	})

	t.Run("message exactly maxRefusalBytes long is unchanged", func(t *testing.T) {
		msg := strings.Repeat("a", maxRefusalBytes)
		if len(msg) != maxRefusalBytes {
			t.Fatalf("test setup: len(msg) = %d, want %d", len(msg), maxRefusalBytes)
		}
		if got := truncateRefusal(msg); got != msg {
			t.Errorf("truncateRefusal(<%d bytes>) modified an exactly-sized message", maxRefusalBytes)
		}
	})

	t.Run("over-long message is truncated with notice", func(t *testing.T) {
		msg := strings.Repeat("x", maxRefusalBytes*2)
		got := truncateRefusal(msg)
		if len(got) > maxRefusalBytes {
			t.Errorf("truncateRefusal result length = %d, want <= %d", len(got), maxRefusalBytes)
		}
		if !strings.HasSuffix(got, "… (truncated)") {
			t.Errorf("truncateRefusal(%q) = %q, want suffix %q", msg, got, "… (truncated)")
		}
	})

	t.Run("word boundary: over-long message is not cut mid-word", func(t *testing.T) {
		const word = "filament"
		// Build a message long enough to require truncation out of repeated
		// whole words separated by single spaces.
		words := make([]string, 0, maxRefusalBytes)
		for len(strings.Join(words, " ")) <= maxRefusalBytes*2 {
			words = append(words, word)
		}
		msg := strings.Join(words, " ")

		got := truncateRefusal(msg)
		if len(got) > maxRefusalBytes {
			t.Fatalf("truncateRefusal result length = %d, want <= %d", len(got), maxRefusalBytes)
		}

		visible := strings.TrimSuffix(got, "… (truncated)")
		if visible == got {
			t.Fatalf("truncateRefusal(%q) = %q, missing truncation notice", msg, got)
		}

		// The visible prefix must be composed of whole "word" tokens: joining
		// them back with a single space must reproduce it exactly, with no
		// partial word left dangling at the end.
		visible = strings.TrimRight(visible, " ")
		tokens := strings.Split(visible, " ")
		for i, tok := range tokens {
			if tok != word {
				t.Errorf("truncateRefusal cut mid-word: token %d = %q, want %q (full visible text: %q)",
					i, tok, word, visible)
			}
		}
	})

	t.Run("pathological message with no spaces is still truncated", func(t *testing.T) {
		msg := strings.Repeat("x", 5000)
		got := truncateRefusal(msg)
		if len(got) > maxRefusalBytes {
			t.Errorf("truncateRefusal result length = %d, want <= %d", len(got), maxRefusalBytes)
		}
		if !strings.HasSuffix(got, "… (truncated)") {
			t.Errorf("truncateRefusal(%q) missing truncation notice, got %q", msg, got)
		}
	})
}

// gwMsgTestFormatRefusalTruncates is a small integration check that
// formatRefusal itself enforces the maxRefusalBytes budget end-to-end, not
// just the truncateRefusal helper in isolation.
func TestFormatRefusalAppliesTruncation(t *testing.T) {
	lines := []string{
		strings.Repeat("filament shortage detail ", 40),
		strings.Repeat("spool detail ", 40),
	}
	combined := strings.Join(lines, "")
	if len(combined) <= maxRefusalBytes {
		t.Fatalf("test setup: combined input length %d must exceed maxRefusalBytes %d", len(combined), maxRefusalBytes)
	}

	got := formatRefusal(lines...)
	if len(got) > maxRefusalBytes {
		t.Errorf("formatRefusal result length = %d, want <= %d", len(got), maxRefusalBytes)
	}
	if !strings.HasSuffix(got, "… (truncated)") {
		t.Errorf("formatRefusal(%v) = %q, want suffix %q", lines, got, "… (truncated)")
	}
}
