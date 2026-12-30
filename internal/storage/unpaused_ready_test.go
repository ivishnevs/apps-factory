package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"appfactory/internal/clock"
	"appfactory/internal/tasks"
)

func TestUnpausedReadyTasks(t *testing.T) {
	s := engineStore(t)
	ctx := context.Background()
	fake := clock.NewFake(time.Unix(1_800_000_000, 0))
	s.Clock = fake
	if _, err := s.CreateProject(ctx, DefaultCompany, tasks.ProjectCreate{ID: "q", Name: "q", Workspace: "/tmp/unpaused-ready-q"}); err != nil {
		t.Fatal(err)
	}
	// Priorities go up from a to d, so the list order is d..a; the backlog task is never listed.
	for i, in := range []tasks.Create{
		{ID: "a", ProjectID: "p", Assignee: "demo", Ready: true},
		{ID: "b", ProjectID: "p", Assignee: "manager", Ready: true},
		{ID: "c", ProjectID: "q", Assignee: "demo", Ready: true},
		{ID: "d", ProjectID: "q", Assignee: "manager", Ready: true},
		{ID: "backlog", ProjectID: "q", Assignee: "manager"},
	} {
		in.Title, in.Priority, in.RequestID = in.ID, i, "create-"+in.ID
		if _, err := s.CreateTask(ctx, DefaultCompany, in); err != nil {
			t.Fatal(err)
		}
	}
	past, future := fake.Now().Unix(), fake.Now().Add(time.Hour).Unix()
	for _, tc := range []struct {
		name   string
		pauses []Pause
		want   string
	}{
		{"none", nil, "d c b a"},
		{"company", []Pause{{Scope: "company"}}, ""},
		{"project", []Pause{{Scope: "project", Target: "p"}}, "d c"},
		{"agent", []Pause{{Scope: "agent", Target: "demo"}}, "d b"},
		{"project and agent", []Pause{{Scope: "project", Target: "p"}, {Scope: "agent", Target: "demo"}}, "d"},
		{"until later", []Pause{{Scope: "project", Target: "p", Until: future}}, "d c"},
		{"ran out", []Pause{{Scope: "project", Target: "p", Until: past}}, "d c b a"},
		// A target counts in its own scope only; tasks.Evaluate decides on quota and node pauses.
		{"other scopes", []Pause{{Scope: "agent", Target: "p"}, {Scope: "project", Target: "demo"}, {Scope: "quota_key", Target: "demo"}, {Scope: "node", Target: "p"}}, "d c b a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.DB.ExecContext(ctx, "DELETE FROM pauses"); err != nil {
				t.Fatal(err)
			}
			for _, p := range tc.pauses {
				if _, err := s.DB.ExecContext(ctx, "INSERT INTO pauses(company_id,scope,target,created_at,until) VALUES(?,?,?,?,?)", DefaultCompany, p.Scope, p.Target, past, p.Until); err != nil {
					t.Fatal(err)
				}
			}
			ts, err := s.UnpausedReadyTasks(ctx, DefaultCompany)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(ts))
			for i, v := range ts {
				got[i] = v.ID
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("got %v, want %q", got, tc.want)
			}
		})
	}
}

// TestUnpausedReadyTasksHeld: a task held by a question is presented BLOCKED, so it is not listed as READY.
func TestUnpausedReadyTasksHeld(t *testing.T) {
	s := engineStore(t)
	ctx := context.Background()
	readyEngineTask(t, s, createEngineTask(t, s, "free"))
	readyEngineTask(t, s, createEngineTask(t, s, "asked"))
	if _, err := s.DB.ExecContext(ctx, "INSERT INTO task_parks(id,company_id,task_id,kind,ref_id,reason,park_seq,status,created_at) VALUES('park',?,'asked','ask','m','asked',0,'active',1)", DefaultCompany); err != nil {
		t.Fatal(err)
	}
	ts, err := s.UnpausedReadyTasks(ctx, DefaultCompany)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(ts, []string{"free"}, func(v tasks.Task, id string) bool { return v.ID == id }) {
		t.Fatalf("got %+v, want only free", ts)
	}
}

// TestWaitCyclesReadByTask: the wait cycles of one task come from its index, not from a scan of the trigger log.
func TestWaitCyclesReadByTask(t *testing.T) {
	s := engineStore(t)
	ctx := context.Background()
	createEngineTask(t, s, "busy")
	for _, q := range []string{
		"INSERT INTO task_triggers(company_id,task_id,kind,authority,actor,ref_id,body,created_at,addressee) SELECT '" + DefaultCompany + "','busy','message',0,'','','',1,'' FROM generate_series(1,5000) g",
		"ANALYZE task_triggers",
	} {
		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := listPlan(ctx, s, waitCyclesSQL, DefaultCompany, WaitCycleReason, []string{"t"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "task_triggers_task") {
		t.Fatalf("task_triggers_task is not used:\n%s", plan)
	}
}

func listPlan(ctx context.Context, s *Store, query string, args ...any) (string, error) {
	rows, err := s.DB.QueryContext(ctx, "EXPLAIN "+query, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err = rows.Scan(&line); err != nil {
			return "", err
		}
		fmt.Fprintln(&plan, line)
	}
	return plan.String(), rows.Err()
}
