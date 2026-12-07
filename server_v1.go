package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const dummyBcryptHash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"

type v1Server struct {
	db            *sql.DB
	authRepo      authRepository
	authCookies   authCookieConfig
	auditLogger   *slog.Logger
	projects      projectRepository
	tasks         projectTaskRepository
	taskApp       taskApplication
	loginLimiter  *loginRateLimiter
	wsHub         *wsHub
	wsTickets     *wsTicketStore
	notifications notificationRepository
}

func (s *v1Server) routes() http.Handler {
	if s.authRepo == nil {
		s.authRepo = sqliteAuthRepository{db: s.db}
	}
	if s.projects == nil {
		s.projects = sqliteProjectRepository{db: s.db}
	}
	if s.tasks == nil {
		s.tasks = sqliteProjectTaskRepository{db: s.db}
	}
	if s.taskApp == nil {
		s.taskApp = taskService{reader: s.tasks, writer: s.tasks}
	}
	if s.wsTickets == nil {
		s.wsTickets = newWSTicketStore()
	}
	if s.notifications == nil {
		s.notifications = sqliteNotificationRepository{db: s.db}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/register", s.register)
	mux.HandleFunc("POST /api/v1/auth/login", loginRateLimitHandler(s.loginLimiter, s.login))
	mux.HandleFunc("POST /api/v1/auth/cookie-session", s.cookieSession)
	mux.HandleFunc("POST /api/v1/auth/logout", s.auth(s.logout))
	mux.HandleFunc("POST /api/v1/auth/ws-ticket", s.auth(s.issueWebSocketTicket))
	mux.HandleFunc("GET /api/v1/me", s.auth(s.me))
	mux.HandleFunc("GET /api/v1/notifications", s.auth(s.listNotifications))
	mux.HandleFunc("PATCH /api/v1/notifications/{notificationID}", s.auth(s.markNotificationRead))
	mux.HandleFunc("POST /api/v1/notifications/read-all", s.auth(s.markAllNotificationsRead))
	mux.HandleFunc("GET /api/v1/projects", s.auth(s.listProjects))
	mux.HandleFunc("POST /api/v1/projects", s.auth(s.createProject))
	mux.HandleFunc("PATCH /api/v1/projects/{projectID}", s.auth(s.updateProject))
	mux.HandleFunc("GET /api/v1/projects/{projectID}/members", s.auth(s.listMembers))
	mux.HandleFunc("POST /api/v1/projects/{projectID}/members", s.auth(s.addMember))
	mux.HandleFunc("PATCH /api/v1/projects/{projectID}/members/{userID}", s.auth(s.updateMemberRole))
	mux.HandleFunc("DELETE /api/v1/projects/{projectID}/members/{userID}", s.auth(s.removeMember))
	mux.HandleFunc("GET /api/v1/projects/{projectID}/board", s.auth(s.board))
	mux.HandleFunc("GET /api/v1/projects/{projectID}/tasks", s.auth(s.listTasks))
	mux.HandleFunc("POST /api/v1/projects/{projectID}/tasks", s.auth(s.createTask))
	mux.HandleFunc("GET /api/v1/projects/{projectID}/tasks/{taskID}", s.auth(s.getTask))
	mux.HandleFunc("GET /api/v1/projects/{projectID}/tasks/{taskID}/events", s.auth(s.listTaskEvents))
	mux.HandleFunc("GET /api/v1/projects/{projectID}/tasks/{taskID}/comments", s.auth(s.listTaskComments))
	mux.HandleFunc("POST /api/v1/projects/{projectID}/tasks/{taskID}/comments", s.auth(s.createTaskComment))
	mux.HandleFunc("PATCH /api/v1/projects/{projectID}/tasks/{taskID}", s.auth(s.updateTask))
	mux.HandleFunc("DELETE /api/v1/projects/{projectID}/tasks/{taskID}", s.auth(s.deleteTask))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (s *v1Server) auth(next func(http.ResponseWriter, *http.Request, identity)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		config := s.authCookies.normalized()
		var token string
		cookieSession := false
		if parts := strings.Fields(r.Header.Get("Authorization")); len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			token = parts[1]
		} else if token, cookieSession = cookieSessionToken(r, config); !cookieSession {
			writeJSON(w, 401, map[string]string{"error": "bearer token or session cookie required"})
			return
		}
		digest := tokenDigest(token)
		user, err := s.authRepo.UserForSession(r.Context(), digest, time.Now())
		if errors.Is(err, sql.ErrNoRows) {
			if cookieSession {
				clearAuthCookies(w, config)
			}
			writeJSON(w, 401, map[string]string{"error": "invalid or expired session"})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not validate session"})
			return
		}
		if cookieSession && !safeMethod(r.Method) {
			csrfHash, csrfErr := s.authRepo.SessionCSRFHash(r.Context(), digest)
			if csrfErr != nil && !errors.Is(csrfErr, sql.ErrNoRows) {
				writeJSON(w, 500, map[string]string{"error": "could not validate session"})
				return
			}
			if !validCSRFRequest(r, config, csrfHash) {
				s.audit(w, r, "csrf_check", "rejected", user.ID)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": errInvalidCookieCSRF.Error()})
				return
			}
		}
		r = withAuthSession(r, authSessionContext{digest: digest, cookie: cookieSession})
		next(w, r, user)
	}
}
func (s *v1Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	email, name, err := validateRegistration(in.Email, in.Name, in.Password)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	hash, err := hashPassword(in.Password)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not secure password"})
		return
	}
	user, err := s.authRepo.CreateUser(r.Context(), email, name, hash)
	if errors.Is(err, errEmailAlreadyRegistered) {
		writeJSON(w, 409, map[string]string{"error": "email is already registered"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 201, user)
}
func (s *v1Server) login(w http.ResponseWriter, r *http.Request) {
	client := clientAddress(r)
	settled := false
	defer func() {
		if s.loginLimiter != nil && !settled {
			s.loginLimiter.canceled(client)
		}
	}()
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	cookieMode := strings.EqualFold(strings.TrimSpace(r.Header.Get(cookieAuthHeaderName)), "cookie")
	if cookieMode && !sameOriginRequest(r, s.authCookies) {
		s.audit(w, r, "login", "origin_rejected", 0)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "same-origin request required"})
		return
	}
	user, hash, err := s.authRepo.AccountByEmail(r.Context(), strings.TrimSpace(strings.ToLower(in.Email)))
	if err != nil {
		hash = dummyBcryptHash
	}
	passwordErr := bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Password))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.audit(w, r, "login", "error", 0)
		writeJSON(w, 500, map[string]string{"error": "could not validate credentials"})
		return
	}
	if err != nil || passwordErr != nil {
		s.audit(w, r, "login", "invalid_credentials", 0)
		if s.loginLimiter != nil {
			s.loginLimiter.failed(client)
			settled = true
		}
		writeJSON(w, 401, map[string]string{"error": "invalid email or password"})
		return
	}
	token, digest, err := newSessionToken()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not create session"})
		return
	}
	expires := time.Now().UTC().Add(sessionLifetime)
	if cookieMode {
		csrfToken, csrfHash, err := newCSRFToken()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not create CSRF token"})
			return
		}
		if err := s.authRepo.CreateCookieSession(r.Context(), user.ID, digest, csrfHash, expires); err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not create session"})
			return
		}
		writeAuthCookies(w, s.authCookies, token, csrfToken, expires)
		if s.loginLimiter != nil {
			s.loginLimiter.succeeded(client)
			settled = true
		}
		s.audit(w, r, "login", "succeeded", user.ID, slog.String("auth_mode", "cookie"))
		writeJSON(w, 200, map[string]any{"auth_mode": "cookie", "expires_at": expires.Format(time.RFC3339Nano), "user": user})
		return
	}
	if err := s.authRepo.CreateSession(r.Context(), user.ID, digest, expires); err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not create session"})
		return
	}
	if s.loginLimiter != nil {
		s.loginLimiter.succeeded(client)
		settled = true
	}
	s.audit(w, r, "login", "succeeded", user.ID, slog.String("auth_mode", "bearer"))
	writeJSON(w, 200, map[string]any{"token": token, "token_type": "Bearer", "expires_at": expires.Format(time.RFC3339Nano), "user": user})
}

func (s *v1Server) cookieSession(w http.ResponseWriter, r *http.Request) {
	if !sameOriginRequest(r, s.authCookies) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "same-origin request required"})
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "bearer token required"})
		return
	}
	oldDigest := tokenDigest(parts[1])
	newToken, newDigest, err := newSessionToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create session"})
		return
	}
	csrfToken, csrfHash, err := newCSRFToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create CSRF token"})
		return
	}
	user, expiresAt, err := s.authRepo.RotateSessionToCookie(r.Context(), oldDigest, newDigest, csrfHash, time.Now())
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired session"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not migrate session"})
		return
	}
	s.audit(w, r, "session_rotate", "succeeded", user.ID)
	writeAuthCookies(w, s.authCookies, newToken, csrfToken, expiresAt)
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "expires_at": expiresAt.Format(time.RFC3339Nano)})
}

func (s *v1Server) issueWebSocketTicket(w http.ResponseWriter, r *http.Request, user identity) {
	session, ok := authSessionFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "session context missing"})
		return
	}
	ticket, expires, err := s.wsTickets.Issue(user.ID, session.digest, time.Now())
	if errors.Is(err, errWSTicketLimit) {
		writeJSON(w, 429, map[string]string{"error": "too many outstanding WebSocket tickets"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not create WebSocket ticket"})
		return
	}
	writeJSON(w, 200, map[string]any{"ticket": ticket, "expires_at": expires.UTC().Format(time.RFC3339Nano)})
}

func (s *v1Server) logout(w http.ResponseWriter, r *http.Request, user identity) {
	session, ok := authSessionFromRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "session context missing"})
		return
	}
	if err := s.authRepo.RevokeSession(r.Context(), session.digest); err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not revoke session"})
		return
	}
	s.audit(w, r, "logout", "succeeded", user.ID)
	if session.cookie {
		clearAuthCookies(w, s.authCookies)
	}
	w.WriteHeader(204)
}
func (s *v1Server) me(w http.ResponseWriter, _ *http.Request, user identity) { writeJSON(w, 200, user) }
func (s *v1Server) listProjects(w http.ResponseWriter, r *http.Request, user identity) {
	items, err := s.projects.ListForUser(r.Context(), user.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, items)
}
func (s *v1Server) createProject(w http.ResponseWriter, r *http.Request, user identity) {
	var in struct {
		Name string `json:"name"`
	}
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 120 {
		writeJSON(w, 400, map[string]string{"error": "project name must contain 1 to 120 bytes"})
		return
	}
	p, err := s.projects.Create(r.Context(), user.ID, in.Name)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 201, p)
}
func (s *v1Server) updateProject(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid project id"})
		return
	}
	role, err := s.role(r.Context(), projectID, user.ID)
	if err != nil || role != "owner" {
		writeJSON(w, 404, map[string]string{"error": "project not found"})
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 120 {
		writeJSON(w, 400, map[string]string{"error": "project name must contain 1 to 120 bytes"})
		return
	}
	project, err := s.projects.UpdateName(r.Context(), projectID, user.ID, in.Name)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "project not found"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, project)
}

func parseProjectID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("projectID"), 10, 64)
	return id, err == nil && id > 0
}
func (s *v1Server) role(ctx context.Context, projectID, userID int64) (string, error) {
	return s.projects.Role(ctx, projectID, userID)
}

func writeProjectWriteError(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errProjectWriteForbidden) {
		return false
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "project membership does not allow this write"})
	return true
}
func (s *v1Server) addMember(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := parseProjectID(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid project id"})
		return
	}
	role, err := s.role(r.Context(), pid, user.ID)
	if err != nil || role != "owner" {
		s.auditMembership(w, r, "member_add", "rejected", user.ID, pid, 0, "")
		writeJSON(w, 404, map[string]string{"error": "project not found"})
		return
	}
	var in struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.Email = strings.TrimSpace(strings.ToLower(in.Email))
	if in.Role != "editor" && in.Role != "viewer" {
		writeJSON(w, 400, map[string]string{"error": "role must be editor or viewer"})
		return
	}
	target, err := s.projects.UserByEmail(r.Context(), in.Email)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "user not found"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	if err := s.projects.AddMember(r.Context(), pid, user.ID, target.ID, in.Role); errors.Is(err, errMemberAlreadyAdded) {
		writeJSON(w, 409, map[string]string{"error": "user is already a project member"})
		return
	} else if writeProjectWriteError(w, err) {
		return
	} else if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.auditMembership(w, r, "member_add", "succeeded", user.ID, pid, target.ID, in.Role)
	writeJSON(w, 201, map[string]any{"user": target, "role": in.Role})
}
func (s *v1Server) listMembers(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := s.authorize(w, r, user, false)
	if !ok {
		return
	}
	items, err := s.projects.ListMembers(r.Context(), projectID, user.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, items)
}

func (s *v1Server) updateMemberRole(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid project id"})
		return
	}
	role, err := s.role(r.Context(), projectID, user.ID)
	if err != nil || role != "owner" {
		s.auditMembership(w, r, "member_role_update", "rejected", user.ID, projectID, 0, "")
		writeJSON(w, 404, map[string]string{"error": "project not found"})
		return
	}
	memberID, err := strconv.ParseInt(r.PathValue("userID"), 10, 64)
	if err != nil || memberID < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid user id"})
		return
	}
	var in struct {
		Role string `json:"role"`
	}
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	if in.Role != "editor" && in.Role != "viewer" {
		writeJSON(w, 400, map[string]string{"error": "role must be editor or viewer"})
		return
	}
	err = s.projects.UpdateMemberRole(r.Context(), projectID, user.ID, memberID, in.Role)
	if writeProjectWriteError(w, err) {
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "project member not found"})
		return
	}
	if errors.Is(err, errProjectOwnerProtected) {
		writeJSON(w, 409, map[string]string{"error": "project owner role cannot be changed"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.auditMembership(w, r, "member_role_update", "succeeded", user.ID, projectID, memberID, in.Role)
	w.WriteHeader(204)
}

func (s *v1Server) removeMember(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := parseProjectID(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid project id"})
		return
	}
	role, err := s.role(r.Context(), projectID, user.ID)
	if err != nil || role != "owner" {
		s.auditMembership(w, r, "member_remove", "rejected", user.ID, projectID, 0, "")
		writeJSON(w, 404, map[string]string{"error": "project not found"})
		return
	}
	memberID, err := strconv.ParseInt(r.PathValue("userID"), 10, 64)
	if err != nil || memberID < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid user id"})
		return
	}
	removed, err := s.projects.RemoveMember(r.Context(), projectID, user.ID, memberID)
	if writeProjectWriteError(w, err) {
		return
	}
	if errors.Is(err, errProjectOwnerProtected) {
		writeJSON(w, 409, map[string]string{"error": "project owner cannot be removed"})
		return
	}
	if errors.Is(err, sql.ErrNoRows) || !removed && err == nil {
		writeJSON(w, 404, map[string]string{"error": "project member not found"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	s.auditMembership(w, r, "member_remove", "succeeded", user.ID, projectID, memberID, "")
	w.WriteHeader(204)
}

func (s *v1Server) authorize(w http.ResponseWriter, r *http.Request, user identity, write bool) (int64, bool) {
	pid, ok := parseProjectID(r)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "invalid project id"})
		return 0, false
	}
	role, err := s.role(r.Context(), pid, user.ID)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "project not found"})
		return 0, false
	}
	if write && role == "viewer" {
		writeJSON(w, 403, map[string]string{"error": "viewer role is read-only"})
		return 0, false
	}
	return pid, true
}
func (s *v1Server) board(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := s.authorize(w, r, user, false)
	if !ok {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeJSON(w, 400, map[string]string{"error": "limit must be between 1 and 100"})
			return
		}
		limit = parsed
	}
	columns, err := s.taskApp.Board(r.Context(), pid, user.ID, limit)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, columns)
}

func (s *v1Server) listTasks(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := s.authorize(w, r, user, false)
	if !ok {
		return
	}
	limit, offset := 50, 0
	var err error
	if v := r.URL.Query().Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil || limit < 1 || limit > 100 {
			writeJSON(w, 400, map[string]string{"error": "limit must be between 1 and 100"})
			return
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		offset, err = strconv.Atoi(v)
		if err != nil || offset < 0 {
			writeJSON(w, 400, map[string]string{"error": "offset must not be negative"})
			return
		}
	}
	status := r.URL.Query().Get("status")
	if status != "" && !validStatus(status) {
		writeJSON(w, 400, map[string]string{"error": "invalid task status"})
		return
	}
	assigneeID := int64(0)
	if raw := r.URL.Query().Get("assignee_id"); raw != "" {
		assigneeID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || assigneeID < 1 {
			writeJSON(w, 400, map[string]string{"error": "invalid assignee_id"})
			return
		}
	}
	unassignedRaw := r.URL.Query().Get("unassigned")
	if unassignedRaw != "" && unassignedRaw != "true" && unassignedRaw != "false" {
		writeJSON(w, 400, map[string]string{"error": "unassigned must be true or false"})
		return
	}
	unassigned := unassignedRaw == "true"
	if assigneeID > 0 && unassigned {
		writeJSON(w, 400, map[string]string{"error": "assignee_id and unassigned cannot be combined"})
		return
	}
	overdueRaw := r.URL.Query().Get("overdue")
	if overdueRaw != "" && overdueRaw != "true" && overdueRaw != "false" {
		writeJSON(w, 400, map[string]string{"error": "overdue must be true or false"})
		return
	}
	overdue := overdueRaw == "true"
	page, err := s.taskApp.List(r.Context(), pid, user.ID, status, strings.TrimSpace(r.URL.Query().Get("q")), assigneeID, unassigned, overdue, limit, offset)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, page)
}
func (s *v1Server) createTask(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := s.authorize(w, r, user, true)
	if !ok {
		return
	}
	var in createTaskCommand
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	task, notice, err := s.taskApp.Create(r.Context(), pid, user.ID, in)
	if errors.Is(err, errTaskTitleInvalid) || errors.Is(err, errTaskPriorityInvalid) || errors.Is(err, errTaskAssigneeInvalid) || errors.Is(err, errTaskDueDateInvalid) {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if writeProjectWriteError(w, err) {
		return
	}
	if errors.Is(err, errAssigneeNotProjectMember) {
		writeJSON(w, 400, map[string]string{"error": "assignee must be a project member"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	if s.wsHub != nil {
		data, _ := json.Marshal(task)
		s.wsHub.Broadcast(wsMessage{Type: "task_created", ProjectID: pid, Data: data})
	}
	s.publishNotification(notice)
	writeJSON(w, 201, task)
}
func (s *v1Server) getTask(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := s.authorize(w, r, user, false)
	if !ok {
		return
	}
	taskID, ok := s.taskIDForRequest(w, r, projectID, user.ID)
	if !ok {
		return
	}
	task, err := s.taskApp.Get(r.Context(), projectID, taskID, user.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, task)
}

func (s *v1Server) updateTask(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := s.authorize(w, r, user, true)
	if !ok {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("taskID"), 10, 64)
	if err != nil || tid < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid task id"})
		return
	}
	var in updateTaskCommand
	if decodeJSON(w, r, &in) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	updated, notice, err := s.taskApp.Update(r.Context(), pid, tid, user.ID, in)
	if errors.Is(err, errTaskVersionRequired) {
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, errTaskPatchEmpty) || errors.Is(err, errTaskTitleInvalid) || errors.Is(err, errTaskPriorityInvalid) || errors.Is(err, errTaskAssigneeInvalid) || errors.Is(err, errTaskDueDateInvalid) || errors.Is(err, errTaskStatusInvalid) {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "task not found"})
		return
	}
	if writeProjectWriteError(w, err) {
		return
	}
	if errors.Is(err, errAssigneeNotProjectMember) {
		writeJSON(w, 400, map[string]string{"error": "assignee must be a project member"})
		return
	}
	if errors.Is(err, errTaskVersionConflict) {
		writeJSON(w, 409, map[string]string{"error": "task was changed by another request"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	if s.wsHub != nil {
		data, _ := json.Marshal(updated)
		s.wsHub.Broadcast(wsMessage{Type: "task_updated", ProjectID: updated.ProjectID, Data: data})
	}
	s.publishNotification(notice)
	writeJSON(w, 200, updated)
}
func (s *v1Server) taskIDForRequest(w http.ResponseWriter, r *http.Request, projectID, userID int64) (int64, bool) {
	taskID, err := strconv.ParseInt(r.PathValue("taskID"), 10, 64)
	if err != nil || taskID < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid task id"})
		return 0, false
	}
	if _, err := s.taskApp.Get(r.Context(), projectID, taskID, userID); errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "task not found"})
		return 0, false
	} else if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return 0, false
	}
	return taskID, true
}

func (s *v1Server) listTaskComments(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := s.authorize(w, r, user, false)
	if !ok {
		return
	}
	taskID, ok := s.taskIDForRequest(w, r, projectID, user.ID)
	if !ok {
		return
	}
	comments, err := s.taskApp.ListComments(r.Context(), projectID, taskID, user.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, comments)
}

func (s *v1Server) createTaskComment(w http.ResponseWriter, r *http.Request, user identity) {
	projectID, ok := s.authorize(w, r, user, true)
	if !ok {
		return
	}
	taskID, ok := s.taskIDForRequest(w, r, projectID, user.ID)
	if !ok {
		return
	}
	var input struct {
		Body string `json:"body"`
	}
	if decodeJSON(w, r, &input) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON body"})
		return
	}
	comment, notice, err := s.taskApp.CreateComment(r.Context(), projectID, taskID, user.ID, input.Body)
	if errors.Is(err, errTaskCommentInvalid) {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if writeProjectWriteError(w, err) {
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	if s.wsHub != nil {
		data, _ := json.Marshal(comment)
		s.wsHub.Broadcast(wsMessage{Type: "comment_created", ProjectID: projectID, Data: data})
	}
	s.publishNotification(notice)
	writeJSON(w, 201, comment)
}

func (s *v1Server) listTaskEvents(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := s.authorize(w, r, user, false)
	if !ok {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("taskID"), 10, 64)
	if err != nil || tid < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid task id"})
		return
	}
	if _, err := s.taskApp.Get(r.Context(), pid, tid, user.ID); errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "task not found"})
		return
	} else if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	events, err := s.taskApp.Events(r.Context(), pid, tid, user.ID)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	writeJSON(w, 200, events)
}

func (s *v1Server) deleteTask(w http.ResponseWriter, r *http.Request, user identity) {
	pid, ok := s.authorize(w, r, user, true)
	if !ok {
		return
	}
	tid, err := strconv.ParseInt(r.PathValue("taskID"), 10, 64)
	if err != nil || tid < 1 {
		writeJSON(w, 400, map[string]string{"error": "invalid task id"})
		return
	}
	deleted, err := s.taskApp.Delete(r.Context(), pid, tid, user.ID)
	if writeProjectWriteError(w, err) {
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "database error"})
		return
	}
	if !deleted {
		writeJSON(w, 404, map[string]string{"error": "task not found"})
		return
	}
	if s.wsHub != nil {
		data, _ := json.Marshal(struct {
			ID int64 `json:"id"`
		}{ID: tid})
		s.wsHub.Broadcast(wsMessage{Type: "task_deleted", ProjectID: pid, Data: data})
	}
	w.WriteHeader(204)
}
