package core

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"appfactory/internal/clock"
	"appfactory/internal/config"
	"appfactory/internal/recurrence"
	"appfactory/internal/storage"
	"appfactory/internal/storage/storagetest"
	"appfactory/internal/tasks"
)

// scheduleCore is a Core with a fake clock, the repository's catalog plus a second agent (the reviewer) and a
// project p.
func scheduleCore(t *testing.T) (*Core, *storage.Store, *clock.Fake, func(method, path string, body any) *httptest.ResponseRecorder) {
	t.Helper()
	s, err := storage.Open(storagetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	fake := clock.NewFake(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	s.Clock = fake
	catalog, err := config.LoadCatalog("../..")
	if err != nil {
		t.Fatal(err)
	}
	reviewer := catalog.Agents["demo"]
	reviewer.Metadata.Name = "reviewer"
	catalog.Agents["reviewer"] = reviewer
	c := &Core{Store: s, Agents: catalog.Agents, Skills: catalog.Skills, Token: "owner-secret"}
	if _, err = s.CreateProject(context.Background(), storage.DefaultCompany, tasks.ProjectCreate{ID: "p", Name: "p", Workspace: "/tmp/core-schedules"}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer owner-secret")
		w := httptest.NewRecorder()
		c.Handler().ServeHTTP(w, r)
		return w
	}
	return c, s, fake, call
}

// TestScheduleAPI (recurring-tasks): the owner creates, reads, updates, disables, enables and deletes a schedule;
// the assignee must be an agent and the reviewer is required and checked as for a ready task.
func TestScheduleAPI(t *testing.T) {
	_, _, _, call := scheduleCore(t)
	rule := recurrence.Rule{Kind: "weekly", At: "09:00", Weekdays: []string{"mon", "thu"}}
	base := tasks.ScheduleCreate{ID: "weekly", ProjectID: "p", Assignee: "demo", Title: "Weekly review {{date}}", Recurrence: rule}
	for name, c := range map[string]struct {
		edit func(*tasks.ScheduleCreate)
		want string
	}{
		"no reviewer":      {func(p *tasks.ScheduleCreate) {}, ErrReviewerRequired},
		"unknown reviewer": {func(p *tasks.ScheduleCreate) { p.ReviewBy = "nobody" }, "not an agent, owner or member"},
		"assignee reviews": {func(p *tasks.ScheduleCreate) { p.ReviewBy = "demo" }, "is the assignee"},
		"not a member":     {func(p *tasks.ScheduleCreate) { p.ReviewBy = "member:stranger" }, "not a member"},
		"unknown assignee": {func(p *tasks.ScheduleCreate) { p.Assignee, p.ReviewBy = "ghost", "owner" }, "not an agent of the company"},
		"invalid recurrence": {func(p *tasks.ScheduleCreate) {
			p.ReviewBy, p.Recurrence = "owner", recurrence.Rule{Kind: "hourly", EveryHours: 7}
		}, "every_hours"},
		"unknown project": {func(p *tasks.ScheduleCreate) { p.ReviewBy, p.ProjectID = "owner", "nope" }, "not found"},
		"description too long": {func(p *tasks.ScheduleCreate) {
			p.ReviewBy, p.Description = "owner", strings.Repeat("x", storage.MaxScheduleDescription+1)
		}, "60 KiB"},
	} {
		p := base
		c.edit(&p)
		if w := call("POST", "/schedules", p); w.Code < 400 || !strings.Contains(w.Body.String(), c.want) {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	base.ReviewBy = "reviewer"
	w := call("POST", "/schedules", base)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var sc tasks.Schedule
	_ = json.Unmarshal(w.Body.Bytes(), &sc)
	if !sc.Enabled || sc.Describe != "weekly on mon, thu at 09:00" || sc.NextAt != time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC).Unix() {
		t.Fatal(sc)
	}
	var list []tasks.Schedule
	if w = call("GET", "/schedules?project=p", nil); json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list) != 1 {
		t.Fatal(w.Body.String())
	}
	if w = call("GET", "/schedules?project=other", nil); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatal(w.Body.String())
	}
	bad := "demo"
	if w = call("PATCH", "/schedules/weekly", tasks.ScheduleUpdate{Version: sc.Version, ReviewBy: &bad}); w.Code != 400 {
		t.Fatal("update to the assignee as reviewer", w.Code, w.Body.String())
	}
	title := "Weekly review"
	if w = call("PATCH", "/schedules/weekly", tasks.ScheduleUpdate{Version: sc.Version, Title: &title}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("PATCH", "/schedules/weekly", tasks.ScheduleUpdate{Version: sc.Version, Title: &title}); w.Code != 409 {
		t.Fatal("stale version", w.Code, w.Body.String())
	}
	sc = tasks.Schedule{}
	if w = call("POST", "/schedules/weekly/disable", nil); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &sc) != nil || sc.Enabled || sc.NextAt != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("POST", "/schedules/weekly/disable", nil); w.Code != 200 {
		t.Fatal("disable twice", w.Code)
	}
	if w = call("POST", "/schedules/weekly/enable", nil); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &sc) != nil || !sc.Enabled || sc.NextAt == 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("DELETE", "/schedules/weekly", nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("GET", "/schedules/weekly", nil); w.Code != 404 {
		t.Fatal(w.Code)
	}
}

// TestScheduleTick: Core's tick creates the due occurrence's task READY for the agent with the reviewer; a paused
// agent's task is still created and waits; an earlier open task does not hold the next one back; an agent that left
// the catalog skips the occurrence with the reason.
func TestScheduleTick(t *testing.T) {
	ctx := context.Background()
	c, s, fake, call := scheduleCore(t)
	co := storage.DefaultCompany
	if w := call("POST", "/schedules", tasks.ScheduleCreate{ID: "cycle", ProjectID: "p", Assignee: "demo", ReviewBy: "owner", Title: "Cycle {{date}}", Recurrence: recurrence.Rule{Kind: "hourly", EveryHours: 12, At: "09:00"}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := s.SetPause(ctx, co, storage.Pause{Scope: "agent", Target: "demo", Reason: "test", Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Hour)
	if err := c.fireSchedules(ctx, co); err != nil {
		t.Fatal(err)
	}
	list, _ := s.Tasks(ctx, co, "p", "")
	if len(list) != 1 || list[0].Status != "READY" || list[0].Assignee != "demo" || list[0].ReviewBy != "owner" || list[0].Title != "Cycle 2026-12-01" || list[0].Scheduled == nil {
		t.Fatalf("%+v", list)
	}
	if snap, err := s.TaskSnapshot(ctx, co, list[0].ID); err != nil || c.evaluateIn(co, snap).Reason == tasks.ReasonRunnable {
		t.Fatal("a paused agent's scheduled task runs", err)
	}
	fake.Advance(12 * time.Hour)
	if err := c.fireSchedules(ctx, co); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.Tasks(ctx, co, "p", ""); len(list) != 2 {
		t.Fatal("the open previous task held the next one back", len(list))
	}
	delete(c.Agents, "demo")
	fake.Advance(12 * time.Hour)
	if err := c.fireSchedules(ctx, co); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Schedule(ctx, co, "cycle")
	if list, _ = s.Tasks(ctx, co, "p", ""); len(list) != 2 || !strings.Contains(sc.LastError, "not an agent") {
		t.Fatal(len(list), sc)
	}
}

// TestScheduleTickCompanyIsolation: each company's schedules fire with its own catalog, into its own projects.
func TestScheduleTickCompanyIsolation(t *testing.T) {
	ctx := context.Background()
	c, s, fake, _ := scheduleCore(t)
	other := "other-co"
	if err := s.CreateCompany(ctx, other, "Other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, other, tasks.ProjectCreate{ID: "q", Name: "q", Workspace: "/tmp/core-schedules-q"}); err != nil {
		t.Fatal(err)
	}
	c.catalogs = map[string]*storedCatalog{other: {version: 1, catalog: &config.Catalog{Agents: c.Agents, Skills: c.Skills}}}
	if _, err := s.CreateSchedule(ctx, other, tasks.ScheduleCreate{ID: "cycle", ProjectID: "q", Assignee: "demo", ReviewBy: "owner", Title: "Other cycle", Recurrence: recurrence.Rule{Kind: "daily", At: "09:00"}}); err != nil {
		t.Fatal(err)
	}
	fake.Advance(2 * time.Hour)
	for _, co := range c.companies() {
		if err := c.fireSchedules(ctx, co); err != nil {
			t.Fatal(co, err)
		}
	}
	mine, _ := s.Tasks(ctx, storage.DefaultCompany, "", "")
	theirs, _ := s.Tasks(ctx, other, "", "")
	if len(mine) != 0 || len(theirs) != 1 || theirs[0].ProjectID != "q" {
		t.Fatal(len(mine), len(theirs))
	}
	if _, err := s.Schedule(ctx, storage.DefaultCompany, "cycle"); err == nil {
		t.Fatal("another company's schedule visible")
	}
}
