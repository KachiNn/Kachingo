package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var (
	errTaskVersionConflict      = errors.New("task version conflict")
	errAssigneeNotProjectMember = errors.New("assignee is not a project member")
)

type projectTaskRepository interface {
	List(context.Context, int64, string, string, int64, bool, bool, int, int) (projectTaskPage, error)
	Board(context.Context, int64, int) ([]boardColumn, error)
	Create(context.Context, int64, int64, string, string, string, *int64, *string) (projectTask, *notification, error)
	Get(context.Context, int64, int64) (projectTask, error)
	Update(context.Context, projectTask, int64, int64, string) (projectTask, *notification, error)
	Events(context.Context, int64, int64) ([]taskEvent, error)
	ListComments(context.Context, int64, int64) ([]taskComment, error)
	CreateComment(context.Context, int64, int64, int64, string) (taskComment, *notification, error)
	Delete(context.Context, int64, int64) (bool, error)
}
type sqliteProjectTaskRepository struct{ db *sql.DB }

type boardColumn struct {
	Status string        `json:"status"`
	Total  int64         `json:"total"`
	Items  []projectTask `json:"items"`
}

func (repo sqliteProjectTaskRepository) Board(ctx context.Context, projectID int64, limit int) ([]boardColumn, error) {
	columns := make([]boardColumn, 0, 3)
	for _, status := range []string{"open", "in_progress", "done"} {
		column := boardColumn{Status: status, Items: make([]projectTask, 0)}
		if err := repo.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM project_tasks WHERE project_id=? AND status=?", projectID, status).Scan(&column.Total); err != nil {
			return nil, err
		}
		rows, err := repo.db.QueryContext(ctx, "SELECT id,project_id,title,description,status,priority,created_at,updated_at,version,assignee_id,due_date FROM project_tasks WHERE project_id=? AND status=? ORDER BY due_date IS NULL,due_date,id LIMIT ?", projectID, status, limit)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var task projectTask
			if err := scanProjectTask(rows, &task); err != nil {
				rows.Close()
				return nil, err
			}
			column.Items = append(column.Items, task)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		columns = append(columns, column)
	}
	return columns, nil
}

func (repo sqliteProjectTaskRepository) List(ctx context.Context, projectID int64, status, query string, assigneeID int64, unassigned, overdue bool, limit, offset int) (projectTaskPage, error) {
	pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(query) + "%"
	var page projectTaskPage
	page.Limit, page.Offset = limit, offset
	filters := "project_id=? AND (?='' OR status=?) AND (?='' OR (title LIKE ? ESCAPE '!' OR description LIKE ? ESCAPE '!')) AND (?=0 OR assignee_id=?) AND (?=0 OR assignee_id IS NULL) AND (?=0 OR (due_date < date('now') AND status != 'done'))"
	args := []any{projectID, status, status, query, pattern, pattern, boolInt(assigneeID > 0), assigneeID, boolInt(unassigned), boolInt(overdue)}
	if err := repo.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM project_tasks WHERE "+filters, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	rows, err := repo.db.QueryContext(ctx, "SELECT id,project_id,title,description,status,priority,created_at,updated_at,version,assignee_id,due_date FROM project_tasks WHERE "+filters+" ORDER BY due_date IS NULL,due_date,id LIMIT ? OFFSET ?", append(args, limit, offset)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	page.Items = make([]projectTask, 0)
	for rows.Next() {
		var task projectTask
		if err := scanProjectTask(rows, &task); err != nil {
			return page, err
		}
		page.Items = append(page.Items, task)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	return page, nil
}
func (repo sqliteProjectTaskRepository) Create(ctx context.Context, projectID, actorID int64, title, description, priority string, assigneeID *int64, dueDate *string) (projectTask, *notification, error) {
	tx, err := repo.db.BeginTx(ctx, nil)
	if err != nil {
		return projectTask{}, nil, err
	}
	defer tx.Rollback()
	if err := ensureProjectAssignee(ctx, tx, projectID, assigneeID); err != nil {
		return projectTask{}, nil, err
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO project_tasks(project_id,title,description,priority,assignee_id,due_date) VALUES(?,?,?,?,?,?)", projectID, title, description, priority, assigneeID, dueDate)
	if err != nil {
		return projectTask{}, nil, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return projectTask{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(project_id,task_id,actor_id,event_type,to_status) VALUES(?,?,?,'created','open')", projectID, id, actorID); err != nil {
		return projectTask{}, nil, err
	}
	var notice *notification
	if assigneeID != nil && *assigneeID != actorID {
		notice, err = insertNotification(ctx, tx, *assigneeID, projectID, id, "task_assigned", "你被分配了任务「"+title+"」", "")
		if err != nil {
			return projectTask{}, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return projectTask{}, nil, err
	}
	task, err := repo.Get(ctx, projectID, id)
	return task, notice, err
}
func (repo sqliteProjectTaskRepository) Get(ctx context.Context, projectID, taskID int64) (projectTask, error) {
	var task projectTask
	err := scanProjectTask(repo.db.QueryRowContext(ctx, "SELECT id,project_id,title,description,status,priority,created_at,updated_at,version,assignee_id,due_date FROM project_tasks WHERE id=? AND project_id=?", taskID, projectID), &task)
	return task, err
}
func (repo sqliteProjectTaskRepository) Update(ctx context.Context, task projectTask, expectedVersion, actorID int64, previousStatus string) (projectTask, *notification, error) {
	tx, err := repo.db.BeginTx(ctx, nil)
	if err != nil {
		return projectTask{}, nil, err
	}
	defer tx.Rollback()
	var previousAssignee sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT assignee_id FROM project_tasks WHERE id=? AND project_id=?", task.ID, task.ProjectID).Scan(&previousAssignee); err != nil {
		return projectTask{}, nil, err
	}
	if err := ensureProjectAssignee(ctx, tx, task.ProjectID, task.AssigneeID); err != nil {
		return projectTask{}, nil, err
	}
	result, err := tx.ExecContext(ctx, "UPDATE project_tasks SET title=?,description=?,status=?,priority=?,assignee_id=?,due_date=?,updated_at=CURRENT_TIMESTAMP,version=version+1 WHERE id=? AND project_id=? AND version=?", task.Title, task.Description, task.Status, task.Priority, task.AssigneeID, task.DueDate, task.ID, task.ProjectID, expectedVersion)
	if err != nil {
		return projectTask{}, nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return projectTask{}, nil, err
	}
	if count == 0 {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			return projectTask{}, nil, err
		}
		_, getErr := repo.Get(ctx, task.ProjectID, task.ID)
		if errors.Is(getErr, sql.ErrNoRows) {
			return projectTask{}, nil, sql.ErrNoRows
		}
		if getErr != nil {
			return projectTask{}, nil, getErr
		}
		return projectTask{}, nil, errTaskVersionConflict
	}
	if task.Status != previousStatus {
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(project_id,task_id,actor_id,event_type,from_status,to_status) VALUES(?,?,?,'status_changed',?,?)", task.ProjectID, task.ID, actorID, previousStatus, task.Status); err != nil {
			return projectTask{}, nil, err
		}
	}
	var notice *notification
	if task.AssigneeID != nil && *task.AssigneeID != actorID && (!previousAssignee.Valid || previousAssignee.Int64 != *task.AssigneeID) {
		notice, err = insertNotification(ctx, tx, *task.AssigneeID, task.ProjectID, task.ID, "task_assigned", "你被分配了任务「"+task.Title+"」", "")
		if err != nil {
			return projectTask{}, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return projectTask{}, nil, err
	}
	updated, err := repo.Get(ctx, task.ProjectID, task.ID)
	return updated, notice, err
}
func (repo sqliteProjectTaskRepository) Events(ctx context.Context, projectID, taskID int64) ([]taskEvent, error) {
	rows, err := repo.db.QueryContext(ctx, "SELECT id,task_id,actor_id,event_type,from_status,to_status,created_at FROM task_events WHERE project_id=? AND task_id=? ORDER BY id", projectID, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]taskEvent, 0)
	for rows.Next() {
		var event taskEvent
		if err := rows.Scan(&event.ID, &event.TaskID, &event.ActorID, &event.EventType, &event.FromStatus, &event.ToStatus, &event.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func (repo sqliteProjectTaskRepository) ListComments(ctx context.Context, projectID, taskID int64) ([]taskComment, error) {
	rows, err := repo.db.QueryContext(ctx, "SELECT c.id,c.task_id,c.author_id,u.name,c.body,c.created_at FROM task_comments c LEFT JOIN users u ON u.id=c.author_id WHERE c.project_id=? AND c.task_id=? ORDER BY c.id", projectID, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := make([]taskComment, 0)
	for rows.Next() {
		var comment taskComment
		if err := rows.Scan(&comment.ID, &comment.TaskID, &comment.AuthorID, &comment.AuthorName, &comment.Body, &comment.CreatedAt); err != nil {
			return nil, err
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return comments, nil
}

func (repo sqliteProjectTaskRepository) CreateComment(ctx context.Context, projectID, taskID, authorID int64, body string) (taskComment, *notification, error) {
	tx, err := repo.db.BeginTx(ctx, nil)
	if err != nil {
		return taskComment{}, nil, err
	}
	defer tx.Rollback()
	var assigneeID sql.NullInt64
	var title string
	if err := tx.QueryRowContext(ctx, "SELECT assignee_id,title FROM project_tasks WHERE id=? AND project_id=?", taskID, projectID).Scan(&assigneeID, &title); err != nil {
		return taskComment{}, nil, err
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO task_comments(project_id,task_id,author_id,body) VALUES(?,?,?,?)", projectID, taskID, authorID, body)
	if err != nil {
		return taskComment{}, nil, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return taskComment{}, nil, err
	}
	var comment taskComment
	err = tx.QueryRowContext(ctx, "SELECT c.id,c.task_id,c.author_id,u.name,c.body,c.created_at FROM task_comments c LEFT JOIN users u ON u.id=c.author_id WHERE c.id=?", id).Scan(&comment.ID, &comment.TaskID, &comment.AuthorID, &comment.AuthorName, &comment.Body, &comment.CreatedAt)
	if err != nil {
		return taskComment{}, nil, err
	}
	var notice *notification
	if assigneeID.Valid && assigneeID.Int64 != authorID {
		notice, err = insertNotification(ctx, tx, assigneeID.Int64, projectID, taskID, "task_commented", "任务「"+title+"」收到新评论", "")
		if err != nil {
			return taskComment{}, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return taskComment{}, nil, err
	}
	return comment, notice, nil
}

func (repo sqliteProjectTaskRepository) Delete(ctx context.Context, projectID, taskID int64) (bool, error) {
	result, err := repo.db.ExecContext(ctx, "DELETE FROM project_tasks WHERE id=? AND project_id=?", taskID, projectID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}
func ensureProjectAssignee(ctx context.Context, tx *sql.Tx, projectID int64, assigneeID *int64) error {
	if assigneeID == nil {
		return nil
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM project_members WHERE project_id=? AND user_id=?)", projectID, *assigneeID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errAssigneeNotProjectMember
	}
	return nil
}
func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

type rowScanner interface{ Scan(...any) error }

func scanProjectTask(row rowScanner, task *projectTask) error {
	if err := row.Scan(&task.ID, &task.ProjectID, &task.Title, &task.Description, &task.Status, &task.Priority, &task.CreatedAt, &task.UpdatedAt, &task.Version, &task.AssigneeID, &task.DueDate); err != nil {
		return fmt.Errorf("scan project task: %w", err)
	}
	return nil
}
