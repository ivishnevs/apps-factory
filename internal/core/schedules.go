package core

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"appfactory/internal/storage"
	"appfactory/internal/tasks"
)

// Recurring tasks (recurring-tasks): owners and members define schedules; Core's tick creates each occurrence's task
// (storage.FireDue). The routes need the member role like task creation (requiredRole); agents reach no schedule
// route (their gateway serves only the agent tools).

func (c *Core) scheduleRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /schedules", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Store.Schedules(r.Context(), c.companyFrom(r), r.URL.Query().Get("project"))
		if v == nil {
			v = []tasks.Schedule{}
		}
		reply(w, v, err)
	})
	m.HandleFunc("GET /schedules/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Store.Schedule(r.Context(), c.companyFrom(r), r.PathValue("id"))
		reply(w, v, err)
	})
	m.HandleFunc("POST /schedules", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.ScheduleCreate
		if !decode(w, r, &p) {
			return
		}
		company := c.companyFrom(r)
		if err := c.checkScheduleTarget(r.Context(), company, p.Assignee, p.ReviewBy); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		v, err := c.Store.CreateSchedule(r.Context(), company, p)
		reply(w, v, err)
	})
	m.HandleFunc("PATCH /schedules/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.ScheduleUpdate
		if !decode(w, r, &p) {
			return
		}
		c.updateSchedule(w, r, p)
	})
	// enable and disable need no version: each sets the state it names.
	for _, action := range []string{"enable", "disable"} {
		on := action == "enable"
		m.HandleFunc("POST /schedules/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			cur, err := c.Store.Schedule(r.Context(), c.companyFrom(r), r.PathValue("id"))
			if err != nil {
				reply(w, nil, err)
				return
			}
			if cur.Enabled == on {
				write(w, cur)
				return
			}
			c.updateSchedule(w, r, tasks.ScheduleUpdate{Version: cur.Version, Enabled: &on})
		})
	}
	m.HandleFunc("DELETE /schedules/{id}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]bool{"ok": true}, c.Store.DeleteSchedule(r.Context(), c.companyFrom(r), r.PathValue("id")))
	})
}

// updateSchedule checks the schedule's assignee and reviewer after the change against the catalog, then saves it.
func (c *Core) updateSchedule(w http.ResponseWriter, r *http.Request, p tasks.ScheduleUpdate) {
	company := c.companyFrom(r)
	cur, err := c.Store.Schedule(r.Context(), company, r.PathValue("id"))
	if err != nil {
		reply(w, nil, err)
		return
	}
	assignee, reviewBy := cur.Assignee, cur.ReviewBy
	if p.Assignee != nil {
		assignee = *p.Assignee
	}
	if p.ReviewBy != nil {
		reviewBy = *p.ReviewBy
	}
	// A disabled schedule creates nothing: disabling one whose agent left the catalog stays possible.
	if p.Enabled == nil || *p.Enabled || p.Assignee != nil || p.ReviewBy != nil {
		if err = c.checkScheduleTarget(r.Context(), company, assignee, reviewBy); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}
	v, err := c.Store.UpdateSchedule(r.Context(), company, r.PathValue("id"), p)
	reply(w, v, err)
}

// checkScheduleTarget: a schedule's assignee is an agent of the company's catalog and its reviewer is required and
// valid as for a ready task (checkReviewBy).
func (c *Core) checkScheduleTarget(ctx context.Context, company, assignee, reviewBy string) error {
	if _, ok := c.cat(company).Agents[assignee]; !ok {
		return fmt.Errorf("assignee %q is not an agent of the company", assignee)
	}
	if reviewBy == "" {
		return fmt.Errorf("%s: set review_by (an agent, owner or member:USER); the review policy suggests review_by %q", ErrReviewerRequired, c.suggestReviewer(company, assignee))
	}
	return c.checkReviewBy(ctx, company, assignee, reviewBy)
}

// fireSchedules creates the tasks of company's due schedule occurrences (Core's tick).
func (c *Core) fireSchedules(ctx context.Context, company string) error {
	fired, err := c.Store.FireDue(ctx, company, func(sc tasks.Schedule, occ time.Time) (tasks.Create, error) {
		return c.scheduledTask(ctx, company, sc, occ)
	})
	for _, f := range fired {
		if f.Error != "" {
			slog.Warn("schedule skipped an occurrence", "company", company, "schedule", f.Schedule, "occurrence", f.Occurrence, "error", f.Error)
		}
	}
	return err
}

// scheduledTask is the task of a schedule's occurrence: its templates rendered with the occurrence's local date,
// created ready by the owner for the schedule's agent and reviewer, checked against the catalog as at creation.
func (c *Core) scheduledTask(ctx context.Context, company string, sc tasks.Schedule, occ time.Time) (tasks.Create, error) {
	if err := c.checkScheduleTarget(ctx, company, sc.Assignee, sc.ReviewBy); err != nil {
		return tasks.Create{}, fmt.Errorf("%w: %v", storage.ErrInput, err)
	}
	date := occ.Format("2006-01-02")
	return tasks.Create{ProjectID: sc.ProjectID, Title: tasks.RenderTemplate(sc.Title, date), Description: tasks.RenderTemplate(sc.Description, date), Priority: sc.Priority,
		Assignee: sc.Assignee, ReviewBy: sc.ReviewBy, CreatedBy: "owner", Ready: true}, nil
}
