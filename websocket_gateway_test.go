package main

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWebSocketHandshakeThroughRequestLogging(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/ws-gateway.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub := newWSHub(sqliteAuthRepository{db: db})
	go hub.run()
	defer hub.shutdown()
	v1 := &v1Server{db: db, wsHub: hub}
	token := registerUser(t, v1.routes(), "ws-gateway@example.com")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", v1.wsHandler(hub))
	mux.Handle("/api/v1/", v1.routes())
	statuses := make(chan int, 1)
	server := httptest.NewServer(requestLogging(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		statuses <- w.(*statusRecorder).status
	})))
	defer server.Close()
	wsURL := wsTestURLAtPath(t, server, v1.routes(), "/ws", token)
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"X-Request-ID": {"ws-trace-1"}})
	if err != nil {
		t.Fatalf("dial through requestLogging failed: %v", err)
	}
	defer conn.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("X-Request-ID") != "ws-trace-1" {
		t.Fatalf("upgrade status=%d request_id=%q", resp.StatusCode, resp.Header.Get("X-Request-ID"))
	}
	if err := conn.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte("x"), wsReadLimit+1)); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = conn.ReadMessage()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != websocket.CloseMessageTooBig {
		t.Fatalf("read error=%v, want close code %d", err, websocket.CloseMessageTooBig)
	}
	select {
	case status := <-statuses:
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("recorded upgrade status=%d, want 101", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WebSocket handler did not return after closing the connection")
	}
}
