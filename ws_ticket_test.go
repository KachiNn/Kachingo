package main

import (
	"errors"
	"testing"
	"time"
)

func TestWSTicketIsSingleUseAndBoundToSession(t *testing.T) {
	store := newWSTicketStore()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ticket, expiresAt, err := store.Issue(7, "session-digest", now)
	if err != nil {
		t.Fatal(err)
	}
	if ticket == "" || !expiresAt.Equal(now.Add(wsTicketLifetime)) {
		t.Fatalf("ticket=%q expires=%s", ticket, expiresAt)
	}
	userID, sessionHash, ok := store.Consume(ticket, now.Add(time.Second))
	if !ok || userID != 7 || sessionHash != "session-digest" {
		t.Fatalf("consume=(%d,%q,%t)", userID, sessionHash, ok)
	}
	if _, _, ok := store.Consume(ticket, now.Add(2*time.Second)); ok {
		t.Fatal("ticket was reusable")
	}
}

func TestWSTicketStoreLimitsOutstandingTicketsPerSession(t *testing.T) {
	store := newWSTicketStore()
	now := time.Now().UTC()
	for i := 0; i < maxWSTicketsPerSession; i++ {
		if _, _, err := store.Issue(1, "same-session", now); err != nil {
			t.Fatalf("issue ticket %d: %v", i+1, err)
		}
	}
	if _, _, err := store.Issue(1, "same-session", now); !errors.Is(err, errWSTicketLimit) {
		t.Fatalf("limit error=%v, want %v", err, errWSTicketLimit)
	}
	if _, _, err := store.Issue(1, "other-session", now); err != nil {
		t.Fatalf("another session was incorrectly limited: %v", err)
	}
	if _, _, err := store.Issue(1, "same-session", now.Add(wsTicketLifetime)); err != nil {
		t.Fatalf("expired tickets were not reclaimed: %v", err)
	}
}

func TestWSTicketStoreCapsGlobalOutstandingTickets(t *testing.T) {
	store := newWSTicketStore()
	now := time.Now().UTC()
	for i := 0; i < maxOutstandingWSTickets; i++ {
		if _, _, err := store.Issue(int64(i), string(rune(i)), now); err != nil {
			t.Fatalf("issue ticket %d: %v", i+1, err)
		}
	}
	if _, _, err := store.Issue(maxOutstandingWSTickets+1, "last-session", now); !errors.Is(err, errWSTicketLimit) {
		t.Fatalf("global cap error=%v, want %v", err, errWSTicketLimit)
	}
}

func TestWSTicketExpires(t *testing.T) {
	store := newWSTicketStore()
	now := time.Now().UTC()
	ticket, _, err := store.Issue(3, "hash", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := store.Consume(ticket, now.Add(wsTicketLifetime)); ok {
		t.Fatal("expired ticket was accepted")
	}
}
