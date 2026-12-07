package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMalformedLoginReleasesRateLimitReservation(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/rate-limit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	limiter := newLoginRateLimiter(1, time.Minute)
	s := &v1Server{db: db, loginLimiter: limiter}
	handler := s.routes()
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("{"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d: status=%d, want 400", i, w.Code)
		}
	}
	registerUser(t, handler, "after-malformed@example.com")
}

func TestSecurityAuditRecordsOutcomesWithoutCredentials(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var output bytes.Buffer
	s := &v1Server{db: db, auditLogger: slog.New(slog.NewJSONHandler(&output, nil))}
	handler := requestLogging(s.routes())
	const email = "audit-owner@example.com"
	const memberEmail = "audit-member@example.com"
	ownerToken := registerUser(t, handler, email)
	memberToken := registerUser(t, handler, memberEmail)
	output.Reset()

	call := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Request-ID", "audit-test-1")
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status=%d, want %d, body=%s", method, path, w.Code, want, w.Body)
		}
		return w
	}
	const wrongPassword = "incorrect-secret"
	call(http.MethodPost, "/api/v1/auth/login", "", apiJSON(t, map[string]string{"email": email, "password": wrongPassword}), http.StatusUnauthorized)
	created := call(http.MethodPost, "/api/v1/projects", ownerToken, apiJSON(t, map[string]string{"name": "Audit"}), http.StatusCreated)
	var p project
	decodeResponse(t, created, &p)
	projectPath := "/api/v1/projects/" + strconv.FormatInt(p.ID, 10)
	added := call(http.MethodPost, projectPath+"/members", ownerToken, apiJSON(t, map[string]string{"email": memberEmail, "role": "editor"}), http.StatusCreated)
	var member projectMember
	decodeResponse(t, added, &member)
	memberPath := projectPath + "/members/" + strconv.FormatInt(member.User.ID, 10)
	call(http.MethodPatch, memberPath, memberToken, apiJSON(t, map[string]string{"role": "viewer"}), http.StatusNotFound)
	call(http.MethodPatch, memberPath, ownerToken, apiJSON(t, map[string]string{"role": "viewer"}), http.StatusNoContent)
	call(http.MethodDelete, memberPath, ownerToken, "", http.StatusNoContent)
	call(http.MethodPost, "/api/v1/auth/logout", ownerToken, "", http.StatusNoContent)

	for _, secret := range []string{email, memberEmail, wrongPassword, ownerToken, memberToken} {
		if strings.Contains(output.String(), secret) {
			t.Fatal("audit emitted a credential or email address")
		}
	}
	want := [][2]string{{"login", "invalid_credentials"}, {"member_add", "succeeded"}, {"member_role_update", "rejected"}, {"member_role_update", "succeeded"}, {"member_remove", "succeeded"}, {"logout", "succeeded"}}
	decoder := json.NewDecoder(&output)
	for _, pair := range want {
		var event struct {
			Action    string `json:"action"`
			Outcome   string `json:"outcome"`
			RequestID string `json:"request_id"`
			ProjectID int64  `json:"project_id"`
			MemberID  int64  `json:"member_id"`
			Role      string `json:"role"`
		}
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Action != pair[0] || event.Outcome != pair[1] || event.RequestID != "audit-test-1" {
			t.Fatalf("unexpected audit event: %+v", event)
		}
		if strings.HasPrefix(event.Action, "member_") && (event.ProjectID != p.ID || event.Outcome == "succeeded" && event.MemberID != member.User.ID) {
			t.Fatalf("unexpected audit scope: %+v", event)
		}
		if event.Action == "member_role_update" && event.Outcome == "succeeded" && event.Role != "viewer" {
			t.Fatalf("unexpected audit role: %+v", event)
		}
	}
	if decoder.More() {
		t.Fatal("unexpected extra audit event")
	}
}
