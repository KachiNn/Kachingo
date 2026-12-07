package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestBrowserCookieSession(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/cookie.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const origin = "https://tasks.example.com"
	config, err := parseAuthCookieConfig("", origin)
	if err != nil {
		t.Fatal(err)
	}
	hub := newWSHub(sqliteAuthRepository{db: db})
	go hub.run()
	defer hub.shutdown()
	s := &v1Server{db: db, authCookies: config, wsHub: hub}
	handler := s.routes()
	registerUser(t, handler, "cookie@example.com")
	loginBody := apiJSON(t, map[string]string{"email": "cookie@example.com", "password": "secure-password-123"})
	login := func(requestOrigin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(loginBody))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(cookieAuthHeaderName, "cookie")
		r.Header.Set("Origin", requestOrigin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if response := login("https://other.example.com"); response.Code != http.StatusForbidden {
		t.Fatalf("cross-origin login: status=%d", response.Code)
	}
	response := login(origin)
	if response.Code != http.StatusOK {
		t.Fatalf("cookie login: status=%d body=%s", response.Code, response.Body)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cookie login Cache-Control=%q, want no-store", got)
	}
	var payload map[string]any
	decodeResponse(t, response, &payload)
	if _, hasToken := payload["token"]; hasToken || payload["auth_mode"] != "cookie" {
		t.Fatal("cookie login returned an unexpected response")
	}
	cookies := authResponseCookies(t, response)
	session, csrf := cookies[defaultSessionCookieName], cookies[defaultCSRFCookieName]
	if !session.HttpOnly || session.Path != "/api/v1" || csrf.HttpOnly || csrf.Path != "/" {
		t.Fatal("session or CSRF cookie has unexpected scope")
	}
	for _, cookie := range cookies {
		if !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge <= 0 || cookie.Domain != "" {
			t.Fatalf("unexpected attributes for %s", cookie.Name)
		}
	}

	call := func(method, path, requestOrigin, csrfHeader string, csrfCookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(session)
		if csrfCookie != nil {
			r.AddCookie(csrfCookie)
		}
		r.Header.Set("Origin", requestOrigin)
		r.Header.Set(csrfHeaderName, csrfHeader)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if response := call(http.MethodGet, "/api/v1/me", "", "", nil); response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cookie me: status=%d Cache-Control=%q", response.Code, response.Header().Get("Cache-Control"))
	}
	const ticketPath = "/api/v1/auth/ws-ticket"
	foreignCSRF := &http.Cookie{Name: csrf.Name, Value: "unbound-token"}
	for _, tc := range []struct {
		name, origin, header string
		cookie               *http.Cookie
	}{
		{"missing cookie", origin, csrf.Value, nil},
		{"missing header", origin, "", csrf},
		{"missing origin", "", csrf.Value, csrf},
		{"foreign origin", "https://other.example.com", csrf.Value, csrf},
		{"unbound token", origin, foreignCSRF.Value, foreignCSRF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if response := call(http.MethodPost, ticketPath, tc.origin, tc.header, tc.cookie); response.Code != http.StatusForbidden {
				t.Fatalf("status=%d, want 403", response.Code)
			}
		})
	}
	response = call(http.MethodPost, ticketPath, origin, csrf.Value, csrf)
	if response.Code != http.StatusOK {
		t.Fatalf("cookie ticket: status=%d body=%s", response.Code, response.Body)
	}
	var result struct{ Ticket string }
	decodeResponse(t, response, &result)
	server := httptest.NewServer(s.wsHandler(hub))
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "?ticket=" + result.Ticket
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Origin": {origin}})
	if err != nil {
		t.Fatalf("dial with cookie-issued ticket: %v", err)
	}
	defer conn.Close()

	response = call(http.MethodPost, "/api/v1/auth/logout", origin, csrf.Value, csrf)
	if response.Code != http.StatusNoContent {
		t.Fatalf("cookie logout: status=%d", response.Code)
	}
	for _, cookie := range authResponseCookies(t, response) {
		if cookie.MaxAge >= 0 {
			t.Fatalf("logout did not expire %s", cookie.Name)
		}
	}
	if response := call(http.MethodGet, "/api/v1/me", "", "", nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie: status=%d", response.Code)
	}
	hub.shutdown()
	conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := conn.ReadMessage(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("socket was not closed by hub shutdown: %v", err)
	}
	if response := callAPI(s.wsHandler(hub), http.MethodGet, "/ws", "", ""); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("handshake after shutdown: status=%d", response.Code)
	}
}

func TestLegacyBearerSessionRotation(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/rotation.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &v1Server{db: db, authCookies: defaultAuthCookieConfig(false)}
	handler := s.routes()
	token := registerUser(t, handler, "migration@example.com")
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339Nano)
	if _, err := db.Exec("UPDATE sessions SET expires_at=? WHERE token_hash=?", expires, tokenDigest(token)); err != nil {
		t.Fatal(err)
	}
	rotate := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://localhost:8080/api/v1/auth/cookie-session", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Origin", "http://localhost:8080")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	response := rotate()
	if response.Code != http.StatusOK {
		t.Fatalf("rotation: status=%d body=%s", response.Code, response.Body)
	}
	var result struct {
		ExpiresAt string `json:"expires_at"`
	}
	decodeResponse(t, response, &result)
	if result.ExpiresAt != expires {
		t.Fatalf("rotation expiry=%s, want %s", result.ExpiresAt, expires)
	}
	if response := rotate(); response.Code != http.StatusUnauthorized {
		t.Fatalf("repeat rotation: status=%d", response.Code)
	}
	if response := callAPI(handler, http.MethodGet, "/api/v1/me", token, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("old bearer: status=%d", response.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	r.AddCookie(authResponseCookies(t, response)[defaultSessionCookieName])
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("rotated cookie: status=%d", w.Code)
	}
}

func authResponseCookies(t *testing.T, response *httptest.ResponseRecorder) map[string]*http.Cookie {
	t.Helper()
	cookies := make(map[string]*http.Cookie)
	for _, cookie := range response.Result().Cookies() {
		cookies[cookie.Name] = cookie
	}
	if cookies[defaultSessionCookieName] == nil || cookies[defaultCSRFCookieName] == nil {
		t.Fatal("response is missing session or CSRF cookie")
	}
	return cookies
}
