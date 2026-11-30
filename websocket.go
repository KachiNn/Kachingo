package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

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
	writeMu   sync.Mutex
}

type wsHub struct {
	connections map[*wsConnection]bool
	broadcast   chan wsMessage
	register    chan *wsConnection
	unregister  chan *wsConnection
	mu          sync.RWMutex
	db          authRepository
}

func newWSHub(db authRepository) *wsHub {
	return &wsHub{
		connections: make(map[*wsConnection]bool),
		broadcast:   make(chan wsMessage, 256),
		register:    make(chan *wsConnection),
		unregister:  make(chan *wsConnection),
		db:          db,
	}
}

func (h *wsHub) run() {
	for {
		select {
		case conn := <-h.register:
			h.mu.Lock()
			h.connections[conn] = true
			h.mu.Unlock()
		case conn := <-h.unregister:
			h.mu.Lock()
			if h.connections[conn] {
				delete(h.connections, conn)
				close(conn.send)
			}
			h.mu.Unlock()
		case msg := <-h.broadcast:
			h.mu.RLock()
			for conn := range h.connections {
				if msg.RecipientID != 0 && conn.userID != msg.RecipientID {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				user, authErr := h.db.UserForSession(ctx, conn.tokenHash, time.Now())
				_, roleErr := conn.projects.Role(ctx, msg.ProjectID, conn.userID)
				cancel()
				if msg.ProjectID != 0 && authErr == nil && user.ID == conn.userID && roleErr == nil {
					select {
					case conn.send <- msg:
					default:
						go func(c *wsConnection) {
							h.unregister <- c
						}(conn)
					}
				}
			}
			h.mu.RUnlock()
		}
	}
}

func (h *wsHub) NotifyUser(userID int64, msg wsMessage) {
	msg.RecipientID = userID
	h.Broadcast(msg)
}

func (h *wsHub) Broadcast(msg wsMessage) {
	select {
	case h.broadcast <- msg:
	default:
		log.Printf("broadcast channel full, dropping message type=%s project=%d", msg.Type, msg.ProjectID)
	}
}

func (c *wsConnection) readPump() {
	defer func() {
		c.hub.unregister <- c
		c.conn.Close()
	}()
	c.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})
	for {
		_, _, err := c.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("ws read error user=%d: %v", c.userID, err)
			}
			break
		}
	}
}

func (c *wsConnection) writePump() {
	ticker := time.NewTicker(30 * time.Second)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()
	for {
		select {
		case msg, ok := <-c.send:
			c.writeMu.Lock()
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if !ok {
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				c.writeMu.Unlock()
				return
			}
			if err := c.conn.WriteJSON(msg); err != nil {
				c.writeMu.Unlock()
				return
			}
			c.writeMu.Unlock()
		case <-ticker.C:
			c.writeMu.Lock()
			c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.writeMu.Unlock()
				return
			}
			c.writeMu.Unlock()
		}
	}
}

func (s *v1Server) wsHandler(hub *wsHub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		conn, err := upgrader.Upgrade(w, r, nil)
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
		hub.register <- wsConn
		go wsConn.writePump()
		wsConn.readPump()
	}
}
