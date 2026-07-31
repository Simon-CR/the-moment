package main

// Formatting for messages the gateway sends back to a slicer.
//
// These rules are not style preferences — each one was measured against
// PrusaSlicer 2.9.6 by returning a differently-shaped refusal and observing what
// the user actually saw. The slicer shows our response body verbatim
// (PrintHost.cpp:81-89) inside a wxWidgets ErrorDialog whose content area is an
// HTML renderer, and that renderer is where the surprises live:
//
//	measured   plain ASCII             shown verbatim, prefixed "HTTP <status>: "
//	measured   "<b>7</b>"              tags STRIPPED — the body is parsed as HTML
//	measured   "remaining < required"  everything from "<" onward SILENTLY DROPPED
//	measured   "a\n\nb"                newlines survive; blank lines collapse
//	measured   "Job:   24.3 g"         runs of spaces collapse to one
//	measured   accents, —, °, ±, nº    UTF-8 survives intact
//	measured   ~1150 characters        cut mid-word at roughly 1000
//
// The angle-bracket case is the reason this file exists. "remaining < required"
// is the most natural way to phrase a filament shortfall, and it truncates the
// message with no indication anything was lost — the user sees a sentence that
// simply stops. Worse, a filename is user-controlled: a part named "bracket<1>"
// would silently swallow the rest of any message quoting it.

import "strings"

// maxRefusalBytes keeps a message comfortably inside the roughly 1000-character
// limit measured in PrusaSlicer. The margin absorbs the "HTTP 409: " prefix the
// slicer adds and any growth from escaping, since one "<" becomes four bytes.
const maxRefusalBytes = 700

// escapeForSlicer neutralises the three characters that the slicer's HTML
// renderer treats as markup.
//
// Only these three are escaped, deliberately. html.EscapeString would also
// convert quotes and apostrophes to entities, which render fine in the slicer
// but make the raw body unpleasant for anything reading it as plain text —
// curl, logs, or a future non-HTML client. These three are the only ones that
// change how much of the message survives.
//
// Ampersand must be replaced first; doing it later would re-escape the
// ampersands introduced by the other two.
func escapeForSlicer(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(s)
}

// formatRefusal renders one line per fact, which is the only layout the slicer
// preserves. Callers should not attempt column alignment: runs of spaces
// collapse, so padded columns arrive ragged.
//
// Empty lines are dropped rather than passed through, since the renderer
// collapses them anyway — better that the output matches what was intended than
// that it silently differ.
func formatRefusal(lines ...string) string {
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		// Collapse internal whitespace ourselves so the string we log and the
		// string the user sees are the same. Otherwise a message looks aligned
		// in the logs and ragged on screen, and the difference is invisible
		// until someone reports it.
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		kept = append(kept, escapeForSlicer(line))
	}

	msg := strings.Join(kept, "\n")
	return truncateRefusal(msg)
}

// truncateRefusal cuts over-long messages at a word boundary and says so. The
// slicer truncates silently at around 1000 characters; a message that stops
// mid-word with no explanation reads like a bug in the printer, so if anything
// has to be lost the user should at least know it happened.
func truncateRefusal(msg string) string {
	if len(msg) <= maxRefusalBytes {
		return msg
	}

	const notice = "… (truncated)"
	cut := maxRefusalBytes - len(notice)

	// Prefer breaking at whitespace so the visible text ends on a whole word.
	// Only look back a short distance: a message with no spaces at all should
	// still be cut rather than returned whole.
	if idx := strings.LastIndexAny(msg[:cut], " \n"); idx > cut-40 {
		cut = idx
	}
	return strings.TrimRight(msg[:cut], " \n") + notice
}
