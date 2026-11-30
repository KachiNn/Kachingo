package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

const wsTicketLifetime = 30 * time.Second
const (
	maxWSTicketsPerSession  = 8
	maxOutstandingWSTickets = 4096
)

var errWSTicketLimit = errors.New("too many outstanding WebSocket tickets")

type wsTicket struct {
	userID      int64
	sessionHash string
	expiresAt   time.Time
}

type wsTicketStore struct {
	mu      sync.Mutex
	tickets map[[32]byte]wsTicket
}

func newWSTicketStore() *wsTicketStore {
	return &wsTicketStore{tickets: make(map[[32]byte]wsTicket)}
}

func (store *wsTicketStore) Issue(userID int64, sessionHash string, now time.Time) (string, time.Time, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", time.Time{}, err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw[:])
	expiresAt := now.Add(wsTicketLifetime)
	key := sha256.Sum256([]byte(ticket))
	store.mu.Lock()
	defer store.mu.Unlock()
	activeForSession := 0
	for key, existing := range store.tickets {
		if !now.Before(existing.expiresAt) {
			delete(store.tickets, key)
			continue
		}
		if existing.sessionHash == sessionHash {
			activeForSession++
		}
	}
	if activeForSession >= maxWSTicketsPerSession || len(store.tickets) >= maxOutstandingWSTickets {
		return "", time.Time{}, errWSTicketLimit
	}
	store.tickets[key] = wsTicket{userID: userID, sessionHash: sessionHash, expiresAt: expiresAt}
	return ticket, expiresAt, nil
}

func (store *wsTicketStore) Consume(ticket string, now time.Time) (int64, string, bool) {
	key := sha256.Sum256([]byte(ticket))
	store.mu.Lock()
	defer store.mu.Unlock()
	entry, ok := store.tickets[key]
	if ok {
		delete(store.tickets, key)
	}
	if !ok || !now.Before(entry.expiresAt) {
		return 0, "", false
	}
	return entry.userID, entry.sessionHash, true
}
