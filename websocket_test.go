package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func wsTestURL(t *testing.T, server *httptest.Server, handler http.Handler, bearerToken string) string {
	return wsTestURLAtPath(t, server, handler, "", bearerToken)
}

func wsTestURLAtPath(t *testing.T, server *httptest.Server, handler http.Handler, path, bearerToken string) string {
	t.Helper()
	response := callAPI(handler, http.MethodPost, "/api/v1/auth/ws-ticket", bearerToken, "")
	if response.Code != http.StatusOK {
		t.Fatalf("issue WebSocket ticket status=%d body=%s", response.Code, response.Body.String())
	}
	var result struct {
		Ticket string `json:"ticket"`
	}
	decodeResponse(t, response, &result)
	return "ws" + strings.TrimPrefix(server.URL, "http") + path + "?ticket=" + result.Ticket
}

func TestWebSocketTicketEndpointLimitsOutstandingTickets(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/ws-ticket-limit.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := (&v1Server{db: db}).routes()
	token := registerUser(t, handler, "ws-ticket-limit@example.com")
	for i := 0; i < maxWSTicketsPerSession; i++ {
		response := callAPI(handler, http.MethodPost, "/api/v1/auth/ws-ticket", token, "")
		if response.Code != http.StatusOK {
			t.Fatalf("ticket %d status=%d body=%s", i+1, response.Code, response.Body.String())
		}
	}
	limited := callAPI(handler, http.MethodPost, "/api/v1/auth/ws-ticket", token, "")
	if limited.Code != http.StatusTooManyRequests {
		t.Fatalf("ticket limit status=%d body=%s", limited.Code, limited.Body.String())
	}
}

func TestWebSocketAuth(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/ws-auth.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub := newWSHub(sqliteAuthRepository{db: db})
	go hub.run()
	defer hub.shutdown()
	v1 := &v1Server{db: db, wsHub: hub}
	handler := v1.wsHandler(hub)
	ownerToken := registerUser(t, v1.routes(), "ws-owner@example.com")

	t.Run("missing ticket", func(t *testing.T) {
		server := httptest.NewServer(handler)
		defer server.Close()
		_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("dial=(%v,%v), want 401 without ticket", err, resp)
		}
	})

	t.Run("legacy bearer rejected", func(t *testing.T) {
		server := httptest.NewServer(handler)
		defer server.Close()
		wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "?token=" + ownerToken
		_, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("legacy bearer dial=(%v,%v), want 401", err, resp)
		}
	})

	t.Run("ticket is single-use", func(t *testing.T) {
		server := httptest.NewServer(handler)
		defer server.Close()
		wsURL := wsTestURL(t, server, v1.routes(), ownerToken)
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("ticket dial=(%v,%v), want 101", err, resp)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		_, replayResp, replayErr := websocket.DefaultDialer.Dial(wsURL, nil)
		if replayErr == nil || replayResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("replay dial=(%v,%v), want 401", replayErr, replayResp)
		}
	})

	t.Run("ticket invalidated by logout", func(t *testing.T) {
		server := httptest.NewServer(handler)
		defer server.Close()
		wsURL := wsTestURL(t, server, v1.routes(), ownerToken)
		logout := callAPI(v1.routes(), http.MethodPost, "/api/v1/auth/logout", ownerToken, "")
		if logout.Code != http.StatusNoContent {
			t.Fatalf("logout status=%d", logout.Code)
		}
		_, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("post-logout dial=(%v,%v), want 401", err, resp)
		}
	})
}

func TestWebSocketBroadcast(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/ws-broadcast.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub := newWSHub(sqliteAuthRepository{db: db})
	go hub.run()
	defer hub.shutdown()
	v1 := &v1Server{db: db, wsHub: hub}

	ownerToken := registerUser(t, v1.routes(), "ws-broadcast-owner@example.com")
	viewerToken := registerUser(t, v1.routes(), "ws-broadcast-viewer@example.com")

	createResp := callAPI(v1.routes(), http.MethodPost, "/api/v1/projects", ownerToken, apiJSON(t, map[string]string{"name": "WebSocket Test"}))
	if createResp.Code != http.StatusCreated {
		t.Fatalf("create project failed: %d", createResp.Code)
	}
	var project struct {
		ID int64 `json:"id"`
	}
	decodeResponse(t, createResp, &project)

	addResp := callAPI(v1.routes(), http.MethodPost, "/api/v1/projects/1/members", ownerToken, apiJSON(t, map[string]any{"email": "ws-broadcast-viewer@example.com", "role": "viewer"}))
	if addResp.Code != http.StatusCreated {
		t.Fatalf("add member failed: %d", addResp.Code)
	}

	server := httptest.NewServer(v1.wsHandler(hub))
	defer server.Close()
	ownerConn, _, err := websocket.DefaultDialer.Dial(wsTestURL(t, server, v1.routes(), ownerToken), nil)
	if err != nil {
		t.Fatalf("owner dial failed: %v", err)
	}
	defer ownerConn.Close()

	viewerConn, _, err := websocket.DefaultDialer.Dial(wsTestURL(t, server, v1.routes(), viewerToken), nil)
	if err != nil {
		t.Fatalf("viewer dial failed: %v", err)
	}
	defer viewerConn.Close()

	time.Sleep(100 * time.Millisecond)

	taskResp := callAPI(v1.routes(), http.MethodPost, "/api/v1/projects/1/tasks", ownerToken, apiJSON(t, map[string]string{"title": "WebSocket task"}))
	if taskResp.Code != http.StatusCreated {
		t.Fatalf("create task failed: %d", taskResp.Code)
	}

	ownerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var ownerMsg wsMessage
	if err := ownerConn.ReadJSON(&ownerMsg); err != nil {
		t.Fatalf("owner read message failed: %v", err)
	}
	if ownerMsg.Type != "task_created" {
		t.Errorf("owner message type=%s, want task_created", ownerMsg.Type)
	}
	if ownerMsg.ProjectID != project.ID {
		t.Errorf("owner message project_id=%d, want %d", ownerMsg.ProjectID, project.ID)
	}

	viewerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var viewerMsg wsMessage
	if err := viewerConn.ReadJSON(&viewerMsg); err != nil {
		t.Fatalf("viewer read message failed: %v", err)
	}
	if viewerMsg.Type != "task_created" {
		t.Errorf("viewer message type=%s, want task_created", viewerMsg.Type)
	}
	deleted := callAPI(v1.routes(), http.MethodDelete, "/api/v1/projects/1/tasks/1", ownerToken, "")
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete task status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	for _, conn := range []*websocket.Conn{ownerConn, viewerConn} {
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var msg wsMessage
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("read task_deleted event: %v", err)
		}
		var payload struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(msg.Data, &payload); err != nil || msg.Type != "task_deleted" || msg.ProjectID != project.ID || payload.ID != 1 {
			t.Fatalf("unexpected delete event: %+v payload=%+v err=%v", msg, payload, err)
		}
	}
}

func TestWebSocketTaskUpdate(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/ws-update.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub := newWSHub(sqliteAuthRepository{db: db})
	go hub.run()
	defer hub.shutdown()
	v1 := &v1Server{db: db, wsHub: hub}

	ownerToken := registerUser(t, v1.routes(), "ws-update-owner@example.com")

	callAPI(v1.routes(), http.MethodPost, "/api/v1/projects", ownerToken, apiJSON(t, map[string]string{"name": "Update Test"}))
	taskResp := callAPI(v1.routes(), http.MethodPost, "/api/v1/projects/1/tasks", ownerToken, apiJSON(t, map[string]string{"title": "Initial"}))
	var task struct {
		ID      int64 `json:"id"`
		Version int64 `json:"version"`
	}
	decodeResponse(t, taskResp, &task)

	server := httptest.NewServer(v1.wsHandler(hub))
	defer server.Close()
	wsURL := wsTestURL(t, server, v1.routes(), ownerToken)

	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	defer conn.Close()

	time.Sleep(100 * time.Millisecond)

	callAPI(v1.routes(), http.MethodPatch, "/api/v1/projects/1/tasks/1", ownerToken, apiJSON(t, map[string]any{"title": "Updated", "version": task.Version}))

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg wsMessage
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("read message failed: %v", err)
	}
	if msg.Type != "task_updated" {
		t.Errorf("message type=%s, want task_updated", msg.Type)
	}
}

func TestWebSocketCommentCreated(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/ws-comment.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub := newWSHub(sqliteAuthRepository{db: db})
	go hub.run()
	defer hub.shutdown()
	v1 := &v1Server{db: db, wsHub: hub}

	ownerToken := registerUser(t, v1.routes(), "ws-comment-owner@example.com")

	callAPI(v1.routes(), http.MethodPost, "/api/v1/projects", ownerToken, apiJSON(t, map[string]string{"name": "Comment Test"}))
	callAPI(v1.routes(), http.MethodPost, "/api/v1/projects/1/tasks", ownerToken, apiJSON(t, map[string]string{"title": "Task"}))

	server := httptest.NewServer(v1.wsHandler(hub))
	defer server.Close()
	wsURL := wsTestURL(t, server, v1.routes(), ownerToken)

	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	defer conn.Close()

	time.Sleep(100 * time.Millisecond)

	callAPI(v1.routes(), http.MethodPost, "/api/v1/projects/1/tasks/1/comments", ownerToken, apiJSON(t, map[string]string{"body": "Test comment"}))

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg wsMessage
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("read message failed: %v", err)
	}
	if msg.Type != "comment_created" {
		t.Errorf("message type=%s, want comment_created", msg.Type)
	}
}
