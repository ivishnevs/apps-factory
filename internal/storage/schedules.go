package storage

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"appfactory/internal/protocol"
	"appfactory/internal/recurrence"
	"appfactory/internal/tasks"
)

// Schedules (recurring-tasks): a schedule creates a READY task for its assignee at every occurrence of its
// recurrence, on the company time zone's wall clock. Core's tick calls FireDue for each company it serves; the task
// is created with request_id sched:<schedule>:<occurrence> in the company's transaction, so two Core replicas, a
// retried tick or a restart never create two tasks for one occurrence. After downtime only the latest missed
// occurrence is created. An open task of an earlier occurrence never holds the next one back.

// MaxScheduleDescription bounds a schedule's description template, leaving room in the task's description for the
// occurrence note Core appends.
const MaxScheduleDescription = 60 * 1024

// errScheduleMoved: the schedule changed (or the occurrence was handled) since FireDue read it; the next tick
// reconsiders it.
var errScheduleMoved = errors.New("schedule moved")

// companyLocation is the company's time zone (UTC when unset or unknown).
func companyLocation(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, company string) (*time.Location, error) {
	var zone string
	if err := q.QueryRowContext(ctx, "SELECT time_zone FROM companies WHERE id=?", company).Scan(&zone); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	return loc, nil
}

// scheduleAfter is the instant after which the schedule's next occurrence lies.
func scheduleAfter(sc tasks.Schedule) time.Time {
	return time.Unix(max(sc.LastOccurrence, sc.ActiveSince), 0)
}

// setNext sets the schedule's next occurrence (0 while disabled) and its description in words.
func setNext(sc *tasks.Schedule, loc *time.Location) {
	sc.Describe = sc.Recurrence.String()
	sc.NextAt = 0
	if sc.Enabled {
		sc.NextAt = recurrence.Next(sc.Recurrence, scheduleAfter(*sc), loc).Unix()
	}
}

func validSchedule(sc tasks.Schedule) error {
	if !entityName.MatchString(sc.ID) {
		return inputError("schedule id: letters, digits, '_' or '-' (at most 96), starting with a letter or digit")
	}
	if strings.TrimSpace(sc.Title) == "" || len(sc.Title) > 1000 {
		return inputError("schedule title required (at most 1000 bytes)")
	}
	if len(sc.Description) > MaxScheduleDescription {
		return inputError("schedule description up to 60 KiB")
	}
	if sc.Priority < -1000 || sc.Priority > 1000 {
		return inputError("priority -1000..1000")
	}
	if strings.TrimSpace(sc.Assignee) == "" {
		return inputError("assignee required")
	}
	if strings.TrimSpace(sc.ReviewBy) == "" {
		return inputError("review_by required: a scheduled task is created ready, and a ready task names its reviewer")
	}
	if err := sc.Recurrence.Validate(); err != nil {
		return inputError(err.Error())
	}
	return nil
}

func saveSchedule(ctx context.Context, tx *Tx, sc tasks.Schedule, insert bool) error {
	b, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	if insert {
		_, err = tx.ExecContext(ctx, "INSERT INTO schedules(company_id,id,project_id,enabled,next_at,body,created_at) VALUES(?,?,?,?,?,?,?)", tx.company, sc.ID, sc.ProjectID, sc.Enabled, sc.NextAt, b, sc.CreatedAt)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE schedules SET enabled=?,next_at=?,body=? WHERE company_id=? AND id=?", sc.Enabled, sc.NextAt, b, tx.company, sc.ID)
	}
	return err
}

func scheduleTx(ctx context.Context, tx *Tx, id string) (tasks.Schedule, error) {
	return getDoc[tasks.Schedule](ctx, tx, "SELECT body FROM schedules WHERE company_id=? AND id=? FOR UPDATE", tx.company, id)
}

// Schedules lists the company's schedules, of one project when project is set.
func (s *Store) Schedules(ctx context.Context, company, project string) ([]tasks.Schedule, error) {
	if project != "" {
		return listDocs[tasks.Schedule](ctx, s.DB, "SELECT body FROM schedules WHERE company_id=? AND project_id=? ORDER BY id", company, project)
	}
	return listDocs[tasks.Schedule](ctx, s.DB, "SELECT body FROM schedules WHERE company_id=? ORDER BY id", company)
}

// Schedule is one schedule of the company.
func (s *Store) Schedule(ctx context.Context, company, id string) (tasks.Schedule, error) {
	return getDoc[tasks.Schedule](ctx, s.DB, "SELECT body FROM schedules WHERE company_id=? AND id=?", company, id)
}

// CreateSchedule creates a schedule (enabled unless in.Enabled is false). Its first occurrence is the first after
// now. Core checks the assignee and the reviewer against the catalog first.
func (s *Store) CreateSchedule(ctx context.Context, company string, in tasks.ScheduleCreate) (tasks.Schedule, error) {
	return mutate(ctx, s, company, "schedule.create", in.RequestID, in, func(tx *Tx) (tasks.Schedule, error) {
		now := tx.now().Unix()
		sc := tasks.Schedule{ID: cmp.Or(in.ID, protocol.ID()), ProjectID: in.ProjectID, Assignee: strings.TrimSpace(in.Assignee), Title: in.Title, Description: in.Description, Priority: in.Priority,
			ReviewBy: strings.TrimSpace(in.ReviewBy), Recurrence: in.Recurrence.Normalize(), Enabled: in.Enabled == nil || *in.Enabled, CreatedBy: "owner", CreatedByPerson: personName(ctx),
			CreatedAt: now, UpdatedAt: now, ActiveSince: now, Version: 1}
		if err := validSchedule(sc); err != nil {
			return sc, err
		}
		if _, err := projectTx(ctx, tx, sc.ProjectID); err != nil {
			return sc, err
		}
		if err := checkTeam(ctx, tx, sc.ProjectID, sc.Assignee); err != nil {
			return sc, err
		}
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM schedules WHERE company_id=? AND id=?", tx.company, sc.ID).Scan(&exists); err != nil {
			return sc, err
		}
		if exists > 0 {
			return sc, conflictError("schedule " + sc.ID + " already exists")
		}
		loc, err := companyLocation(ctx, tx, tx.company)
		if err != nil {
			return sc, err
		}
		setNext(&sc, loc)
		if err = saveSchedule(ctx, tx, sc, true); err != nil {
			return sc, err
		}
		return sc, entityEventNote(ctx, tx, "schedule.created", sc.ProjectID, sc.ID, sc, "schedule "+sc.ID+" created: "+sc.Describe)
	})
}

// UpdateSchedule changes a schedule at in.Version. A changed recurrence, or enabling it, starts from now: no
// occurrence before the change fires.
func (s *Store) UpdateSchedule(ctx context.Context, company, id string, in tasks.ScheduleUpdate) (tasks.Schedule, error) {
	return mutate(ctx, s, company, "schedule.update", "", in, func(tx *Tx) (tasks.Schedule, error) {
		sc, err := scheduleTx(ctx, tx, id)
		if err != nil {
			return sc, err
		}
		if in.Version != sc.Version {
			return sc, fmt.Errorf("%w: schedule %s is at version %d", ErrConflict, id, sc.Version)
		}
		now := tx.now().Unix()
		if in.Assignee != nil {
			sc.Assignee = strings.TrimSpace(*in.Assignee)
		}
		if in.Title != nil {
			sc.Title = *in.Title
		}
		if in.Description != nil {
			sc.Description = *in.Description
		}
		if in.Priority != nil {
			sc.Priority = *in.Priority
		}
		if in.ReviewBy != nil {
			sc.ReviewBy = strings.TrimSpace(*in.ReviewBy)
		}
		if in.Recurrence != nil {
			if r := in.Recurrence.Normalize(); r.String() != sc.Recurrence.String() || r.Kind != sc.Recurrence.Kind {
				sc.Recurrence, sc.ActiveSince = r, now
			}
		}
		if in.Enabled != nil && *in.Enabled != sc.Enabled {
			sc.Enabled = *in.Enabled
			if sc.Enabled {
				sc.ActiveSince = now
			}
		}
		if err = validSchedule(sc); err != nil {
			return sc, err
		}
		if err = checkTeam(ctx, tx, sc.ProjectID, sc.Assignee); err != nil {
			return sc, err
		}
		loc, err := companyLocation(ctx, tx, tx.company)
		if err != nil {
			return sc, err
		}
		sc.Version++
		sc.UpdatedAt = now
		setNext(&sc, loc)
		if err = saveSchedule(ctx, tx, sc, false); err != nil {
			return sc, err
		}
		note := "schedule " + sc.ID + " updated"
		if in.Enabled != nil {
			note = map[bool]string{true: "schedule " + sc.ID + " enabled", false: "schedule " + sc.ID + " disabled"}[sc.Enabled]
		}
		return sc, entityEventNote(ctx, tx, "schedule.updated", sc.ProjectID, sc.ID, sc, note)
	})
}

// DeleteSchedule deletes a schedule; the tasks it created stay.
func (s *Store) DeleteSchedule(ctx context.Context, company, id string) error {
	_, err := mutate(ctx, s, company, "schedule.delete", "", id, func(tx *Tx) (bool, error) {
		sc, err := scheduleTx(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM schedules WHERE company_id=? AND id=?", tx.company, id); err != nil {
			return false, err
		}
		return true, entityEventNote(ctx, tx, "schedule.deleted", sc.ProjectID, sc.ID, sc, "schedule "+sc.ID+" deleted")
	})
	return err
}

// rescheduleTx recomputes the next occurrence of the company's enabled schedules (after its time zone changed).
func rescheduleTx(ctx context.Context, tx *Tx) error {
	list, err := listDocs[tasks.Schedule](ctx, tx, "SELECT body FROM schedules WHERE company_id=? AND enabled=1 ORDER BY id FOR UPDATE", tx.company)
	if err != nil {
		return err
	}
	loc, err := companyLocation(ctx, tx, tx.company)
	if err != nil {
		return err
	}
	for _, sc := range list {
		setNext(&sc, loc)
		if err = saveSchedule(ctx, tx, sc, false); err != nil {
			return err
		}
	}
	return nil
}

// Fired is one schedule occurrence FireDue handled: the task created for it, or the error it was skipped with.
type Fired struct {
	Schedule   string `json:"schedule"`
	Occurrence int64  `json:"occurrence"`
	Task       string `json:"task,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ScheduledTask builds the task of a schedule's occurrence (occurrence in the company's time zone); an error skips
// the occurrence with that reason (an assignee or reviewer no longer valid).
type ScheduledTask func(sc tasks.Schedule, occurrence time.Time) (tasks.Create, error)

// FireDue creates the task of every due enabled schedule of the company: one task for the latest occurrence not yet
// handled (catch-up never creates more than one), created READY with request_id sched:<id>:<occurrence>, linked to
// the previous occurrence's task. A schedule whose task cannot be created skips that occurrence with the reason
// (LastError, and an attention feed event schedule.skipped) and goes on with the next one.
func (s *Store) FireDue(ctx context.Context, company string, build ScheduledTask) ([]Fired, error) {
	now := s.Now()
	due, err := listDocs[tasks.Schedule](ctx, s.DB, "SELECT body FROM schedules WHERE company_id=? AND enabled=1 AND next_at<=? ORDER BY next_at,id", company, now.Unix())
	if err != nil || len(due) == 0 {
		return nil, err
	}
	loc, err := companyLocation(ctx, s.DB, company)
	if err != nil {
		return nil, err
	}
	var out []Fired
	for _, sc := range due {
		occ, ok := recurrence.Latest(sc.Recurrence, scheduleAfter(sc), now, loc)
		if !ok {
			// next_at was stale (the time zone changed under it): recompute it.
			if err = s.scheduleSettle(ctx, company, sc, 0, ""); err != nil && !errors.Is(err, errScheduleMoved) {
				return out, err
			}
			continue
		}
		f := Fired{Schedule: sc.ID, Occurrence: occ.Unix()}
		in, berr := build(sc, occ.In(loc))
		if berr == nil {
			var t tasks.Task
			t, berr = s.fire(ctx, company, sc, occ.In(loc), in)
			switch {
			case berr == nil:
				f.Task = t.ID
				out = append(out, f)
				continue
			case errors.Is(berr, errScheduleMoved), berr == ErrConflict:
				continue // another firing handled it, or the schedule changed: the next tick sees the new state
			case !errors.Is(berr, ErrInput) && !errors.Is(berr, ErrNotFound) && !errors.Is(berr, ErrConflict) && !errors.Is(berr, ErrForbidden):
				return out, berr
			}
		}
		f.Error = berr.Error()
		if err = s.scheduleSettle(ctx, company, sc, occ.Unix(), f.Error); err != nil && !errors.Is(err, errScheduleMoved) {
			return out, err
		}
		out = append(out, f)
	}
	return out, nil
}

// fire creates the occurrence's task and advances the schedule in one company transaction.
func (s *Store) fire(ctx context.Context, company string, read tasks.Schedule, occ time.Time, in tasks.Create) (tasks.Task, error) {
	in.RequestID = fmt.Sprintf("sched:%s:%d", read.ID, occ.Unix())
	in.Ready = true
	ctx = WithPerson(ctx, Person{Name: read.CreatedByPerson})
	return mutate(ctx, s, company, "task.create", in.RequestID, in, func(tx *Tx) (tasks.Task, error) {
		sc, err := scheduleTx(ctx, tx, read.ID)
		if errors.Is(err, ErrNotFound) {
			return tasks.Task{}, errScheduleMoved
		}
		if err != nil {
			return tasks.Task{}, err
		}
		if sc.Version != read.Version || !sc.Enabled || !occ.After(scheduleAfter(sc)) {
			return tasks.Task{}, errScheduleMoved
		}
		in.Scheduled = &tasks.Scheduled{ScheduleID: sc.ID, Occurrence: occ.Unix(), PreviousTaskID: sc.LastTaskID}
		in.Description = strings.TrimRight(in.Description, "\n") + occurrenceNote(ctx, tx, sc, occ)
		t, err := createTaskTx(ctx, tx, in)
		if err != nil {
			return t, err
		}
		sc.LastOccurrence, sc.LastTaskID, sc.LastError = occ.Unix(), t.ID, ""
		setNext(&sc, occ.Location())
		return t, saveSchedule(ctx, tx, sc, false)
	})
}

// occurrenceNote is appended to a scheduled task's description: the schedule, the occurrence, and the previous
// occurrence's task with its status now, so the agent can read yesterday's result.
func occurrenceNote(ctx context.Context, tx *Tx, sc tasks.Schedule, occ time.Time) string {
	var b strings.Builder
	b.WriteString("\n\n---\n")
	fmt.Fprintf(&b, "Recurring task: schedule %s (%s, %s), occurrence %s.\n", sc.ID, sc.Recurrence.String(), occ.Location(), occ.Format("2006-01-02 15:04 MST"))
	if sc.LastTaskID == "" {
		b.WriteString("This is the schedule's first task.")
		return b.String()
	}
	prev, err := taskTx(ctx, tx, sc.LastTaskID)
	if err != nil {
		fmt.Fprintf(&b, "Previous occurrence's task: %s.", sc.LastTaskID)
		return b.String()
	}
	fmt.Fprintf(&b, "Previous occurrence's task: %s (%q, status %s); read its result and comments before you start.", prev.ID, prev.Title, prev.Status)
	if prev.Status != "DONE" && prev.Status != "CANCELLED" {
		b.WriteString(" It is still open: it does not hold this one back; decide whether this cycle continues it.")
	}
	return b.String()
}

// scheduleSettle records a skipped occurrence (occ > 0, with reason) or recomputes the next occurrence (occ 0),
// unless the schedule changed since it was read.
func (s *Store) scheduleSettle(ctx context.Context, company string, read tasks.Schedule, occ int64, reason string) error {
	_, err := mutate(ctx, s, company, "schedule.settle", "", read.ID, func(tx *Tx) (bool, error) {
		sc, err := scheduleTx(ctx, tx, read.ID)
		if errors.Is(err, ErrNotFound) {
			return false, errScheduleMoved
		}
		if err != nil {
			return false, err
		}
		if sc.Version != read.Version || !sc.Enabled || occ > 0 && occ <= scheduleAfter(sc).Unix() {
			return false, errScheduleMoved
		}
		loc, err := companyLocation(ctx, tx, tx.company)
		if err != nil {
			return false, err
		}
		if occ > 0 {
			sc.LastOccurrence, sc.LastError = occ, reason
		}
		setNext(&sc, loc)
		if err = saveSchedule(ctx, tx, sc, false); err != nil {
			return false, err
		}
		if occ == 0 {
			return true, nil
		}
		return true, entityEventNote(ctx, tx, "schedule.skipped", sc.ProjectID, sc.ID, sc, fmt.Sprintf("schedule %s skipped its occurrence of %s: %s", sc.ID, time.Unix(occ, 0).In(loc).Format("2006-01-02 15:04 MST"), reason))
	})
	return err
}
