package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestTaskServiceValidatesCommandsBeforeRepositoryAccess(t *testing.T) {
	service := taskService{}
	ctx := context.Background()
	if _, _, err := service.Create(ctx, 1, 1, createTaskCommand{Title: "  ", Priority: "normal"}); !errors.Is(err, errTaskTitleInvalid) {
		t.Fatalf("empty create title error=%v, want title validation", err)
	}
	if _, _, err := service.Create(ctx, 1, 1, createTaskCommand{Title: "valid", Priority: "urgent"}); !errors.Is(err, errTaskPriorityInvalid) {
		t.Fatalf("invalid priority error=%v, want priority validation", err)
	}
	if _, _, err := service.Update(ctx, 1, 1, 1, updateTaskCommand{}); !errors.Is(err, errTaskVersionRequired) {
		t.Fatalf("missing version error=%v, want version validation", err)
	}
	version := int64(1)
	if _, _, err := service.Update(ctx, 1, 1, 1, updateTaskCommand{Version: &version}); !errors.Is(err, errTaskPatchEmpty) {
		t.Fatalf("empty patch error=%v, want empty patch validation", err)
	}
	if _, _, err := service.CreateComment(ctx, 1, 1, 1, "  "); !errors.Is(err, errTaskCommentInvalid) {
		t.Fatalf("empty comment error=%v, want comment validation", err)
	}
}

func TestTaskReadsRejectRemovedMember(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/revoked-read.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	auth := sqliteAuthRepository{db: db}
	owner, err := auth.CreateUser(ctx, "read-owner@example.com", "Owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	member, err := auth.CreateUser(ctx, "read-member@example.com", "Member", "hash")
	if err != nil {
		t.Fatal(err)
	}
	projects := sqliteProjectRepository{db: db}
	project, err := projects.Create(ctx, owner.ID, "Read authorization")
	if err != nil {
		t.Fatal(err)
	}
	if err := projects.AddMember(ctx, project.ID, owner.ID, member.ID, "viewer"); err != nil {
		t.Fatal(err)
	}
	tasks := sqliteProjectTaskRepository{db: db}
	task, _, err := tasks.Create(ctx, project.ID, owner.ID, "private after revoke", "", "normal", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := tasks.CreateComment(ctx, project.ID, task.ID, owner.ID, "owner comment"); err != nil {
		t.Fatal(err)
	}
	if _, err := projects.RemoveMember(ctx, project.ID, owner.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Get(ctx, project.ID, task.ID, member.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Get removed member error=%v, want no row", err)
	}
	page, err := tasks.List(ctx, project.ID, member.ID, "", "", 0, false, false, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("removed member task page=%+v, want empty", page)
	}
	columns, err := tasks.Board(ctx, project.ID, member.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) != 3 || columns[0].Total != 0 || len(columns[0].Items) != 0 {
		t.Fatalf("removed member board=%+v, want empty columns", columns)
	}
	comments, err := tasks.ListComments(ctx, project.ID, task.ID, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 0 {
		t.Fatalf("removed member comments=%+v, want empty", comments)
	}
	events, err := tasks.Events(ctx, project.ID, task.ID, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("removed member events=%+v, want empty", events)
	}
}

type blockingTaskRepository struct {
	projectTaskRepository
	entered chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (repo *blockingTaskRepository) Get(ctx context.Context, projectID, taskID, userID int64) (projectTask, error) {
	return repo.projectTaskRepository.Get(ctx, projectID, taskID, userID)
}

func (repo *blockingTaskRepository) Update(ctx context.Context, task projectTask, expectedVersion, actorID int64) (projectTask, *notification, error) {
	repo.once.Do(func() {
		close(repo.entered)
		<-repo.resume
	})
	return repo.projectTaskRepository.Update(ctx, task, expectedVersion, actorID)
}

func TestTaskUpdateRejectsMembershipRevokedAfterInitialAuthorization(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/authorization-race.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	auth := sqliteAuthRepository{db: db}
	owner, err := auth.CreateUser(ctx, "race-owner@example.com", "Owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	editor, err := auth.CreateUser(ctx, "race-editor@example.com", "Editor", "hash")
	if err != nil {
		t.Fatal(err)
	}
	editorToken := "race-editor-token"
	if err := auth.CreateSession(ctx, editor.ID, tokenDigest(editorToken), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	projects := sqliteProjectRepository{db: db}
	project, err := projects.Create(ctx, owner.ID, "Authorization race")
	if err != nil {
		t.Fatal(err)
	}
	if err := projects.AddMember(ctx, project.ID, owner.ID, editor.ID, "editor"); err != nil {
		t.Fatal(err)
	}
	baseTasks := sqliteProjectTaskRepository{db: db}
	task, _, err := baseTasks.Create(ctx, project.ID, editor.ID, "before revoke", "", "normal", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	blockingTasks := &blockingTaskRepository{projectTaskRepository: baseTasks, entered: make(chan struct{}), resume: make(chan struct{})}
	server := &v1Server{db: db, authRepo: auth, projects: projects, tasks: blockingTasks, taskApp: taskService{reader: blockingTasks, writer: blockingTasks}}
	handler := server.routes()
	path := "/api/v1/projects/" + strconv.FormatInt(project.ID, 10) + "/tasks/" + strconv.FormatInt(task.ID, 10)
	responseChannel := make(chan *httptest.ResponseRecorder, 1)
	body := apiJSON(t, map[string]any{"title": "after revoke", "version": task.Version})
	go func() { responseChannel <- callAPI(handler, http.MethodPatch, path, editorToken, body) }()
	select {
	case <-blockingTasks.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("task request did not reach repository update")
	}
	if _, err := projects.RemoveMember(ctx, project.ID, owner.ID, editor.ID); err != nil {
		t.Fatal(err)
	}
	close(blockingTasks.resume)
	response := <-responseChannel
	if response.Code != http.StatusForbidden {
		t.Fatalf("revoked update status=%d body=%s, want %d", response.Code, response.Body.String(), http.StatusForbidden)
	}
	stored, err := baseTasks.Get(ctx, project.ID, task.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Title != "before revoke" || stored.Version != task.Version {
		t.Fatalf("revoked update changed task: %+v", stored)
	}
}

func TestConcurrentTaskUpdatesAllowExactlyOneVersionWinner(t *testing.T) {
	db, err := openDatabase(t.TempDir() + "/task-version-race.db")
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
	project, err := (sqliteProjectRepository{db: db}).Create(ctx, owner.ID, "Version race")
	if err != nil {
		t.Fatal(err)
	}
	repo := sqliteProjectTaskRepository{db: db}
	task, _, err := repo.Create(ctx, project.ID, owner.ID, "initial", "", "normal", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, title := range []string{"first writer", "second writer"} {
		title := title
		go func() {
			<-start
			updated := task
			updated.Title = title
			_, _, err := repo.Update(ctx, updated, task.Version, owner.ID)
			results <- err
		}()
	}
	close(start)
	var succeeded, conflicted int
	for i := 0; i < 2; i++ {
		err := <-results
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, errTaskVersionConflict):
			conflicted++
		default:
			t.Fatalf("concurrent update error=%v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("concurrent outcomes: succeeded=%d conflicted=%d, want one each", succeeded, conflicted)
	}
	stored, err := repo.Get(ctx, project.ID, task.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Version != task.Version+1 || stored.Title == task.Title {
		t.Fatalf("unexpected stored task after competing updates: %+v", stored)
	}
	events, err := repo.Events(ctx, project.ID, task.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].EventType != "created" {
		t.Fatalf("unexpected task events after title-only race: %+v", events)
	}
}
