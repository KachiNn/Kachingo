package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type notification struct {
	ID        int64   `json:"id"`
	UserID    int64   `json:"-"`
	ProjectID int64   `json:"project_id"`
	TaskID    *int64  `json:"task_id"`
	Type      string  `json:"type"`
	Message   string  `json:"message"`
	CreatedAt string  `json:"created_at"`
	ReadAt    *string `json:"read_at"`
}

type notificationPage struct {
	Items  []notification `json:"items"`
	Total  int            `json:"total"`
	Unread int            `json:"unread"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

type notificationRepository interface {
	List(context.Context, int64, int, int) (notificationPage, error)
	MarkRead(context.Context, int64, int64) error
	MarkAllRead(context.Context, int64) error
	GenerateDue(context.Context, time.Time) ([]notification, error)
}

type sqliteNotificationRepository struct{ db *sql.DB }

type notificationExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func insertNotification(ctx context.Context, exec notificationExecutor, userID, projectID, taskID int64, kind, message, dedupeKey string) (*notification, error) {
	var dedupe any
	if dedupeKey != "" {
		dedupe = dedupeKey
	}
	result, err := exec.ExecContext(ctx, "INSERT INTO notifications(user_id,project_id,task_id,type,message,dedupe_key) VALUES(?,?,?,?,?,?) ON CONFLICT(dedupe_key) DO NOTHING", userID, projectID, taskID, kind, message, dedupe)
	if err != nil {
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return nil, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}
	item, err := scanNotification(exec.QueryRowContext(ctx, "SELECT id,user_id,project_id,task_id,type,message,created_at,read_at FROM notifications WHERE id=?", id))
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func scanNotification(row rowScanner) (notification, error) {
	var item notification
	var taskID sql.NullInt64
	var readAt sql.NullString
	if err := row.Scan(&item.ID, &item.UserID, &item.ProjectID, &taskID, &item.Type, &item.Message, &item.CreatedAt, &readAt); err != nil {
		return item, err
	}
	if taskID.Valid {
		item.TaskID = &taskID.Int64
	}
	if readAt.Valid {
		item.ReadAt = &readAt.String
	}
	return item, nil
}

func (repo sqliteNotificationRepository) List(ctx context.Context, userID int64, limit, offset int) (notificationPage, error) {
	page := notificationPage{Items: make([]notification, 0), Limit: limit, Offset: offset}
	tx, err := repo.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	const visible = " FROM notifications n JOIN project_members m ON m.project_id=n.project_id AND m.user_id=n.user_id WHERE n.user_id=?"
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(SUM(CASE WHEN n.read_at IS NULL THEN 1 ELSE 0 END),0)"+visible, userID).Scan(&page.Total, &page.Unread); err != nil {
		return page, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT n.id,n.user_id,n.project_id,n.task_id,n.type,n.message,n.created_at,n.read_at"+visible+" ORDER BY n.id DESC LIMIT ? OFFSET ?", userID, limit, offset)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanNotification(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	return page, nil
}

func (repo sqliteNotificationRepository) MarkRead(ctx context.Context, userID, id int64) error {
	result, err := repo.db.ExecContext(ctx, "UPDATE notifications SET read_at=COALESCE(read_at,CURRENT_TIMESTAMP) WHERE id=? AND user_id=? AND EXISTS (SELECT 1 FROM project_members m WHERE m.project_id=notifications.project_id AND m.user_id=notifications.user_id)", id, userID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (repo sqliteNotificationRepository) MarkAllRead(ctx context.Context, userID int64) error {
	_, err := repo.db.ExecContext(ctx, "UPDATE notifications SET read_at=CURRENT_TIMESTAMP WHERE user_id=? AND read_at IS NULL AND EXISTS (SELECT 1 FROM project_members m WHERE m.project_id=notifications.project_id AND m.user_id=notifications.user_id)", userID)
	return err
}

func (repo sqliteNotificationRepository) GenerateDue(ctx context.Context, now time.Time) ([]notification, error) {
	today := now.UTC().Format("2006-01-02")
	tx, err := repo.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id,project_id,assignee_id,title,due_date FROM project_tasks WHERE status!='done' AND assignee_id IS NOT NULL AND due_date IS NOT NULL AND (due_date=date(?,'+1 day') OR due_date < ?) ORDER BY id", today, today)
	if err != nil {
		return nil, err
	}
	type dueTask struct {
		id, projectID, userID int64
		title, dueDate        string
	}
	tasks := make([]dueTask, 0)
	for rows.Next() {
		var task dueTask
		if err := rows.Scan(&task.id, &task.projectID, &task.userID, &task.title, &task.dueDate); err != nil {
			rows.Close()
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	created := make([]notification, 0)
	for _, task := range tasks {
		kind, message := "overdue", "任务「"+task.title+"」已逾期"
		if task.dueDate > today {
			kind, message = "due_soon", "任务「"+task.title+"」明天截止"
		}
		dedupe := fmt.Sprintf("deadline:%d:%d:%s:%s", task.userID, task.id, kind, task.dueDate)
		item, err := insertNotification(ctx, tx, task.userID, task.projectID, task.id, kind, message, dedupe)
		if err != nil {
			return nil, err
		}
		if item != nil {
			created = append(created, *item)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

var _ notificationRepository = sqliteNotificationRepository{}
