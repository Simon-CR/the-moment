package main

// Pushing a file TO a printer. Until now The Moment has only ever read from
// printers — it polls state and records what already happened. The gateway
// workflow needs the opposite direction: accept a sliced file, decide whether it
// should run, and only then hand it to the machine.
//
// The two protocols differ more than they look:
//
//	PrusaLink  PUT  /api/v1/files/{storage}/{path}   raw body, decisions in headers
//	Moonraker  POST /server/files/upload             multipart, decisions in form fields
//
// The PrusaLink details here are not guessed from documentation — they are taken
// from PrusaSlicer's own implementation (src/slic3r/Utils/OctoPrint.cpp,
// PrusaLink::put_inner), which is the reference client PrusaLink is actually
// tested against. Two of them are load-bearing and easy to get wrong; both are
// commented at the point of use.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"
)

// GcodeUploader is implemented by every printer client a file can be pushed to.
// It is deliberately narrow: the gateway decides whether to send, and this is
// the only thing it needs from a printer to act on that decision.
type GcodeUploader interface {
	// UploadGcode stores content on the printer as filename. When startPrint is
	// true the printer begins printing it immediately.
	UploadGcode(filename string, content []byte, startPrint bool) error
}

// Compile-time proof that both clients satisfy the interface. Without these a
// mismatch would only surface wherever the gateway assigns one, which is far
// from the code that broke.
var (
	_ GcodeUploader = (*PrusaLinkClient)(nil)
	_ GcodeUploader = (*MoonrakerClient)(nil)
	_ GcodeUploader = (*MoonrakerUploader)(nil)
)

// ─── PrusaLink ───────────────────────────────────────────────────────────────

// PrusaLinkStorage is one entry from GET /api/v1/storage. Both ReadOnly and
// FreeSpace matter: a Core One reports its USB stick and its internal storage
// together, and read-only media is exactly what has already cost this project
// filament data elsewhere.
type PrusaLinkStorage struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ReadOnly  bool   `json:"read_only"`
	FreeSpace int64  `json:"free_space"`
	Available bool   `json:"available"`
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
		if !s.ReadOnly && s.FreeSpace > 0 {
			return s.Path, nil
		}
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
		case s.FreeSpace <= 0:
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

	resp, err := c.httpClient.Do(req)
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

// ─── Moonraker ───────────────────────────────────────────────────────────────

// MoonrakerUploader pushes files to Moonraker over plain HTTP.
//
// It exists separately from MoonrakerClient because that type opens a
// WebSocket and starts a reconnecting goroutine the moment it is constructed.
// Building one per upload would leak a connection and a goroutine for every
// job sent. Uploading needs neither — it is one HTTP request — so the gateway
// uses this instead.
type MoonrakerUploader struct {
	host       string
	httpClient *http.Client
}

// NewMoonrakerUploader builds a stateless uploader. There is nothing to close.
func NewMoonrakerUploader(host string) *MoonrakerUploader {
	return &MoonrakerUploader{
		host: normalizeMoonrakerHost(host),
		// Generous next to the default client: a 44 MB job over a slow link
		// takes appreciably longer than a status query.
		httpClient: &http.Client{Timeout: 5 * time.Minute},
	}
}

// UploadGcode stores a file in Moonraker's gcodes root.
func (u *MoonrakerUploader) UploadGcode(filename string, content []byte, startPrint bool) error {
	return uploadToMoonraker(u.httpClient, u.host, filename, content, startPrint)
}

// UploadGcode stores a file in Moonraker's gcodes root using an existing
// client's connection settings.
func (c *MoonrakerClient) UploadGcode(filename string, content []byte, startPrint bool) error {
	return uploadToMoonraker(c.httpClient, c.host, filename, content, startPrint)
}

func uploadToMoonraker(httpClient *http.Client, host, filename string, content []byte, startPrint bool) error {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	// "gcodes" is the only root a print can be started from; config and logs
	// exist but are not printable.
	if err := writer.WriteField("root", "gcodes"); err != nil {
		return fmt.Errorf("failed to build upload form: %w", err)
	}

	// Unlike PrusaLink, Moonraker compares this against the literal string
	// "true", so a false value is harmless. It is still only sent when starting,
	// to keep the two implementations reasoning the same way.
	if startPrint {
		if err := writer.WriteField("print", "true"); err != nil {
			return fmt.Errorf("failed to build upload form: %w", err)
		}
	}

	// The file part is written by hand rather than with CreateFormFile so the
	// content type is G-code rather than the application/octet-stream that
	// helper hardcodes.
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="file"; filename="%s"`, escapeQuotes(filename)))
	header.Set("Content-Type", "text/x.gcode")
	part, err := writer.CreatePart(header)
	if err != nil {
		return fmt.Errorf("failed to build upload form: %w", err)
	}
	if _, err := part.Write(content); err != nil {
		return fmt.Errorf("failed to write upload body: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("failed to finalise upload form: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://%s/server/files/upload", host), &body)
	if err != nil {
		return fmt.Errorf("failed to create upload request: %w", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to upload to Moonraker: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Moonraker upload failed: HTTP %d - %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// escapeQuotes protects a filename embedded in a Content-Disposition header.
// Go's multipart helper does the same thing; it is repeated here because the
// part header is constructed manually.
func escapeQuotes(s string) string {
	return strings.NewReplacer("\\", "\\\\", `"`, "\\\"").Replace(s)
}
