package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type notificationFixture struct {
	db            *sql.DB
	server        *v1Server
	handler       http.Handler
	projectID     int64
	ownerID       int64
	assigneeID    int64
	ownerToken    string
	assigneeToken string
}

func newNotificationFixture(t *testing.T, withHub bool) *notificationFixture {
	t.Helper()
	db, err := openDatabase(filepath.Join(t.TempDir(), "notifications.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	server := &v1Server{db: db}
	if withHub {
		server.wsHub = newWSHub(sqliteAuthRepository{db: db})
		go server.wsHub.run()
		t.Cleanup(server.wsHub.shutdown)
	}
	handler := server.routes()
	ownerToken := registerUser(t, handler, "notifications-owner@example.com")
	assigneeToken := registerUser(t, handler, "notifications-assignee@example.com")
	created := callAPI(handler, http.MethodPost, "/api/v1/projects", ownerToken, apiJSON(t, map[string]string{"name": "Notifications"}))
	if created.Code != http.StatusCreated {
		t.Fatalf("create project status=%d body=%s", created.Code, created.Body.String())
	}
	var project project
	decodeResponse(t, created, &project)
	added := callAPI(handler, http.MethodPost, "/api/v1/projects/"+strconv.FormatInt(project.ID, 10)+"/members", ownerToken, apiJSON(t, map[string]string{"email": "notifications-assignee@example.com", "role": "editor"}))
	if added.Code != http.StatusCreated {
		t.Fatalf("add assignee status=%d body=%s", added.Code, added.Body.String())
	}
	var ownerID, assigneeID int64
	if err := db.QueryRow("SELECT id FROM users WHERE email=?", "notifications-owner@example.com").Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT id FROM users WHERE email=?", "notifications-assignee@example.com").Scan(&assigneeID); err != nil {
		t.Fatal(err)
	}
	return &notificationFixture{db: db, server: server, handler: handler, projectID: project.ID, ownerID: ownerID, assigneeID: assigneeID, ownerToken: ownerToken, assigneeToken: assigneeToken}
}

func notificationsFor(t *testing.T, handler http.Handler, token string) notificationPage {
	t.Helper()
	response := callAPI(handler, http.MethodGet, "/api/v1/notifications", token, "")
	if response.Code != http.StatusOK {
		t.Fatalf("list notifications status=%d body=%s", response.Code, response.Body.String())
	}
	var page notificationPage
	decodeResponse(t, response, &page)
	return page
}

func TestAssignmentAndCommentNotificationsRespectRecipients(t *testing.T) {
	f := newNotificationFixture(t, false)
	taskResponse := callAPI(f.handler, http.MethodPost, "/api/v1/projects/"+strconv.FormatInt(f.projectID, 10)+"/tasks", f.ownerToken, apiJSON(t, map[string]any{"title": "Assigned task", "assignee_id": f.assigneeID}))
	if taskResponse.Code != http.StatusCreated {
		t.Fatalf("create task status=%d body=%s", taskResponse.Code, taskResponse.Body.String())
	}
	var task projectTask
	decodeResponse(t, taskResponse, &task)
	page := notificationsFor(t, f.handler, f.assigneeToken)
	if page.Total != 1 || page.Unread != 1 || page.Items[0].Type != "task_assigned" || page.Items[0].TaskID == nil || *page.Items[0].TaskID != task.ID {
		t.Fatalf("unexpected assignment notifications: %+v", page)
	}
	if ownerPage := notificationsFor(t, f.handler, f.ownerToken); ownerPage.Total != 0 {
		t.Fatalf("actor received assignment notice: %+v", ownerPage)
	}

	comments := "/api/v1/projects/" + strconv.FormatInt(f.projectID, 10) + "/tasks/" + strconv.FormatInt(task.ID, 10) + "/comments"
	comment := callAPI(f.handler, http.MethodPost, comments, f.ownerToken, apiJSON(t, map[string]string{"body": "Please review"}))
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment status=%d body=%s", comment.Code, comment.Body.String())
	}
	page = notificationsFor(t, f.handler, f.assigneeToken)
	if page.Total != 2 || page.Unread != 2 || page.Items[0].Type != "task_commented" {
		t.Fatalf("comment notification missing: %+v", page)
	}
	selfComment := callAPI(f.handler, http.MethodPost, comments, f.assigneeToken, apiJSON(t, map[string]string{"body": "I have seen this"}))
	if selfComment.Code != http.StatusCreated {
		t.Fatalf("assignee comment status=%d", selfComment.Code)
	}
	if page = notificationsFor(t, f.handler, f.assigneeToken); page.Total != 2 {
		t.Fatalf("commenter received a self-notification: %+v", page)
	}

	readPath := "/api/v1/notifications/" + strconv.FormatInt(page.Items[1].ID, 10)
	if response := callAPI(f.handler, http.MethodPatch, readPath, f.ownerToken, ""); response.Code != http.StatusNotFound {
		t.Fatalf("other user mark-read status=%d", response.Code)
	}
	if response := callAPI(f.handler, http.MethodPatch, readPath, f.assigneeToken, ""); response.Code != http.StatusNoContent {
		t.Fatalf("mark-read status=%d body=%s", response.Code, response.Body.String())
	}
	if page = notificationsFor(t, f.handler, f.assigneeToken); page.Unread != 1 {
		t.Fatalf("unread after mark-read=%d, want 1", page.Unread)
	}
	if response := callAPI(f.handler, http.MethodPost, "/api/v1/notifications/read-all", f.assigneeToken, ""); response.Code != http.StatusNoContent {
		t.Fatalf("mark-all-read status=%d", response.Code)
	}
	if page = notificationsFor(t, f.handler, f.assigneeToken); page.Unread != 0 {
		t.Fatalf("unread after mark-all=%d", page.Unread)
	}
	memberPath := "/api/v1/projects/" + strconv.FormatInt(f.projectID, 10) + "/members/" + strconv.FormatInt(f.assigneeID, 10)
	if response := callAPI(f.handler, http.MethodDelete, memberPath, f.ownerToken, ""); response.Code != http.StatusNoContent {
		t.Fatalf("remove assignee status=%d", response.Code)
	}
	if page = notificationsFor(t, f.handler, f.assigneeToken); page.Total != 0 {
		t.Fatalf("removed member retained project notifications: %+v", page)
	}
}

func TestDeadlineNotificationsAreUTCAndDeduplicated(t *testing.T) {
	f := newNotificationFixture(t, false)
	today := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		title, status string
		due           *string
	}{
		{title: "Tomorrow", status: "open", due: stringPointer("2026-11-30")},
		{title: "Yesterday", status: "in_progress", due: stringPointer("2026-11-28")},
		{title: "Today", status: "open", due: stringPointer("2026-11-29")},
		{title: "Done", status: "done", due: stringPointer("2026-11-28")},
		{title: "Unassigned", status: "open", due: stringPointer("2026-11-28")},
	}
	for _, item := range rows {
		var assignee any = f.assigneeID
		if item.title == "Unassigned" {
			assignee = nil
		}
		if _, err := f.db.Exec("INSERT INTO project_tasks(project_id,title,status,priority,assignee_id,due_date) VALUES(?,?,?,'normal',?,?)", f.projectID, item.title, item.status, assignee, item.due); err != nil {
			t.Fatal(err)
		}
	}
	repo := sqliteNotificationRepository{db: f.db}
	created, err := repo.GenerateDue(context.Background(), today)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 {
		t.Fatalf("created %d deadline notices, want 2: %+v", len(created), created)
	}
	got := map[string]int{}
	for _, item := range created {
		got[item.Type]++
	}
	if got["due_soon"] != 1 || got["overdue"] != 1 {
		t.Fatalf("unexpected deadline notice types: %+v", got)
	}
	again, err := repo.GenerateDue(context.Background(), today)
	if err != nil || len(again) != 0 {
		t.Fatalf("repeat scan created %+v, err=%v", again, err)
	}
	page, err := repo.List(context.Background(), f.assigneeID, 50, 0)
	if err != nil || page.Total != 2 || page.Unread != 2 {
		t.Fatalf("deadline inbox=%+v, err=%v", page, err)
	}
}

func TestNotificationWebSocketIsRecipientOnly(t *testing.T) {
	f := newNotificationFixture(t, true)
	server := httptest.NewServer(f.server.wsHandler(f.server.wsHub))
	defer server.Close()
	ownerConn, _, err := websocket.DefaultDialer.Dial(wsTestURL(t, server, f.handler, f.ownerToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerConn.Close()
	assigneeConn, _, err := websocket.DefaultDialer.Dial(wsTestURL(t, server, f.handler, f.assigneeToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer assigneeConn.Close()
	time.Sleep(50 * time.Millisecond)
	task := callAPI(f.handler, http.MethodPost, "/api/v1/projects/"+strconv.FormatInt(f.projectID, 10)+"/tasks", f.ownerToken, apiJSON(t, map[string]any{"title": "Private notice", "assignee_id": f.assigneeID}))
	if task.Code != http.StatusCreated {
		t.Fatalf("create task status=%d", task.Code)
	}
	for _, conn := range []*websocket.Conn{ownerConn, assigneeConn} {
		conn.SetReadDeadline(time.Now().Add(time.Second))
		var msg wsMessage
		if err := conn.ReadJSON(&msg); err != nil || msg.Type != "task_created" {
			t.Fatalf("first project event=(%+v,%v)", msg, err)
		}
	}
	assigneeConn.SetReadDeadline(time.Now().Add(time.Second))
	var notice wsMessage
	if err := assigneeConn.ReadJSON(&notice); err != nil || notice.Type != "notification_created" {
		t.Fatalf("assignee notice=(%+v,%v)", notice, err)
	}
	var delivered notification
	if err := json.Unmarshal(notice.Data, &delivered); err != nil || delivered.Type != "task_assigned" || delivered.UserID != 0 {
		t.Fatalf("notification payload=%+v, err=%v", delivered, err)
	}
	ownerConn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := ownerConn.ReadMessage(); err == nil {
		t.Fatal("notification leaked to project owner")
	}
}

func stringPointer(value string) *string { return &value }
