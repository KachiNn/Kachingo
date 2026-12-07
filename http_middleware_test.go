package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestLoggingAddsRequestID(t *testing.T) {
	handler := requestLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-ID") != "client-trace-1" {
			t.Fatal("request id header not preserved")
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-ID", "client-trace-1")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status=%d", recorder.Code)
	}
	if recorder.Header().Get("X-Request-ID") != "client-trace-1" {
		t.Fatalf("response request id=%q", recorder.Header().Get("X-Request-ID"))
	}
}

func TestRequestLoggingReplacesInvalidRequestIDs(t *testing.T) {
	handler := requestLogging(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	for _, invalid := range []string{string(make([]byte, 128)), "bad\r\nid", "bad value", "bad,header"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-ID", invalid)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		id := recorder.Header().Get("X-Request-ID")
		if len(id) != 32 || !validRequestID(id) {
			t.Errorf("invalid request ID %q produced response ID %q", invalid, id)
		}
	}
}

func TestValidRequestIDCharacterSet(t *testing.T) {
	if !validRequestID("trace-1.a_b") {
		t.Fatal("safe request ID rejected")
	}
	for _, value := range []string{"", "space value", "comma,value", "line\nbreak", strings.Repeat("a", 65)} {
		if validRequestID(value) {
			t.Errorf("invalid request ID accepted: %q", value)
		}
	}
}
