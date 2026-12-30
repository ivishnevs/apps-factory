package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"appfactory/internal/approvals"
	"appfactory/internal/tasks"
)

// Waits are parks and derived reasons, not stored state (trigger-log-scheduling D2): a task waiting for the
// answer to its blocking question has an active ask park, one held by a recovery escalation (retries or
// budget exhausted, no exit, inspection, a diverged workspace) its escalation park, one waiting for artifact
// approvals has unapproved required artifacts, and its stored status stays READY. Reads present the compatibility view: status
// BLOCKED with block_reason, and wait_message_id while the question is open.

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// askPark is the question an open task waits for (the ref of its active ask park), "" when none.
func askPark(ctx context.Context, q querier, company, task string) (string, error) {
	var ref string
	err := q.QueryRowContext(ctx, "SELECT ref_id FROM task_parks WHERE company_id=? AND task_id=? AND kind='ask' AND status='active' ORDER BY created_at,id LIMIT 1", company, task).Scan(&ref)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return ref, err
}

// runAsked reports whether run asked a blocking question (an ask park it created, answered or not).
func runAsked(ctx context.Context, tx *Tx, run string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM task_parks WHERE company_id=? AND kind='ask' AND run_id=?", tx.company, run).Scan(&n)
	return n > 0, err
}

// presentTask derives the compatibility view of a stored task in place, with its duplicate warnings.
func presentTask(ctx context.Context, q querier, company string, t *tasks.Task) error {
	if err := presentState(ctx, q, company, t); err != nil {
		return err
	}
	if err := presentWaitCycles(ctx, q, company, []*tasks.Task{t}); err != nil {
		return err
	}
	return presentDuplicates(ctx, q, company, []*tasks.Task{t})
}

// waitCyclesSQL takes the ids as an array: the planner then reads a few tasks' triggers by index. It scans the whole
// trigger log when they come from a subquery.
const waitCyclesSQL = `SELECT task_id,max(created_at) FROM task_triggers
 WHERE company_id=? AND kind=? AND task_id=ANY(?) GROUP BY task_id`

// presentWaitCycles sets WaitCycleAt on the open tasks the stall sweep woke out of a wait cycle, in one query.
func presentWaitCycles(ctx context.Context, q querier, company string, ts []*tasks.Task) error {
	ids := []string{}
	byID := map[string][]*tasks.Task{}
	for _, t := range ts {
		t.WaitCycleAt = 0
		if t.Status == "DONE" || t.Status == "CANCELLED" {
			continue
		}
		if _, ok := byID[t.ID]; !ok {
			ids = append(ids, t.ID)
		}
		byID[t.ID] = append(byID[t.ID], t)
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, waitCyclesSQL, company, WaitCycleReason, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var at int64
		if err = rows.Scan(&id, &at); err != nil {
			return err
		}
		for _, t := range byID[id] {
			t.WaitCycleAt = at
		}
	}
	return rows.Err()
}

// presentState derives the presented status, block reason, open question and pause of a stored task.
func presentState(ctx context.Context, q querier, company string, t *tasks.Task) error {
	if t.Status == "DONE" || t.Status == "CANCELLED" {
		return nil
	}
	if p, err := taskPause(ctx, q, company, t.ID); err != nil {
		return err
	} else if p != nil {
		t.PausedBy = p.Actor
	}
	ref, err := askPark(ctx, q, company, t.ID)
	if err != nil {
		return err
	}
	t.WaitMessageID = ref
	if t.Status != "READY" {
		return nil
	}
	if ref != "" {
		t.Status, t.BlockReason = "BLOCKED", "message: waiting for answer"
		return nil
	}
	// A recovery escalation (reliable-recovery: FAILED is retired) holds the task behind its park.
	var held string
	err = q.QueryRowContext(ctx, `SELECT p.reason FROM task_parks p JOIN escalations e ON e.company_id=p.company_id AND e.message_id=p.ref_id
 WHERE p.company_id=? AND p.task_id=? AND p.kind='escalation' AND p.status='active' AND e.status='open'
 AND e.reason IN ('retries_exhausted','budget_exhausted','no_exit','inspect','workspace_diverged','session_lost') ORDER BY p.created_at,p.id LIMIT 1`, company, t.ID).Scan(&held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if held != "" {
		t.Status, t.BlockReason = "BLOCKED", "escalation: "+held
		return nil
	}
	for _, a := range t.RequiredArtifacts {
		ap, err := getDoc[approvals.Approval](ctx, q, artifactApprovalQuery, artifactApprovalArgs(company, t.ProjectID, a.ID, a.Version)...)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err != nil || !versionApproved(ap, a) {
			t.Status, t.BlockReason = "BLOCKED", fmt.Sprintf("artifact: waiting for owner approval of %s@%s", a.ID, a.Version)
			return nil
		}
	}
	return nil
}

func presentTasks(ctx context.Context, q querier, company string, ts []tasks.Task) error {
	ptrs := make([]*tasks.Task, len(ts))
	for i := range ts {
		if err := presentState(ctx, q, company, &ts[i]); err != nil {
			return err
		}
		ptrs[i] = &ts[i]
	}
	if err := presentWaitCycles(ctx, q, company, ptrs); err != nil {
		return err
	}
	return presentDuplicates(ctx, q, company, ptrs)
}
