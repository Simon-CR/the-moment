package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Storage selection has to tell "the printer did not say" apart from "the
// printer said zero". Conflating them refused a writable USB stick on a real
// Core One with the message "no free space", which was not something anything
// had measured.

func storageServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/storage" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func clientFor(srv *httptest.Server) *PrusaLinkClient {
	return NewPrusaLinkClient(strings.TrimPrefix(srv.URL, "http://"), "k", 0, 0)
}

// The payload that exposed the bug: Buddy 6.5.7, writable stick, no free_space
// field at all.
func TestUploadStorage_MissingFreeSpaceIsUsable(t *testing.T) {
	srv := storageServer(t, `{"storage_list":[
		{"path":"/usb/","name":"usb","type":"USB","read_only":false,"available":true}
	]}`)
	got, err := clientFor(srv).UploadStorage()
	if err != nil {
		t.Fatalf("rejected a writable stick that simply did not report free space: %v", err)
	}
	if got != "/usb/" {
		t.Fatalf("got %q, want /usb/", got)
	}
}

// An explicit zero still means full, and must still be refused.
func TestUploadStorage_ExplicitZeroIsFull(t *testing.T) {
	srv := storageServer(t, `{"storage_list":[
		{"path":"/usb/","name":"usb","read_only":false,"available":true,"free_space":0}
	]}`)
	_, err := clientFor(srv).UploadStorage()
	if err == nil {
		t.Fatal("accepted a medium that reported zero free space")
	}
	if !strings.Contains(err.Error(), "no free space") {
		t.Fatalf("unhelpful error: %v", err)
	}
}

func TestUploadStorage_ReadOnlyIsSkipped(t *testing.T) {
	srv := storageServer(t, `{"storage_list":[
		{"path":"/usb/","name":"usb","read_only":true,"available":true,"free_space":900000000},
		{"path":"/local/","name":"local","read_only":false,"available":true,"free_space":500000}
	]}`)
	got, err := clientFor(srv).UploadStorage()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "/local/" {
		t.Fatalf("got %q, want /local/ (the read-only stick must be skipped)", got)
	}
}

// available:false means the slot is empty. A MISSING available must not be
// read as false, or this becomes the same bug in a different field.
func TestUploadStorage_AbsentMediumIsSkipped(t *testing.T) {
	srv := storageServer(t, `{"storage_list":[
		{"path":"/usb/","name":"usb","read_only":false,"available":false},
		{"path":"/local/","name":"local","read_only":false}
	]}`)
	got, err := clientFor(srv).UploadStorage()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "/local/" {
		t.Fatalf("got %q, want /local/ — a missing `available` must not read as false", got)
	}
}

func TestUploadStorage_NoMediaAtAll(t *testing.T) {
	srv := storageServer(t, `{"storage_list":[]}`)
	_, err := clientFor(srv).UploadStorage()
	if err == nil {
		t.Fatal("accepted a printer reporting no storage")
	}
	if !strings.Contains(err.Error(), "no storage media") {
		t.Fatalf("unhelpful error: %v", err)
	}
}

// The rejection message has to name what was wrong with each medium.
func TestUploadStorage_ExplainsEachRejection(t *testing.T) {
	srv := storageServer(t, `{"storage_list":[
		{"path":"/usb/","name":"usb","read_only":true,"available":true},
		{"path":"/local/","name":"local","read_only":false,"available":false}
	]}`)
	_, err := clientFor(srv).UploadStorage()
	if err == nil {
		t.Fatal("expected a refusal")
	}
	for _, want := range []string{"/usb/: read only", "/local/: not present"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
}
