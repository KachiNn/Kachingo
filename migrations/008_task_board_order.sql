CREATE INDEX project_tasks_board_order_idx ON project_tasks(project_id, status, due_date IS NULL, due_date, id);
