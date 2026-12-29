package core

import (
	"context"
	"slices"
	"testing"
	"time"

	"appfactory/internal/clock"
	"appfactory/internal/config"
	"appfactory/internal/storage"
	"appfactory/internal/storage/storagetest"
	"appfactory/internal/tasks"
)

func TestWithoutPaused(t *testing.T) {
	ready := []tasks.Task{
		{ID: "a", ProjectID: "p", Assignee: "x"},
		{ID: "b", ProjectID: "p", Assignee: "y"},
		{ID: "c", ProjectID: "q", Assignee: "x"},
		{ID: "d", ProjectID: "q", Assignee: "y"},
	}
	for _, tc := range []struct {
		name   string
		pauses []storage.Pause
		want   []string
	}{
		{"none", nil, []string{"a", "b", "c", "d"}},
		{"company", []storage.Pause{{Scope: "company"}}, nil},
		{"project", []storage.Pause{{Scope: "project", Target: "p"}}, []string{"c", "d"}},
		{"agent", []storage.Pause{{Scope: "agent", Target: "x"}}, []string{"b", "d"}},
		{"project and agent", []storage.Pause{{Scope: "project", Target: "p"}, {Scope: "agent", Target: "x"}}, []string{"d"}},
		// A target counts in its own scope only; Evaluate decides on quota and node pauses.
		{"other scopes", []storage.Pause{{Scope: "agent", Target: "p"}, {Scope: "project", Target: "x"}, {Scope: "quota_key", Target: "x"}, {Scope: "node", Target: "p"}}, []string{"a", "b", "c", "d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, task := range withoutPaused(slices.Clone(ready), tc.pauses) {
				got = append(got, task.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSchedulePausedProject: a paused project's task waits while another project's task runs, and it is dispatched on
// the first tick after the pause was cleared or ran out.
func TestSchedulePausedProject(t *testing.T) {
	for _, tc := range []struct {
		name  string
		until time.Duration
	}{{"resumed", 0}, {"ran out", time.Hour}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, err := storage.Open(storagetest.URL(t))
			if err != nil {
				t.Fatal(err)
			}
			defer s.DB.Close()
			fake := clock.NewFake(time.Unix(1_800_000_000, 0))
			s.Clock = fake
			agents, err := config.Load("../..")
			if err != nil {
				t.Fatal(err)
			}
			c, co := &Core{Store: s, Agents: agents}, storage.DefaultCompany
			create := func(project, agent string) string {
				t.Helper()
				if _, err := s.CreateProject(ctx, co, tasks.ProjectCreate{ID: project, Name: project, Workspace: "/tmp/schedule-paused-" + project}); err != nil {
					t.Fatal(err)
				}
				task, err := s.CreateTask(ctx, co, tasks.Create{ProjectID: project, Title: "task", Assignee: agent, Ready: true})
				if err != nil {
					t.Fatal(err)
				}
				return task.ID
			}
			tick := func(id, want string) {
				t.Helper()
				if err := c.Schedule(ctx); err != nil {
					t.Fatal(err)
				}
				if task, err := s.Task(ctx, co, id); err != nil || task.Status != want {
					t.Fatalf("task %s is %s, want %s (%v)", id, task.Status, want, err)
				}
			}
			held := create("held", "demo")
			pause := storage.Pause{Scope: "project", Target: "held", Actor: "owner"}
			if tc.until > 0 {
				pause.Until = fake.Now().Add(tc.until).Unix()
			}
			if err = s.SetPause(ctx, co, pause); err != nil {
				t.Fatal(err)
			}
			tick(held, "READY")
			tick(create("free", "manager"), "IN_PROGRESS")
			tick(held, "READY")
			if tc.until > 0 {
				fake.Advance(tc.until + time.Second)
			} else if err = s.ClearPause(ctx, co, "project", "held", "owner"); err != nil {
				t.Fatal(err)
			}
			tick(held, "IN_PROGRESS")
		})
	}
}
