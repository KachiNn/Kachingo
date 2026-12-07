package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"
)

func TestDatabaseMigrationsAreIdempotent(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/migration.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateDatabase(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	migrations, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if count != len(migrations) {
		t.Fatalf("applied migrations=%d, want %d", count, len(migrations))
	}
	rows, err := db.Query("PRAGMA table_info(project_tasks)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	foundVersion, foundAssignee, foundDueDate := false, false, false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			t.Fatal(err)
		}
		switch name {
		case "version":
			foundVersion = true
		case "assignee_id":
			foundAssignee = true
		case "due_date":
			foundDueDate = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !foundVersion || !foundAssignee || !foundDueDate {
		t.Fatalf("task migrations missing fields: version=%t assignee=%t due_date=%t", foundVersion, foundAssignee, foundDueDate)
	}
	var boardIndex string
	if err := db.QueryRow("SELECT name FROM sqlite_master WHERE type='index' AND name='project_tasks_board_order_idx'").Scan(&boardIndex); err != nil || boardIndex != "project_tasks_board_order_idx" {
		t.Fatalf("task board ordering index missing: name=%q err=%v", boardIndex, err)
	}
	var eventTable string
	if err := db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='task_events'").Scan(&eventTable); err != nil || eventTable != "task_events" {
		t.Fatalf("task event migration missing: table=%q err=%v", eventTable, err)
	}
	var commentTable string
	if err := db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='task_comments'").Scan(&commentTable); err != nil || commentTable != "task_comments" {
		t.Fatalf("task comment migration missing: table=%q err=%v", commentTable, err)
	}
}

func TestUserForSessionUsesChronologicalExpirationComparison(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	user, err := (sqliteAuthRepository{db: db}).CreateUser(ctx, "session-expiry@example.com", "Expiry Test", "hash")
	if err != nil {
		t.Fatal(err)
	}
	repo := sqliteAuthRepository{db: db}
	cases := []struct {
		expires string
		now     time.Time
		valid   bool
	}{
		{expires: "2030-01-01T12:00:00Z", now: time.Date(2030, 1, 1, 12, 0, 0, 100_000_000, time.UTC)},
		{expires: "2030-01-01T12:00:00.1Z", now: time.Date(2030, 1, 1, 12, 0, 0, 110_000_000, time.UTC)},
		{expires: "2030-01-01T12:00:00.11Z", now: time.Date(2030, 1, 1, 12, 0, 0, 100_000_000, time.UTC), valid: true},
		{expires: "2030-01-01T12:00:00.11Z", now: time.Date(2030, 1, 1, 12, 0, 0, 110_000_000, time.UTC)},
	}
	for i, tc := range cases {
		digest := fmt.Sprintf("expiry-case-%d", i)
		if err := repo.CreateSession(ctx, user.ID, digest, mustParseTime(t, tc.expires)); err != nil {
			t.Fatal(err)
		}
		_, err := repo.UserForSession(ctx, digest, tc.now)
		if tc.valid && err != nil {
			t.Errorf("case %d unexpectedly rejected active session: %v", i, err)
		} else if !tc.valid && !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("case %d error=%v, want expired session", i, err)
		}
	}
}

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestTaskRepositoryRejectsWriterAfterMembershipRemoval(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/authorization.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	auth := sqliteAuthRepository{db: db}
	owner, err := auth.CreateUser(ctx, "auth-owner@example.com", "Owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	editor, err := auth.CreateUser(ctx, "auth-editor@example.com", "Editor", "hash")
	if err != nil {
		t.Fatal(err)
	}
	projects := sqliteProjectRepository{db: db}
	project, err := projects.Create(ctx, owner.ID, "Authorization")
	if err != nil {
		t.Fatal(err)
	}
	if err := projects.AddMember(ctx, project.ID, owner.ID, editor.ID, "editor"); err != nil {
		t.Fatal(err)
	}
	tasks := sqliteProjectTaskRepository{db: db}
	task, _, err := tasks.Create(ctx, project.ID, editor.ID, "before revoke", "", "normal", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projects.RemoveMember(ctx, project.ID, owner.ID, editor.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tasks.Create(ctx, project.ID, editor.ID, "after revoke", "", "normal", nil, nil); !errors.Is(err, errProjectWriteForbidden) {
		t.Fatalf("create after revoke error=%v, want forbidden", err)
	}
	task.Title = "unauthorized"
	if _, _, err := tasks.Update(ctx, task, task.Version, editor.ID); !errors.Is(err, errProjectWriteForbidden) {
		t.Fatalf("update after revoke error=%v, want forbidden", err)
	}
	if _, _, err := tasks.CreateComment(ctx, project.ID, task.ID, editor.ID, "unauthorized"); !errors.Is(err, errProjectWriteForbidden) {
		t.Fatalf("comment after revoke error=%v, want forbidden", err)
	}
	if _, err := tasks.Delete(ctx, project.ID, task.ID, editor.ID); !errors.Is(err, errProjectWriteForbidden) {
		t.Fatalf("delete after revoke error=%v, want forbidden", err)
	}
}
func TestBoardQueryUsesOrderingIndex(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/board-plan.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("EXPLAIN QUERY PLAN SELECT id,project_id,title,description,status,priority,created_at,updated_at,version,assignee_id,due_date FROM project_tasks WHERE project_id=? AND status=? AND EXISTS (SELECT 1 FROM project_members WHERE project_id=? AND user_id=?) ORDER BY due_date IS NULL,due_date,id LIMIT ?", 1, "open", 1, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(details, "\n")
	if !strings.Contains(plan, "project_tasks_board_order_idx") {
		t.Fatalf("board plan does not use ordering index: %s", plan)
	}
	if strings.Contains(plan, "USE TEMP B-TREE FOR ORDER BY") {
		t.Fatalf("board plan still sorts into temporary b-tree: %s", plan)
	}
}

func TestStaleTaskUpdateReturnsConflictBeforeAssigneeValidation(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/version-and-assignment.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	auth := sqliteAuthRepository{db: db}
	owner, err := auth.CreateUser(ctx, "version-owner@example.com", "Owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	member, err := auth.CreateUser(ctx, "version-member@example.com", "Member", "hash")
	if err != nil {
		t.Fatal(err)
	}
	projects := sqliteProjectRepository{db: db}
	project, err := projects.Create(ctx, owner.ID, "Version and assignment")
	if err != nil {
		t.Fatal(err)
	}
	if err := projects.AddMember(ctx, project.ID, owner.ID, member.ID, "editor"); err != nil {
		t.Fatal(err)
	}
	tasks := sqliteProjectTaskRepository{db: db}
	task, _, err := tasks.Create(ctx, project.ID, owner.ID, "Assigned task", "", "normal", &member.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projects.RemoveMember(ctx, project.ID, owner.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tasks.Update(ctx, task, task.Version, owner.ID); !errors.Is(err, errTaskVersionConflict) {
		t.Fatalf("stale update error=%v, want version conflict", err)
	}
}
