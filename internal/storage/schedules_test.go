package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"appfactory/internal/clock"
	"appfactory/internal/recurrence"
	"appfactory/internal/tasks"
)

// scheduleStore is a store with a fake clock, a project p in each given company and company time zone zone.
func scheduleStore(t *testing.T, start time.Time, zone string, companies ...string) (*Store, *clock.Fake, string) {
	t.Helper()
	url := testURL(t)
	s, err := Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	fake := clock.NewFake(start)
	s.Clock = fake
	ctx := context.Background()
	for _, co := range companies {
		if co != DefaultCompany {
			if err = s.CreateCompany(ctx, co, co); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.SetCompanyTimeZone(ctx, co, zone); err != nil {
			t.Fatal(err)
		}
		if _, err = s.CreateProject(ctx, co, tasks.ProjectCreate{ID: "p-" + co, Name: "P", Workspace: "/tmp/schedules-" + co}); err != nil {
			t.Fatal(err)
		}
	}
	return s, fake, url
}

// plainBuild is Core's build without the catalog: the templates rendered with the occurrence's date.
func plainBuild(sc tasks.Schedule, occ time.Time) (tasks.Create, error) {
	date := occ.Format("2006-01-02")
	return tasks.Create{ProjectID: sc.ProjectID, Title: tasks.RenderTemplate(sc.Title, date), Description: tasks.RenderTemplate(sc.Description, date), Priority: sc.Priority, Assignee: sc.Assignee, ReviewBy: sc.ReviewBy, Ready: true}, nil
}

func daily(co, at string) tasks.ScheduleCreate {
	return tasks.ScheduleCreate{ID: "cycle", ProjectID: "p-" + co, Assignee: "lead", ReviewBy: "owner", Title: "Daily cycle {{date}}", Description: "Run the cycle of {{date}}.", Recurrence: recurrence.Rule{Kind: "daily", At: at}}
}

func scheduledTasks(t *testing.T, s *Store, co string) []tasks.Task {
	t.Helper()
	list, err := s.Tasks(context.Background(), co, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// TestScheduleFiresWithCatchUp (recurring-tasks): nothing before the first occurrence; one READY task at it, with
// the rendered templates and its occurrence; after downtime exactly one task, for the latest missed occurrence,
// linked to the previous one, which is still open and does not hold it back; the same tick again creates nothing.
func TestScheduleFiresWithCatchUp(t *testing.T) {
	ctx := context.Background()
	waw, _ := time.LoadLocation("Europe/Warsaw")
	co := DefaultCompany
	s, fake, _ := scheduleStore(t, time.Date(2026, 12, 1, 8, 0, 0, 0, waw), "Europe/Warsaw", co)
	sc, err := s.CreateSchedule(ctx, co, daily(co, "09:00"))
	if err != nil {
		t.Fatal(err)
	}
	if !sc.Enabled || sc.NextAt != time.Date(2026, 12, 1, 9, 0, 0, 0, waw).Unix() || sc.Describe != "daily at 09:00" {
		t.Fatal(sc)
	}
	if f, err := s.FireDue(ctx, co, plainBuild); err != nil || len(f) != 0 {
		t.Fatal("fired before its time", f, err)
	}
	fake.Advance(time.Hour)
	f, err := s.FireDue(ctx, co, plainBuild)
	if err != nil || len(f) != 1 || f[0].Task == "" {
		t.Fatal(f, err)
	}
	first, err := s.Task(ctx, co, f[0].Task)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "READY" || first.Title != "Daily cycle 2026-12-01" || !strings.HasPrefix(first.Description, "Run the cycle of 2026-12-01.") || !strings.Contains(first.Description, "first task") ||
		first.Scheduled == nil || first.Scheduled.ScheduleID != "cycle" || first.Scheduled.Occurrence != time.Date(2026, 12, 1, 9, 0, 0, 0, waw).Unix() || first.Scheduled.PreviousTaskID != "" || first.ReviewBy != "owner" {
		t.Fatalf("first task: %+v", first)
	}
	if f, _ = s.FireDue(ctx, co, plainBuild); len(f) != 0 {
		t.Fatal("fired the same occurrence twice", f)
	}
	// Core down from Dec 1 10:00 to Dec 5 12:00: four occurrences missed, one task.
	fake.Advance(4*24*time.Hour + 2*time.Hour)
	if f, err = s.FireDue(ctx, co, plainBuild); err != nil || len(f) != 1 {
		t.Fatal(f, err)
	}
	second, _ := s.Task(ctx, co, f[0].Task)
	if second.Title != "Daily cycle 2026-12-05" || second.Scheduled.PreviousTaskID != first.ID || !strings.Contains(second.Description, first.ID) || !strings.Contains(second.Description, "still open") || second.Status != "READY" {
		t.Fatalf("catch-up task: %+v", second)
	}
	if n := len(scheduledTasks(t, s, co)); n != 2 {
		t.Fatal("tasks", n)
	}
	sc, _ = s.Schedule(ctx, co, "cycle")
	if sc.LastTaskID != second.ID || sc.LastOccurrence != second.Scheduled.Occurrence || sc.NextAt != time.Date(2026, 12, 6, 9, 0, 0, 0, waw).Unix() {
		t.Fatal(sc)
	}
}

// TestScheduleDisabled: a disabled schedule never fires; enabling it does not catch up the occurrences missed while
// it was disabled; deleting it keeps its tasks.
func TestScheduleDisabled(t *testing.T) {
	ctx := context.Background()
	co := DefaultCompany
	s, fake, _ := scheduleStore(t, time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), "UTC", co)
	off := false
	in := daily(co, "09:00")
	in.Enabled = &off
	sc, err := s.CreateSchedule(ctx, co, in)
	if err != nil || sc.Enabled || sc.NextAt != 0 {
		t.Fatal(sc, err)
	}
	fake.Advance(3 * 24 * time.Hour)
	if f, _ := s.FireDue(ctx, co, plainBuild); len(f) != 0 {
		t.Fatal("disabled fired", f)
	}
	on := true
	if sc, err = s.UpdateSchedule(ctx, co, "cycle", tasks.ScheduleUpdate{Version: sc.Version, Enabled: &on}); err != nil || sc.NextAt != time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC).Unix() {
		t.Fatal(sc, err)
	}
	if f, _ := s.FireDue(ctx, co, plainBuild); len(f) != 0 {
		t.Fatal("enabling caught up", f)
	}
	fake.Advance(time.Hour)
	if f, _ := s.FireDue(ctx, co, plainBuild); len(f) != 1 {
		t.Fatal("enabled did not fire", f)
	}
	if _, err = s.UpdateSchedule(ctx, co, "cycle", tasks.ScheduleUpdate{Version: sc.Version, Title: new(string)}); !errors.Is(err, ErrInput) {
		t.Fatal("empty title", err)
	}
	if _, err = s.UpdateSchedule(ctx, co, "cycle", tasks.ScheduleUpdate{Version: sc.Version - 1, Enabled: &off}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale version", err)
	}
	if err = s.DeleteSchedule(ctx, co, "cycle"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Schedule(ctx, co, "cycle"); !errors.Is(err, ErrNotFound) || len(scheduledTasks(t, s, co)) != 1 {
		t.Fatal("delete", err)
	}
}

// TestScheduleConcurrentFiring: two Core replicas (two stores on one database) firing the same tick create one task;
// so does a repeated firing of an occurrence already handled.
func TestScheduleConcurrentFiring(t *testing.T) {
	ctx := context.Background()
	co := DefaultCompany
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	s, fake, url := scheduleStore(t, start, "UTC", co)
	if _, err := s.CreateSchedule(ctx, co, daily(co, "09:00")); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Hour)
	replicas := []*Store{s}
	for range 3 {
		other, err := Open(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { other.DB.Close() })
		other.Clock = fake
		replicas = append(replicas, other)
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(replicas))
	for _, r := range replicas {
		wg.Go(func() {
			if _, err := r.FireDue(ctx, co, plainBuild); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if n := len(scheduledTasks(t, s, co)); n != 1 {
		t.Fatal("tasks for one occurrence", n)
	}
	// A firing that read the schedule before the occurrence was handled creates nothing either.
	stale, _ := s.Schedule(ctx, co, "cycle")
	stale.LastOccurrence, stale.LastTaskID = 0, ""
	occ := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	in, _ := plainBuild(stale, occ)
	if _, err := s.fire(ctx, co, stale, occ, in); err != nil && !errors.Is(err, errScheduleMoved) {
		t.Fatal(err)
	}
	if n := len(scheduledTasks(t, s, co)); n != 1 {
		t.Fatal("a stale firing created a task", n)
	}
}

// TestScheduleSkipsAnInvalidOccurrence: an occurrence whose task cannot be created is skipped with its reason and an
// attention feed event; the schedule goes on with the next occurrence.
func TestScheduleSkipsAnInvalidOccurrence(t *testing.T) {
	ctx := context.Background()
	co := DefaultCompany
	s, fake, _ := scheduleStore(t, time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), "UTC", co)
	if _, err := s.CreateSchedule(ctx, co, daily(co, "10:00")); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Hour)
	refuse := func(tasks.Schedule, time.Time) (tasks.Create, error) {
		return tasks.Create{}, fmt.Errorf("%w: assignee \"lead\" is not an agent of the company", ErrInput)
	}
	f, err := s.FireDue(ctx, co, refuse)
	if err != nil || len(f) != 1 || f[0].Error == "" || f[0].Task != "" {
		t.Fatal(f, err)
	}
	sc, _ := s.Schedule(ctx, co, "cycle")
	if !strings.Contains(sc.LastError, "not an agent") || sc.LastTaskID != "" || sc.NextAt != time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).Unix() {
		t.Fatal(sc)
	}
	page, err := s.Feed(ctx, co, FeedFilter{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	attention := false
	for _, it := range page.Items {
		attention = attention || it.Type == "schedule.skipped" && it.Attention
	}
	if !attention {
		t.Fatal("no attention event for the skipped occurrence", page.Items)
	}
	if f, _ = s.FireDue(ctx, co, refuse); len(f) != 0 {
		t.Fatal("a skipped occurrence retried", f)
	}
	fake.Advance(24 * time.Hour)
	if f, _ = s.FireDue(ctx, co, plainBuild); len(f) != 1 || f[0].Task == "" {
		t.Fatal("next occurrence", f)
	}
	if sc, _ = s.Schedule(ctx, co, "cycle"); sc.LastError != "" {
		t.Fatal("error not cleared", sc)
	}
}

// TestScheduleCompanyIsolation: a schedule of one company never creates a task in another, nor is it visible there.
func TestScheduleCompanyIsolation(t *testing.T) {
	ctx := context.Background()
	a, b := "company-a", "company-b"
	s, fake, _ := scheduleStore(t, time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), "UTC", a, b)
	if _, err := s.CreateSchedule(ctx, a, daily(a, "09:00")); err != nil {
		t.Fatal(err)
	}
	// The other company's project is unknown in this one.
	if _, err := s.CreateSchedule(ctx, a, daily(b, "09:00")); !errors.Is(err, ErrNotFound) {
		t.Fatal("schedule on another company's project", err)
	}
	if _, err := s.Schedule(ctx, b, "cycle"); !errors.Is(err, ErrNotFound) {
		t.Fatal("visible in the other company", err)
	}
	fake.Advance(2 * time.Hour)
	if f, _ := s.FireDue(ctx, b, plainBuild); len(f) != 0 {
		t.Fatal("fired in the other company", f)
	}
	if f, _ := s.FireDue(ctx, a, plainBuild); len(f) != 1 {
		t.Fatal("did not fire in its company", f)
	}
	if len(scheduledTasks(t, s, b)) != 0 || len(scheduledTasks(t, s, a)) != 1 {
		t.Fatal("tasks crossed companies")
	}
}

// TestScheduleFollowsTheTimeZone: occurrences are on the company's wall clock; a changed time zone moves the next one.
func TestScheduleFollowsTheTimeZone(t *testing.T) {
	ctx := context.Background()
	co := DefaultCompany
	s, _, _ := scheduleStore(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "UTC", co)
	sc, err := s.CreateSchedule(ctx, co, daily(co, "09:00"))
	if err != nil || sc.NextAt != time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Unix() {
		t.Fatal(sc, err)
	}
	if err = s.SetCompanyTimeZone(ctx, co, "America/New_York"); err != nil {
		t.Fatal(err)
	}
	ny, _ := time.LoadLocation("America/New_York")
	if sc, _ = s.Schedule(ctx, co, "cycle"); sc.NextAt != time.Date(2026, 12, 1, 9, 0, 0, 0, ny).Unix() {
		t.Fatal("next occurrence after the zone change", time.Unix(sc.NextAt, 0).UTC())
	}
	for _, bad := range []tasks.ScheduleCreate{
		{ID: "x", ProjectID: "p-" + co, Assignee: "lead", Title: "t", Recurrence: recurrence.Rule{Kind: "daily", At: "09:00"}},                       // no reviewer
		{ID: "x", ProjectID: "p-" + co, Assignee: "lead", ReviewBy: "owner", Title: "t", Recurrence: recurrence.Rule{Kind: "hourly", EveryHours: 5}}, // bad rule
		{ID: "x", ProjectID: "p-" + co, ReviewBy: "owner", Title: "t", Recurrence: recurrence.Rule{Kind: "daily", At: "09:00"}},                      // no assignee
		{ID: "x", ProjectID: "missing", Assignee: "lead", ReviewBy: "owner", Title: "t", Recurrence: recurrence.Rule{Kind: "daily", At: "09:00"}},
	} {
		if _, err = s.CreateSchedule(ctx, co, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if _, err = s.CreateSchedule(ctx, co, daily(co, "10:00")); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate id", err)
	}
}
