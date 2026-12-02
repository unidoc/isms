package db

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Allowed enum values for task fields. Mirrors schema CHECK constraints.
var (
	TaskStatuses   = []string{"open", "in_progress", "done", "cancelled"}
	TaskPriorities = []string{"critical", "high", "medium", "low"}
	TaskTypes      = []string{"general", "review", "incident_followup", "audit_followup", "ca_followup", "change_followup", "onboarding", "offboarding", "training", "other"}
)

// TaskListParams specifies filtering, sorting, and pagination for tasks.
// Cross-entity links (incident, document, control, etc.) live in entity_references —
// query the references API to find tasks linked to a given source entity.
type TaskListParams struct {
	Page     int
	Limit    int
	Sort     string
	Search   string
	Status   string
	Priority string
	TaskType string
	Assignee string
	// Involving is the viewer's email. When set, the list is narrowed to the
	// tasks assigned to the viewer and the ones they delegated, and Status is
	// ignored. It is ANDed with the TaskViewer privacy rule, never replacing it.
	Involving string
}

// inboxDelegatedDoneWindow is how long a task the viewer delegated stays in
// their inbox after the assignee marks it done.
const inboxDelegatedDoneWindow = "14 days"

// taskAssignedExpr is the inbox "assigned to me" predicate; n is the
// placeholder of the involving email.
func taskAssignedExpr(n int) string {
	return fmt.Sprintf(`(t.assignee_id = (SELECT id FROM users WHERE email = $%d) AND t.status IN ('open','in_progress'))`, n)
}

// taskDelegatedExpr is the inbox "delegated by me" predicate: still open, or
// done within inboxDelegatedDoneWindow. Cancelled tasks are left out.
func taskDelegatedExpr(n int) string {
	return fmt.Sprintf(`(t.created_by = $%[1]d AND t.assignee_id IS DISTINCT FROM (SELECT id FROM users WHERE email = $%[1]d)
		AND (t.status IN ('open','in_progress')
			OR (t.status = 'done' AND t.completed_at > now() - interval '%[2]s')))`, n, inboxDelegatedDoneWindow)
}

var taskSortable = map[string]string{
	"title":    "t.title",
	"priority": "CASE t.priority WHEN 'critical' THEN 1 WHEN 'high' THEN 2 WHEN 'medium' THEN 3 ELSE 4 END",
	"status":   "t.status",
	"due":      "t.due_date",
	"created":  "t.created_at",
	"updated":  "t.updated_at",
}

const taskSelectCols = `t.id, t.organization_id, t.identifier, t.title, COALESCE(t.description,''), t.task_type,
	(SELECT email FROM users WHERE id = t.assignee_id), t.created_by, t.status, t.priority, t.due_date, t.completed_at, t.recurrence_days, COALESCE(t.notes,''), t.created_at, t.updated_at, t.private`

// Task represents a work item in the ISMS.
type Task struct {
	ID             int64  `json:"id"`
	OrganizationID int    `json:"organization_id"`
	Identifier     string `json:"identifier"`
	Title          string `json:"title"`
	Description    string `json:"description,omitempty"`
	TaskType       string `json:"task_type"`
	Assignee       string `json:"assignee"`
	CreatedBy      string `json:"created_by"`
	Status         string `json:"status"`
	Priority       string `json:"priority"`
	DueDate        *Epoch `json:"due_date,omitempty"`
	CompletedAt    *Epoch `json:"completed_at,omitempty"`
	RecurrenceDays *int   `json:"recurrence_days,omitempty"`
	Notes          string `json:"notes,omitempty"`
	CreatedAt      Epoch  `json:"created_at"`
	UpdatedAt      Epoch  `json:"updated_at"`
	Private        bool   `json:"private"`
	// ChangeRequestID links a change's auto-created follow-up task back to its
	// change (#422). Internal: written by CreateTask, read only through
	// FindChangeFollowupTask, so it is not in taskSelectCols or the JSON.
	ChangeRequestID *int `json:"-"`
	// InboxGroup ("assigned" | "delegated") and NeedsAction are filled only by
	// PaginatedTasks, and only when TaskListParams.Involving is set. NeedsAction
	// is true only for tasks assigned to the viewer: a delegated task is listed
	// but never counted, because its creator is told by a notification when the
	// assignee acts on it.
	InboxGroup  string `json:"inbox_group,omitempty"`
	NeedsAction bool   `json:"needs_action,omitempty"`
}

// TaskViewer scopes task reads under the privacy rule: managers/admins (CanSeeAll)
// see every task; everyone else sees public tasks plus their own (assigned or
// created). A zero TaskViewer{} sees only public tasks — callers that must see
// everything (system/rollup jobs) pass TaskViewer{CanSeeAll: true}.
type TaskViewer struct {
	Email     string
	CanSeeAll bool
}

// visibilityClause returns an AND-predicate (leading space) restricting tasks to
// what the viewer may see, using placeholder $n, plus the arg to append. Returns
// ("", nil) when the viewer may see everything, so existing queries are unchanged.
func (v TaskViewer) visibilityClause(n int) (string, []interface{}) {
	if v.CanSeeAll {
		return "", nil
	}
	return fmt.Sprintf(` AND (t.private = false OR t.created_by = $%d OR t.assignee_id = (SELECT id FROM users WHERE email = $%d))`, n, n),
		[]interface{}{v.Email}
}

func (d *DB) FindTaskByTitle(ctx context.Context, orgID int, title string) (*Task, error) {
	var t Task
	err := d.pool.QueryRow(ctx, `SELECT id FROM tasks WHERE organization_id = $1 AND title = $2 AND status != 'done' AND status != 'cancelled' AND deleted_at IS NULL LIMIT 1`, orgID, title).Scan(&t.ID)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (d *DB) CreateTask(ctx context.Context, orgID int, t *Task) error {
	t.OrganizationID = orgID
	ident, err := d.NextIdentifier(ctx, orgID, "task")
	if err != nil {
		return err
	}
	t.Identifier = ident
	return d.pool.QueryRow(ctx, `
		INSERT INTO tasks (organization_id, identifier, title, description, task_type, assignee_id, created_by, created_by_user_id, status, priority, due_date, recurrence_days, notes, private, change_request_id)
		VALUES ($1, $2, $3, $4, $5, (SELECT id FROM users WHERE email = $6), $7, (SELECT id FROM users WHERE email = $7), $8, $9, $10, $11, $12, $13, $14)
		RETURNING id, created_at, updated_at
	`, orgID, t.Identifier, t.Title, t.Description, t.TaskType,
		t.Assignee, t.CreatedBy, t.Status, t.Priority, t.DueDate, t.RecurrenceDays, nilIfEmpty(t.Notes), t.Private, t.ChangeRequestID,
	).Scan(&t.ID, &t.CreatedAt, &t.UpdatedAt)
}

// ChangeIdentifierForTask returns the identifier (CR-2) of the change a task is
// linked to (#478), or "" when the task has no change.
func (d *DB) ChangeIdentifierForTask(ctx context.Context, orgID int, taskID int64) (string, error) {
	var ident string
	err := d.pool.QueryRow(ctx, `
		SELECT cr.identifier
		FROM tasks t JOIN change_requests cr ON cr.id = t.change_request_id AND cr.organization_id = t.organization_id
		WHERE t.id = $1 AND t.organization_id = $2
	`, taskID, orgID).Scan(&ident)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return ident, err
}

// FindChangeFollowupTask returns the non-deleted task linked to a change (#422),
// or (nil, nil) when there is none. A live (open / in_progress) task wins, then
// a cancelled one (reopenable), then the newest done one.
func (d *DB) FindChangeFollowupTask(ctx context.Context, orgID, changeID int) (*Task, error) {
	var t Task
	err := d.pool.QueryRow(ctx, `
		SELECT `+taskSelectCols+`
		FROM tasks t
		WHERE t.organization_id = $1 AND t.change_request_id = $2 AND t.deleted_at IS NULL
		ORDER BY CASE t.status WHEN 'open' THEN 0 WHEN 'in_progress' THEN 0 WHEN 'cancelled' THEN 1 ELSE 2 END, t.id DESC
		LIMIT 1
	`, orgID, changeID).Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
		&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
		&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.ChangeRequestID = &changeID
	return &t, nil
}

func (d *DB) ListTasks(ctx context.Context, orgID int, viewer TaskViewer, assignee, status string, limit int) ([]Task, error) {
	query := `SELECT ` + taskSelectCols + `
		FROM tasks t WHERE t.organization_id = $1 AND t.deleted_at IS NULL`
	args := []interface{}{orgID}
	n := 1
	if assignee != "" {
		n++
		query += fmt.Sprintf(` AND t.assignee_id = (SELECT id FROM users WHERE email = $%d)`, n)
		args = append(args, assignee)
	}
	if status != "" {
		n++
		query += fmt.Sprintf(` AND t.status = $%d`, n)
		args = append(args, status)
	}
	if clause, cargs := viewer.visibilityClause(n + 1); clause != "" {
		n++
		query += clause
		args = append(args, cargs...)
	}
	query += ` ORDER BY CASE t.priority WHEN 'critical' THEN 1 WHEN 'high' THEN 2 WHEN 'medium' THEN 3 ELSE 4 END, t.due_date ASC NULLS LAST`
	if limit > 0 {
		query += fmt.Sprintf(` LIMIT %d`, limit)
	}

	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tasks := []Task{}
	for rows.Next() {
		var t Task
		if err := rows.Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
			&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
			&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tasks, nil
}

func (d *DB) UpdateTaskStatus(ctx context.Context, orgID int, id int64, status string) error {
	query := `UPDATE tasks SET status = $2, updated_at = now()`
	if status == "done" {
		query += `, completed_at = now()`
	} else {
		// Clear completed_at when task reverts from done (or any non-done status)
		query += `, completed_at = NULL`
	}
	query += ` WHERE id = $1 AND organization_id = $3 AND deleted_at IS NULL`
	_, err := d.pool.Exec(ctx, query, id, status, orgID)
	return err
}

// UpdateTaskNotesTx writes only a task's notes, so the assignee's note can't
// overwrite a concurrent change to any other column (#203).
func UpdateTaskNotesTx(ctx context.Context, tx pgx.Tx, orgID int, id int64, notes string) error {
	_, err := tx.Exec(ctx,
		`UPDATE tasks SET notes = $2, updated_at = now() WHERE id = $1 AND organization_id = $3 AND deleted_at IS NULL`,
		id, nilIfEmpty(notes), orgID)
	return err
}

func (d *DB) UpdateTask(ctx context.Context, orgID int, t *Task) error {
	_, err := d.pool.Exec(ctx, `
		UPDATE tasks SET
			title = $2, description = $3,
			assignee_id = CASE WHEN $4 = '' THEN NULL ELSE (SELECT id FROM users WHERE email = $4) END,
			priority = $5, due_date = $6, task_type = $7, status = $8,
			completed_at = CASE
				WHEN $8 = 'done' AND completed_at IS NULL THEN now()
				WHEN $8 != 'done' THEN NULL
				ELSE completed_at
			END,
			notes = $9,
			private = $11,
			recurrence_days = $12,
			updated_at = now()
		WHERE id = $1 AND organization_id = $10 AND deleted_at IS NULL
	`, t.ID, t.Title, nilIfEmpty(t.Description), t.Assignee,
		t.Priority, t.DueDate, t.TaskType, t.Status, nilIfEmpty(t.Notes), orgID, t.Private, t.RecurrenceDays)
	return err
}

func (d *DB) DeleteTask(ctx context.Context, orgID int, id int64) error {
	_, err := d.pool.Exec(ctx, `UPDATE tasks SET deleted_at = now(), updated_at = now() WHERE id = $1 AND organization_id = $2 AND deleted_at IS NULL`, id, orgID)
	return err
}

func (t *Task) ToChangeMap() map[string]string {
	m := map[string]string{
		"title":       t.Title,
		"description": t.Description,
		"assignee":    t.Assignee,
		"priority":    t.Priority,
		"status":      t.Status,
		"task_type":   t.TaskType,
		"notes":       t.Notes,
		"private":     fmt.Sprintf("%t", t.Private),
	}
	if t.DueDate != nil {
		m["due_date"] = t.DueDate.UTC().Format("2006-01-02")
	}
	return m
}

func (d *DB) GetTask(ctx context.Context, orgID int, id int64) (*Task, error) {
	var t Task
	err := d.pool.QueryRow(ctx, `
		SELECT `+taskSelectCols+`
		FROM tasks t WHERE t.id = $1 AND t.organization_id = $2 AND t.deleted_at IS NULL
	`, id, orgID).Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
		&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
		&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetTaskForUpdateTx is GetTask inside a transaction with a row lock held until
// it ends, so the caller can check the task and write it without a concurrent
// edit slipping in between (#203).
func GetTaskForUpdateTx(ctx context.Context, tx pgx.Tx, orgID int, id int64) (*Task, error) {
	var t Task
	err := tx.QueryRow(ctx, `
		SELECT `+taskSelectCols+`
		FROM tasks t WHERE t.id = $1 AND t.organization_id = $2 AND t.deleted_at IS NULL
		FOR UPDATE OF t
	`, id, orgID).Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
		&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
		&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetTaskByIdentifier resolves a task by its per-org identifier (e.g. "TASK-6").
// The identifier suffix is a per-org sequence, not the primary key, so this can't
// be derived by stripping the prefix — it must be looked up (#174).
func (d *DB) GetTaskByIdentifier(ctx context.Context, orgID int, identifier string) (*Task, error) {
	var t Task
	err := d.pool.QueryRow(ctx, `
		SELECT `+taskSelectCols+`
		FROM tasks t WHERE t.identifier = $1 AND t.organization_id = $2 AND t.deleted_at IS NULL
	`, identifier, orgID).Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
		&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
		&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// overdueTaskPredicate is the one definition of "overdue", on alias t: still
// open or in progress and the due day has ended, on the UTC day (the session
// runs in UTC). The Tasks stat tile, its list filter and OverdueTasks share it.
const overdueTaskPredicate = `t.status IN ('open','in_progress') AND t.due_date < CURRENT_DATE`

// OverdueTasks returns tasks past their due date that aren't done/cancelled.
func (d *DB) OverdueTasks(ctx context.Context, orgID int, viewer TaskViewer) ([]Task, error) {
	return d.ListTasksWhere(ctx, orgID, viewer, overdueTaskPredicate, 100)
}

// ListTasksWhere runs a task read with a caller-supplied WHERE fragment.
// NOTE: `where` must NOT contain positional placeholders ($1, $2, …) — the
// visibility clause always claims $2, so any placeholder in `where` would collide.
// Pass only literal predicates (current callers do); parameterize via a dedicated
// method if a future caller needs bound values.
func (d *DB) ListTasksWhere(ctx context.Context, orgID int, viewer TaskViewer, where string, limit int) ([]Task, error) {
	args := []interface{}{orgID}
	vis, vargs := viewer.visibilityClause(2)
	args = append(args, vargs...)
	query := fmt.Sprintf(`SELECT `+taskSelectCols+`
		FROM tasks t WHERE t.organization_id = $1 AND t.deleted_at IS NULL AND %s%s ORDER BY t.due_date ASC NULLS LAST LIMIT %d`, where, vis, limit)

	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tasks := []Task{}
	for rows.Next() {
		var t Task
		if err := rows.Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
			&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
			&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tasks, nil
}

// TaskStats are aggregate counts across the entire register.
type TaskStats struct {
	Total      int `json:"total"`
	Open       int `json:"open"`
	InProgress int `json:"in_progress"`
	Done       int `json:"done"`
	Cancelled  int `json:"cancelled"`
	Critical   int `json:"critical"`
	High       int `json:"high"`
	Medium     int `json:"medium"`
	Low        int `json:"low"`
	Overdue    int `json:"overdue"`
}

// TaskStats returns counts by status and priority for the org, scoped to what the
// viewer may see — private tasks are excluded from a non-manager's counts so the
// aggregate doesn't leak their existence/volume (#178 review).
func (d *DB) TaskStats(ctx context.Context, orgID int, viewer TaskViewer) (*TaskStats, error) {
	var s TaskStats
	vis, vargs := viewer.visibilityClause(2)
	err := d.pool.QueryRow(ctx, `
		SELECT
			count(*),
			count(*) FILTER (WHERE t.status = 'open'),
			count(*) FILTER (WHERE t.status = 'in_progress'),
			count(*) FILTER (WHERE t.status = 'done'),
			count(*) FILTER (WHERE t.status = 'cancelled'),
			count(*) FILTER (WHERE t.priority = 'critical'),
			count(*) FILTER (WHERE t.priority = 'high'),
			count(*) FILTER (WHERE t.priority = 'medium'),
			count(*) FILTER (WHERE t.priority = 'low'),
			count(*) FILTER (WHERE `+overdueTaskPredicate+`)
		FROM tasks t
		WHERE t.organization_id = $1 AND t.deleted_at IS NULL`+vis,
		append([]interface{}{orgID}, vargs...)...).Scan(&s.Total, &s.Open, &s.InProgress, &s.Done, &s.Cancelled,
		&s.Critical, &s.High, &s.Medium, &s.Low, &s.Overdue)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// PaginatedTasks returns a filtered/sorted/paginated slice of tasks plus total count.
func (d *DB) PaginatedTasks(ctx context.Context, orgID int, viewer TaskViewer, p TaskListParams) ([]Task, int, error) {
	if p.Page < 1 {
		p.Page = 1
	}
	if p.Limit < 1 {
		p.Limit = 50
	}
	if p.Limit > 200 {
		p.Limit = 200
	}

	where := ` WHERE t.organization_id = $1 AND t.deleted_at IS NULL`
	args := []interface{}{orgID}
	idx := 2
	if p.Search != "" {
		where += fmt.Sprintf(` AND (t.title ILIKE $%d OR COALESCE(t.description,'') ILIKE $%d)`, idx, idx)
		args = append(args, "%"+p.Search+"%")
		idx++
	}
	// The inbox scope (Involving) owns the status set, so Status is ignored then.
	if p.Involving == "" && p.Status == "active" {
		// "active" is a filter pseudo-status: open + in_progress (the work that
		// still needs attention), so done/cancelled don't clutter the default view.
		where += ` AND t.status IN ('open','in_progress')`
	} else if p.Involving == "" && p.Status == "overdue" {
		// "overdue" is the other pseudo-status: the tasks the Overdue tile counts.
		where += ` AND ` + overdueTaskPredicate
	} else if p.Involving == "" && p.Status != "" {
		where += fmt.Sprintf(` AND t.status = $%d`, idx)
		args = append(args, p.Status)
		idx++
	}
	if p.Priority != "" {
		where += fmt.Sprintf(` AND t.priority = $%d`, idx)
		args = append(args, p.Priority)
		idx++
	}
	if p.TaskType != "" {
		where += fmt.Sprintf(` AND t.task_type = $%d`, idx)
		args = append(args, p.TaskType)
		idx++
	}
	if p.Assignee != "" {
		where += fmt.Sprintf(` AND t.assignee_id = (SELECT id FROM users WHERE email = $%d)`, idx)
		args = append(args, p.Assignee)
		idx++
	}
	if clause, cargs := viewer.visibilityClause(idx); clause != "" {
		where += clause
		args = append(args, cargs...)
		idx++
	}
	// The involving email is always bound (possibly empty) so the computed inbox
	// columns keep one fixed SELECT list and scan path.
	inv := idx
	args = append(args, p.Involving)
	idx++
	assigned, delegated := taskAssignedExpr(inv), taskDelegatedExpr(inv)
	where += fmt.Sprintf(` AND ($%d::text = '' OR %s OR %s)`, inv, assigned, delegated)

	var total int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM tasks t`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	sortDir := "ASC"
	sortKey := strings.TrimPrefix(p.Sort, "-")
	if strings.HasPrefix(p.Sort, "-") {
		sortDir = "DESC"
	}
	sortField, ok := taskSortable[sortKey]
	if !ok {
		// default: priority asc, due_date asc nulls last
		sortField = "CASE t.priority WHEN 'critical' THEN 1 WHEN 'high' THEN 2 WHEN 'medium' THEN 3 ELSE 4 END"
		sortDir = "ASC"
	}

	offset := (p.Page - 1) * p.Limit
	args = append(args, p.Limit, offset)

	// Appended here, not to taskSelectCols, which ListTasks/GetTask share.
	query := `SELECT ` + taskSelectCols + fmt.Sprintf(`,
		CASE WHEN $%[1]d::text = '' THEN '' WHEN %[2]s THEN 'assigned' WHEN %[3]s THEN 'delegated' ELSE '' END,
		CASE WHEN $%[1]d::text = '' THEN false WHEN %[2]s THEN true ELSE false END`, inv, assigned, delegated) +
		` FROM tasks t` + where +
		` ORDER BY ` + sortField + ` ` + sortDir + `, t.due_date ASC NULLS LAST, t.id DESC` +
		fmt.Sprintf(` LIMIT $%d OFFSET $%d`, idx, idx+1)

	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var tasks []Task
	for rows.Next() {
		var t Task
		if err := rows.Scan(&t.ID, &t.OrganizationID, &t.Identifier, &t.Title, &t.Description, &t.TaskType,
			&t.Assignee, &t.CreatedBy, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt, &t.RecurrenceDays,
			&t.Notes, &t.CreatedAt, &t.UpdatedAt, &t.Private, &t.InboxGroup, &t.NeedsAction); err != nil {
			return nil, 0, err
		}
		tasks = append(tasks, t)
	}
	if tasks == nil {
		tasks = []Task{}
	}
	return tasks, total, nil
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
