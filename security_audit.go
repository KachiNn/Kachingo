package main

import (
	"log/slog"
	"net/http"
)

func (s *v1Server) audit(w http.ResponseWriter, r *http.Request, action, outcome string, actorID int64, details ...slog.Attr) {
	logger := s.auditLogger
	if logger == nil {
		logger = slog.Default()
	}
	attrs := []slog.Attr{slog.String("action", action), slog.String("outcome", outcome)}
	if id := w.Header().Get("X-Request-ID"); validRequestID(id) {
		attrs = append(attrs, slog.String("request_id", id))
	}
	if actorID > 0 {
		attrs = append(attrs, slog.Int64("actor_id", actorID))
	}
	logger.LogAttrs(r.Context(), slog.LevelInfo, "security_audit", append(attrs, details...)...)
}

func (s *v1Server) auditMembership(w http.ResponseWriter, r *http.Request, action, outcome string, actorID, projectID, memberID int64, role string) {
	attrs := []slog.Attr{slog.Int64("project_id", projectID)}
	if memberID > 0 {
		attrs = append(attrs, slog.Int64("member_id", memberID))
	}
	if role != "" {
		attrs = append(attrs, slog.String("role", role))
	}
	s.audit(w, r, action, outcome, actorID, attrs...)
}
