package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errTaskTitleInvalid    = errors.New("title must contain 1 to 200 bytes")
	errTaskPriorityInvalid = errors.New("invalid priority")
	errTaskAssigneeInvalid = errors.New("invalid assignee_id")
	errTaskDueDateInvalid  = errors.New("due_date must use YYYY-MM-DD")
	errTaskStatusInvalid   = errors.New("invalid status")
	errTaskVersionRequired = errors.New("current task version is required")
	errTaskPatchEmpty      = errors.New("invalid JSON body or no fields")
	errTaskCommentInvalid  = errors.New("comment must contain 1 to 5000 characters")
)

type patchField[T any] struct {
	Present bool
	Value   *T
}

func (field *patchField[T]) UnmarshalJSON(data []byte) error {
	field.Present = true
	if string(data) == "null" {
		field.Value = nil
		return nil
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	field.Value = &value
	return nil
}

type createTaskCommand struct {
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Priority    string  `json:"priority"`
	AssigneeID  *int64  `json:"assignee_id"`
	DueDate     *string `json:"due_date"`
}

type updateTaskCommand struct {
	Title       *string            `json:"title"`
	Description *string            `json:"description"`
	Status      *string            `json:"status"`
	Priority    *string            `json:"priority"`
	AssigneeID  patchField[int64]  `json:"assignee_id"`
	DueDate     patchField[string] `json:"due_date"`
	Version     *int64             `json:"version"`
}

type taskApplication interface {
	List(context.Context, int64, int64, string, string, int64, bool, bool, int, int) (projectTaskPage, error)
	Board(context.Context, int64, int64, int) ([]boardColumn, error)
	Get(context.Context, int64, int64, int64) (projectTask, error)
	Events(context.Context, int64, int64, int64) ([]taskEvent, error)
	ListComments(context.Context, int64, int64, int64) ([]taskComment, error)
	Create(context.Context, int64, int64, createTaskCommand) (projectTask, *notification, error)
	Update(context.Context, int64, int64, int64, updateTaskCommand) (projectTask, *notification, error)
	CreateComment(context.Context, int64, int64, int64, string) (taskComment, *notification, error)
	Delete(context.Context, int64, int64, int64) (bool, error)
}

type taskService struct {
	reader projectTaskReader
	writer projectTaskWriter
}

var _ taskApplication = taskService{}

func (service taskService) List(ctx context.Context, projectID, userID int64, status, query string, assigneeID int64, unassigned, overdue bool, limit, offset int) (projectTaskPage, error) {
	return service.reader.List(ctx, projectID, userID, status, query, assigneeID, unassigned, overdue, limit, offset)
}

func (service taskService) Board(ctx context.Context, projectID, userID int64, limit int) ([]boardColumn, error) {
	return service.reader.Board(ctx, projectID, userID, limit)
}

func (service taskService) Get(ctx context.Context, projectID, taskID, userID int64) (projectTask, error) {
	return service.reader.Get(ctx, projectID, taskID, userID)
}

func (service taskService) Events(ctx context.Context, projectID, taskID, userID int64) ([]taskEvent, error) {
	return service.reader.Events(ctx, projectID, taskID, userID)
}

func (service taskService) ListComments(ctx context.Context, projectID, taskID, userID int64) ([]taskComment, error) {
	return service.reader.ListComments(ctx, projectID, taskID, userID)
}

func (service taskService) Create(ctx context.Context, projectID, actorID int64, command createTaskCommand) (projectTask, *notification, error) {
	command.Title = strings.TrimSpace(command.Title)
	if command.Title == "" || len(command.Title) > 200 {
		return projectTask{}, nil, errTaskTitleInvalid
	}
	if command.Priority == "" {
		command.Priority = "normal"
	}
	if command.Priority != "low" && command.Priority != "normal" && command.Priority != "high" {
		return projectTask{}, nil, errTaskPriorityInvalid
	}
	if command.AssigneeID != nil && *command.AssigneeID < 1 {
		return projectTask{}, nil, errTaskAssigneeInvalid
	}
	if err := validateDueDate(command.DueDate); err != nil {
		return projectTask{}, nil, err
	}
	return service.writer.Create(ctx, projectID, actorID, command.Title, command.Description, command.Priority, command.AssigneeID, command.DueDate)
}

func (service taskService) Update(ctx context.Context, projectID, taskID, actorID int64, command updateTaskCommand) (projectTask, *notification, error) {
	if command.Version == nil || *command.Version < 1 {
		return projectTask{}, nil, errTaskVersionRequired
	}
	if command.Title == nil && command.Description == nil && command.Status == nil && command.Priority == nil && !command.AssigneeID.Present && !command.DueDate.Present {
		return projectTask{}, nil, errTaskPatchEmpty
	}
	task, err := service.reader.Get(ctx, projectID, taskID, actorID)
	if err != nil {
		return projectTask{}, nil, err
	}
	if command.Title != nil {
		task.Title = strings.TrimSpace(*command.Title)
		if task.Title == "" || len(task.Title) > 200 {
			return projectTask{}, nil, errTaskTitleInvalid
		}
	}
	if command.Description != nil {
		task.Description = *command.Description
	}
	if command.Status != nil {
		task.Status = *command.Status
		if !validStatus(task.Status) {
			return projectTask{}, nil, errTaskStatusInvalid
		}
	}
	if command.Priority != nil {
		task.Priority = *command.Priority
		if task.Priority != "low" && task.Priority != "normal" && task.Priority != "high" {
			return projectTask{}, nil, errTaskPriorityInvalid
		}
	}
	if command.AssigneeID.Present {
		task.AssigneeID = command.AssigneeID.Value
	}
	if task.AssigneeID != nil && *task.AssigneeID < 1 {
		return projectTask{}, nil, errTaskAssigneeInvalid
	}
	if command.DueDate.Present {
		task.DueDate = command.DueDate.Value
	}
	if err := validateDueDate(task.DueDate); err != nil {
		return projectTask{}, nil, err
	}
	return service.writer.Update(ctx, task, *command.Version, actorID)
}

func (service taskService) CreateComment(ctx context.Context, projectID, taskID, actorID int64, body string) (taskComment, *notification, error) {
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > 5000 {
		return taskComment{}, nil, errTaskCommentInvalid
	}
	return service.writer.CreateComment(ctx, projectID, taskID, actorID, body)
}

func (service taskService) Delete(ctx context.Context, projectID, taskID, actorID int64) (bool, error) {
	return service.writer.Delete(ctx, projectID, taskID, actorID)
}

func validateDueDate(value *string) error {
	if value == nil {
		return nil
	}
	parsed, err := time.Parse("2006-01-02", *value)
	if err != nil || parsed.Format("2006-01-02") != *value {
		return errTaskDueDateInvalid
	}
	return nil
}

func validStatus(status string) bool {
	return status == "open" || status == "in_progress" || status == "done"
}
