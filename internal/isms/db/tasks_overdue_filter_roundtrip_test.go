package db

import (
	"context"
	"fmt"
	"testing"
)

// Requires a migrated Postgres — see notifications_roundtrip_test.go's header
// for how to stand one up. Skipped when ISMS_TEST_DATABASE_URL is unset.
//
// Regression test for #539: the Tasks page "Overdue" tile read a stats field
// that did not exist and its click sent status=overdue, which matched no row.
// Both now use the same predicate as the OVERDUE label and OverdueTasks:
// open or in_progress with a due day before today (UTC).

type overdueFixture struct {
	d   *DB
	org int

	creator, other string
	overdue        []int64 // 2 open + 1 in_progress, past due
	private        int64   // past due, open, private, made by and for `other`
}

// newOverdueFixture seeds one org. Due dates are set in SQL relative to the
// database's CURRENT_DATE, the day the overdue predicate itself uses.
func newOverdueFixture(t *testing.T, name string) *overdueFixture {
	t.Helper()
	d := testDB(t)
	ctx := context.Background()
	f := &overdueFixture{d: d}

	f.other = fmt.Sprintf("%s-other@overdue-filter.test", name)
	t.Cleanup(func() { _, _ = d.pool.Exec(ctx, `DELETE FROM users WHERE email = $1`, f.other) })
	if _, err := d.pool.Exec(ctx, `INSERT INTO users (email, name) VALUES ($1, $1)`, f.other); err != nil {
		t.Fatalf("creating user: %v", err)
	}
	f.org, f.creator = newTestOrgUser(t, d, name)

	mk := func(title, status, assignee string, dueDays *int, private bool) int64 {
		task := &Task{Title: title, TaskType: "general", Assignee: assignee, CreatedBy: f.creator,
			Status: "open", Priority: "medium", Private: private}
		if assignee == f.other {
			task.CreatedBy = f.other
		}
		if err := d.CreateTask(ctx, f.org, task); err != nil {
			t.Fatalf("CreateTask %s: %v", title, err)
		}
		if _, err := d.pool.Exec(ctx,
			`UPDATE tasks SET status = $2, due_date = CURRENT_DATE + $3::int WHERE id = $1`,
			task.ID, status, dueDays); err != nil {
			t.Fatalf("setting %s: %v", title, err)
		}
		return task.ID
	}
	days := func(n int) *int { return &n }

	f.overdue = []int64{
		mk("past open 1", "open", f.creator, days(-3), false),
		mk("past open 2", "open", f.creator, days(-1), false),
		mk("past in progress", "in_progress", f.creator, days(-10), false),
	}
	mk("past done", "done", f.creator, days(-2), false)
	mk("past cancelled", "cancelled", f.creator, days(-2), false)
	mk("due today", "open", f.creator, days(0), false)
	mk("no due date", "open", f.creator, nil, false)
	mk("future", "open", f.creator, days(5), false)
	f.private = mk("private past due", "open", f.other, days(-4), true)
	return f
}

func (f *overdueFixture) list(t *testing.T, viewer TaskViewer, p TaskListParams) ([]int64, int) {
	t.Helper()
	p.Limit = 200
	items, total, err := f.d.PaginatedTasks(context.Background(), f.org, viewer, p)
	if err != nil {
		t.Fatalf("PaginatedTasks(%+v): %v", p, err)
	}
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids, total
}

func sameIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[int64]bool{}
	for _, id := range got {
		seen[id] = true
	}
	for _, id := range want {
		if !seen[id] {
			return false
		}
	}
	return true
}

func TestTaskStatsCountsOverdue(t *testing.T) {
	f := newOverdueFixture(t, "overdue-stats")
	ctx := context.Background()

	// Manager view: the 3 open/in_progress past-due tasks plus the private one.
	s, err := f.d.TaskStats(ctx, f.org, TaskViewer{CanSeeAll: true})
	if err != nil {
		t.Fatalf("TaskStats: %v", err)
	}
	if s.Overdue != 4 {
		t.Errorf("manager Overdue = %d, want 4 (done, cancelled, due today, no date and future excluded)", s.Overdue)
	}

	// A restricted viewer does not count someone else's private task.
	s, err = f.d.TaskStats(ctx, f.org, TaskViewer{Email: f.creator})
	if err != nil {
		t.Fatalf("TaskStats restricted: %v", err)
	}
	if s.Overdue != 3 {
		t.Errorf("restricted Overdue = %d, want 3 (private task of another user left out)", s.Overdue)
	}
}

func TestPaginatedTasksOverdueFilter(t *testing.T) {
	f := newOverdueFixture(t, "overdue-filter")
	want := append(append([]int64{}, f.overdue...), f.private)

	t.Run("lists exactly the overdue tasks", func(t *testing.T) {
		ids, total := f.list(t, TaskViewer{CanSeeAll: true}, TaskListParams{Status: "overdue"})
		if total != 4 || !sameIDs(ids, want) {
			t.Errorf("got %v total=%d, want %v total=4", ids, total, want)
		}
	})

	t.Run("matches the stat", func(t *testing.T) {
		v := TaskViewer{Email: f.creator}
		ids, total := f.list(t, v, TaskListParams{Status: "overdue"})
		s, err := f.d.TaskStats(context.Background(), f.org, v)
		if err != nil {
			t.Fatalf("TaskStats: %v", err)
		}
		if total != s.Overdue || total != 3 || !sameIDs(ids, f.overdue) {
			t.Errorf("got %v total=%d stat=%d, want %v", ids, total, s.Overdue, f.overdue)
		}
	})

	t.Run("private task hidden from a restricted viewer", func(t *testing.T) {
		ids, _ := f.list(t, TaskViewer{Email: f.creator}, TaskListParams{Status: "overdue"})
		for _, id := range ids {
			if id == f.private {
				t.Error("private task of another user is listed")
			}
		}
		ids, _ = f.list(t, TaskViewer{Email: f.other}, TaskListParams{Status: "overdue"})
		found := false
		for _, id := range ids {
			found = found || id == f.private
		}
		if !found {
			t.Error("private task missing for its own creator/assignee")
		}
	})

	t.Run("involving owns the status set", func(t *testing.T) {
		v := TaskViewer{Email: f.creator, CanSeeAll: true}
		withStatus, totalA := f.list(t, v, TaskListParams{Involving: f.creator, Status: "overdue"})
		without, totalB := f.list(t, v, TaskListParams{Involving: f.creator})
		if totalA != totalB || !sameIDs(withStatus, without) {
			t.Errorf("Status changed the inbox scope: %v (%d) vs %v (%d)", withStatus, totalA, without, totalB)
		}
	})

	t.Run("active and open are unchanged", func(t *testing.T) {
		v := TaskViewer{CanSeeAll: true}
		// open: 2 past + due today + no date + future + private = 6; in_progress adds 1 to active.
		if _, total := f.list(t, v, TaskListParams{Status: "open"}); total != 6 {
			t.Errorf("open total = %d, want 6", total)
		}
		if _, total := f.list(t, v, TaskListParams{Status: "active"}); total != 7 {
			t.Errorf("active total = %d, want 7", total)
		}
	})
}
