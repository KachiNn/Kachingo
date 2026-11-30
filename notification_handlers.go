package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"
)

func (s *v1Server) listNotifications(w http.ResponseWriter, r *http.Request, user identity) {
	values := r.URL.Query()
	parse := func(key string, defaultValue, min, max int) (int, error) {
		raw, ok := values[key]
		if !ok {
			return defaultValue, nil
		}
		if len(raw) != 1 {
			return 0, errors.New("query parameter must appear once")
		}
		value, err := strconv.Atoi(raw[0])
		if err != nil || value < min || (max > 0 && value > max) {
			return 0, errors.New("query parameter out of range")
		}
		return value, nil
	}
	limit, err := parse("limit", 50, 1, 100)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "limit must be between 1 and 100"})
		return
	}
	offset, err := parse("offset", 0, 0, 0)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "offset must not be negative"})
		return
	}
	page, err := s.notifications.List(r.Context(), user.ID, limit, offset)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, page)
}

func (s *v1Server) markNotificationRead(w http.ResponseWriter, r *http.Request, user identity) {
	id, err := strconv.ParseInt(r.PathValue("notificationID"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid notification id"})
		return
	}
	if err := s.notifications.MarkRead(r.Context(), user.ID, id); errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "notification not found"})
		return
	} else if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	w.WriteHeader(204)
}

func (s *v1Server) markAllNotificationsRead(w http.ResponseWriter, r *http.Request, user identity) {
	if err := s.notifications.MarkAllRead(r.Context(), user.ID); err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	w.WriteHeader(204)
}

func (s *v1Server) publishNotification(item *notification) {
	if item == nil || s.wsHub == nil {
		return
	}
	broadcastNotification(s.wsHub, *item)
}

func broadcastNotification(hub *wsHub, item notification) {
	if hub == nil {
		return
	}
	data, _ := json.Marshal(item)
	hub.NotifyUser(item.UserID, wsMessage{Type: "notification_created", ProjectID: item.ProjectID, Data: data})
}

func runDeadlineNotificationWorker(ctx context.Context, repo notificationRepository, hub *wsHub) {
	generate := func() {
		items, err := repo.GenerateDue(ctx, time.Now().UTC())
		if err != nil {
			log.Printf("deadline notification scan failed: %v", err)
			return
		}
		for _, item := range items {
			broadcastNotification(hub, item)
		}
	}
	generate()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			generate()
		}
	}
}
