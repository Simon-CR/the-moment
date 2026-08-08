package main

// Pushing a file TO a printer. Until now The Moment has only ever read from
// printers — it polls state and records what already happened. The gateway
// workflow needs the opposite direction: accept a sliced file, decide whether it
// should run, and only then hand it to the machine.
//
//	PrusaLink  PUT  /api/v1/files/{storage}/{path}   raw body, decisions in headers
//
// The details here are not guessed from documentation — they are taken from
// PrusaSlicer's own implementation (src/slic3r/Utils/OctoPrint.cpp,
// PrusaLink::put_inner), which is the reference client PrusaLink is actually
// tested against. Two of them are load-bearing and easy to get wrong; both are
// commented at the point of use.
//
// PrusaLink only, deliberately. A Moonraker uploader was here and was removed:
// Klipper can refuse a job from inside PRINT_START, which beats a gateway on
// every count. The macro fires on EVERY start path — Mainsail, Fluidd,
// KlipperScreen, the job queue, a reprint from history — whereas a gateway only
// ever sees jobs the slicer routes through it. Prusa has no equivalent hook, so
// intercepting before the send is the only place a check can live there.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// GcodeUploader is implemented by every printer client a file can be pushed to.
// It is deliberately narrow: the gateway decides whether to send, and this is
// the only thing it needs from a printer to act on that decision.
type GcodeUploader interface {
	// UploadGcode stores content on the printer as filename. When startPrint is
	// true the printer begins printing it immediately.
	UploadGcode(filename string, content []byte, startPrint bool) error
}

// Compile-time proof that the client satisfies the interface. Without this a
// mismatch would only surface wherever the gateway assigns one, which is far
// from the code that broke.
var _ GcodeUploader = (*PrusaLinkClient)(nil)

// ─── PrusaLink ───────────────────────────────────────────────────────────────

// PrusaLinkStorage is one entry from GET /api/v1/storage. Both ReadOnly and
// FreeSpace matter: a Core One reports its USB stick and its internal storage
// together, and read-only media is exactly what has already cost this project
// filament data elsewhere.
//
// FreeSpace and Available are POINTERS because absent and zero mean different
// things, and this firmware omits both. A Core One on Buddy 6.5.7 answers:
//
//	{"path":"/usb/","name":"usb","type":"USB","read_only":false,"available":true}
//
// with no free_space at all. Decoded into an int64 that is 0, which read as
// "full", so a perfectly good USB stick was refused with "no free space" —
// a message stating a measurement that had never been taken.
type PrusaLinkStorage struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ReadOnly  bool   `json:"read_only"`
	FreeSpace *int64 `json:"free_space"`
	Available *bool  `json:"available"`
}

// Storages lists the printer's storage media.
func (c *PrusaLinkClient) Storages() ([]PrusaLinkStorage, error) {
	req, err := http.NewRequest("GET", c.baseURL+"/api/v1/storage", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create storage request: %w", err)
	}
	c.addAPIKey(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to list PrusaLink storage: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read storage response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("PrusaLink storage error: %d - %s", resp.StatusCode, string(body))
	}

	var payload struct {
		StorageList []PrusaLinkStorage `json:"storage_list"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("failed to decode storage response: %w", err)
	}
	return payload.StorageList, nil
}

// UploadStorage picks where to put an uploaded file, applying the same rule as
// PrusaSlicer: writable, with space on it. Returning a clear error beats letting
// the PUT fail against read-only media with a status the user has to decode.
func (c *PrusaLinkClient) UploadStorage() (string, error) {
	storages, err := c.Storages()
	if err != nil {
		return "", err
	}
	for _, s := range storages {
		if s.ReadOnly {
			continue
		}
		// Only skip when the printer says the medium is absent. A missing
		// `available` must not read as false.
		if s.Available != nil && !*s.Available {
			continue
		}
		// UNKNOWN FREE SPACE IS NOT THE SAME AS NONE. Buddy 6.5.7 omits
		// free_space entirely, and refusing on that made a writable stick look
		// full. When the figure is absent, try the upload: the printer refuses
		// the write itself if it is genuinely out of room, and a refusal from
		// the printer is worth more than a guess made here.
		if s.FreeSpace != nil && *s.FreeSpace <= 0 {
			continue
		}
		return s.Path, nil
	}
	if len(storages) == 0 {
		return "", fmt.Errorf("printer reports no storage media")
	}
	// Say which media were rejected and why — "no suitable storage" alone sends
	// people hunting for a fault that is usually just a write-protected stick.
	var detail []string
	for _, s := range storages {
		switch {
		case s.ReadOnly:
			detail = append(detail, fmt.Sprintf("%s: read only", s.Path))
		case s.Available != nil && !*s.Available:
			detail = append(detail, fmt.Sprintf("%s: not present", s.Path))
		case s.FreeSpace != nil && *s.FreeSpace <= 0:
			detail = append(detail, fmt.Sprintf("%s: no free space", s.Path))
		}
	}
	return "", fmt.Errorf("no writable storage on printer (%s)", strings.Join(detail, "; "))
}

// UploadGcode stores a file on the printer's first writable storage.
func (c *PrusaLinkClient) UploadGcode(filename string, content []byte, startPrint bool) error {
	storage, err := c.UploadStorage()
	if err != nil {
		return err
	}
	return c.UploadGcodeTo(storage, filename, content, startPrint)
}

// UploadGcodeTo stores a file on a named storage.
func (c *PrusaLinkClient) UploadGcodeTo(storage, filename string, content []byte, startPrint bool) error {
	url := fmt.Sprintf("%s/api/v1/files/%s/%s",
		c.baseURL,
		strings.Trim(storage, "/"),
		escapePathElements(filename))

	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(content))
	if err != nil {
		return fmt.Errorf("failed to create upload request: %w", err)
	}
	c.addAPIKey(req)

	// PrusaSlicer sends exactly this content type for G-code. It is not
	// application/octet-stream and not text/plain.
	req.Header.Set("Content-Type", "text/x.gcode")
	req.Header.Set("Overwrite", "?1")
	req.ContentLength = int64(len(content))

	// Print-After-Upload must be OMITTED rather than set false. PrusaLink treats
	// any non-empty value as true, so sending "?0" or "false" starts the print —
	// the opposite of what was asked. PrusaSlicer works around the same bug and
	// flags it in a comment; getting this wrong means a job we decided to hold
	// back prints anyway.
	if startPrint {
		req.Header.Set("Print-After-Upload", "?1")
	}

	// uploadClient, not httpClient: the polling client's 10 s deadline refuses
	// any real print file, and PrusaLink withholds the response header until
	// the whole body is written to USB. See NewPrusaLinkClient.
	//
	// The DefaultClient fallback matters: a zero-value PrusaLinkClient has BOTH
	// clients nil (one is built for parsing helpers that make no requests), and
	// falling back to the equally-nil httpClient still panics.
	client := c.uploadClient
	if client == nil {
		client = c.httpClient
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload to PrusaLink: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("PrusaLink upload failed: HTTP %d - %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// escapePathElements percent-escapes each path segment while leaving the
// separators intact, matching PrusaSlicer's escape_path_by_element. Escaping the
// whole string would turn the separators into %2F and flatten the directory.
func escapePathElements(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// escapeQuotes protects a filename embedded in a Content-Disposition header.
// Go's multipart helper does the same thing; it is repeated here because the
// part header is constructed manually.
func escapeQuotes(s string) string {
	return strings.NewReplacer("\\", "\\\\", `"`, "\\\"").Replace(s)
}
