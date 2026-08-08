package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Polling and uploading want opposite timeouts. A status request that has not
// answered in ten seconds means the printer is off; an upload that has not
// answered in ten seconds means the file is large and PrusaLink is still
// writing it to USB. Sharing one client refused every real print file.

// The upload must survive a printer that withholds its response header while
// it writes to USB — which is what PrusaLink does.
func TestUpload_SurvivesSlowPrusaLinkResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Longer than the 10 s polling deadline would allow, short enough to
		// keep the test quick.
		time.Sleep(1200 * time.Millisecond)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	// timeout=1 s (polling, deliberately too short), fileDownloadTimeout=30 s.
	c := NewPrusaLinkClient(strings.TrimPrefix(srv.URL, "http://"), "k", 1, 30)

	if err := c.UploadGcodeTo("/usb/", "part.bgcode", []byte("G28\n"), false); err != nil {
		t.Fatalf("upload failed against a printer that answered in 1.2 s: %v", err)
	}
}

// The polling client must NOT inherit the long timeout, or a dead printer
// would take ten minutes to be reported as dead.
func TestPolling_StaysImpatient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second)
		fmt.Fprint(w, `{"printer":{"state":"IDLE"}}`)
	}))
	defer srv.Close()

	c := NewPrusaLinkClient(strings.TrimPrefix(srv.URL, "http://"), "k", 1, 30)

	start := time.Now()
	_, err := c.Storages()
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("polling waited for a printer that took 3 s with a 1 s timeout")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("polling took %v — it inherited the upload timeout", elapsed)
	}
}

// A zero-value client (used for pure parsing helpers) must not panic on the
// nil uploadClient.
func TestUpload_ZeroValueClientDoesNotPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zero-value PrusaLinkClient panicked: %v", r)
		}
	}()
	_ = (&PrusaLinkClient{}).UploadGcodeTo("/usb/", "x.bgcode", []byte("G28\n"), false)
}
