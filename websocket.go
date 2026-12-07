package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

const wsReadLimit = 4 * 1024

var upgrader = websocket.Upgrader{}

type wsMessage struct {
	Type        string          `json:"type"`
	ProjectID   int64           `json:"project_id,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
	RecipientID int64           `json:"-"`
}

type wsConnection struct {
	conn      *websocket.Conn
	userID    int64
	projects  projectRepository
	tokenHash string
	send      chan wsMessage
	hub       *wsHub
}

type wsHub struct {
	broadcast  chan wsMessage
	register   chan *wsConnection
	unregister chan *wsConnection
	db         authRepository
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
}

func newWSHub(db authRepository) *wsHub {
	ctx, cancel := context.WithCancel(context.Background())
	return &wsHub{
		broadcast:  make(chan wsMessage, 256),
		register:   make(chan *wsConnection),
		unregister: make(chan *wsConnection),
		db:         db,
		ctx:        ctx,
		cancel:     cancel,
		done:       make(chan struct{}),
	}
}

func (h *wsHub) run() {
	connections := make(map[*wsConnection]struct{})
	remove := func(conn *wsConnection) {
		if _, ok := connections[conn]; ok {
			delete(connections, conn)
			close(conn.send)
			conn.conn.Close()
		}
	}
	defer func() {
		for conn := range connections {
			remove(conn)
		}
		close(h.done)
	}()

	for h.ctx.Err() == nil {
		select {
		case <-h.ctx.Done():
			return
		case conn := <-h.register:
			connections[conn] = struct{}{}
		case conn := <-h.unregister:
			remove(conn)
		case msg := <-h.broadcast:
			for conn := range connections {
				if h.ctx.Err() != nil {
					return
				}
				if msg.ProjectID == 0 || (msg.RecipientID != 0 && conn.userID != msg.RecipientID) {
					continue
				}
				ctx, cancel := context.WithTimeout(h.ctx, 2*time.Second)
				user, authErr := h.db.UserForSession(ctx, conn.tokenHash, time.Now())
				_, roleErr := conn.projects.Role(ctx, msg.ProjectID, conn.userID)
				cancel()
				if authErr == nil && user.ID == conn.userID && roleErr == nil {
					select {
					case conn.send <- msg:
					default:
						remove(conn)
					}
				}
			}
		}
	}
}

func (h *wsHub) shutdown() {
	h.cancel()
	<-h.done
}

func (h *wsHub) NotifyUser(userID int64, msg wsMessage) {
	msg.RecipientID = userID
	h.Broadcast(msg)
}

func (h *wsHub) Broadcast(msg wsMessage) {
	if h.ctx.Err() != nil {
		return
	}
	select {
	case h.broadcast <- msg:
	default:
		log.Printf("broadcast channel full, dropping message type=%s project=%d", msg.Type, msg.ProjectID)
	}
}

func (c *wsConnection) readPump() {
	defer func() {
		c.conn.Close()
		select {
		case c.hub.unregister <- c:
		case <-c.hub.ctx.Done():
		}
	}()
	c.conn.SetReadLimit(wsReadLimit)
	c.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})
	for {
		_, reader, err := c.conn.NextReader()
		if err == nil {
			_, err = io.Copy(io.Discard, reader)
		}
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("ws read error user=%d: %q", c.userID, err.Error())
			}
			break
		}
	}
}

func (c *wsConnection) writePump() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	defer c.conn.Close()
	for {
		select {
		case <-c.hub.ctx.Done():
			return
		case msg, ok := <-c.send:
			if !ok {
				return
			}
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteJSON(msg); err != nil {
				return
			}
		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (s *v1Server) wsHandler(hub *wsHub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hub.ctx.Err() != nil {
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}
		ticket := r.URL.Query().Get("ticket")
		if ticket == "" || s.wsTickets == nil {
			http.Error(w, "ticket required", http.StatusUnauthorized)
			return
		}
		ticketUserID, sessionHash, ok := s.wsTickets.Consume(ticket, time.Now())
		if !ok {
			http.Error(w, "invalid or expired ticket", http.StatusUnauthorized)
			return
		}
		user, err := s.authRepo.UserForSession(r.Context(), sessionHash, time.Now())
		if err != nil || user.ID != ticketUserID {
			http.Error(w, "invalid or expired session", http.StatusUnauthorized)
			return
		}
		requestUpgrader := upgrader
		if s.authCookies.publicOrigin != "" {
			requestUpgrader.CheckOrigin = func(r *http.Request) bool {
				return r.Header.Get("Origin") == "" || sameOriginRequest(r, s.authCookies)
			}
		}
		conn, err := requestUpgrader.Upgrade(w, r, w.Header())
		if err != nil {
			log.Printf("ws upgrade failed user=%d: %v", user.ID, err)
			return
		}
		wsConn := &wsConnection{
			conn:      conn,
			userID:    user.ID,
			projects:  s.projects,
			tokenHash: sessionHash,
			send:      make(chan wsMessage, 256),
			hub:       hub,
		}
		select {
		case hub.register <- wsConn:
			go wsConn.writePump()
			wsConn.readPump()
		case <-hub.ctx.Done():
			conn.Close()
		}
	}
}
