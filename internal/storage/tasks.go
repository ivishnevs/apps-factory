package storage

import (
	"appfactory/internal/closedset"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"appfactory/internal/artifacts"
	"appfactory/internal/messaging"
	"appfactory/internal/protocol"
	"appfactory/internal/tasks"
)

var entityName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,95}$`)

func inputError(message string) error { return fmt.Errorf("%w: %s", ErrInput, message) }
func getDoc[T any](ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, query string, args ...any) (T, error) {
	var v T
	var b []byte
	err := q.QueryRowContext(ctx, query, args...).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return v, ErrNotFound
	}
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(b, &v)
	return v, err
}
func mutate[T any](ctx context.Context, s *Store, company, scope, key string, input any, fn func(*Tx) (T, error)) (T, error) {
	var zero T
	if len(key) > 128 {
		return zero, inputError("request_id exceeds 128 characters")
	}
	tx, err := s.begin(ctx, company)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	b, err := json.Marshal(input)
	if err != nil {
		return zero, err
	}
	hash := sha256.Sum256(b)
	fingerprint := hex.EncodeToString(hash[:])
	if key != "" {
		var old string
		var response []byte
		err = tx.QueryRowContext(ctx, "SELECT fingerprint,response FROM mutation_results WHERE company_id=? AND scope=? AND request_id=?", company, scope, key).Scan(&old, &response)
		if err == nil {
			if old != fingerprint {
				return zero, ErrConflict
			}
			err = json.Unmarshal(response, &zero)
			return zero, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return zero, err
		}
	}
	v, err := fn(tx)
	if err != nil {
		return zero, constraint(err)
	}
	if t, ok := any(&v).(*tasks.Task); ok {
		if err = presentTask(ctx, tx, company, t); err != nil {
			return zero, err
		}
	}
	if key != "" {
		response, err := json.Marshal(v)
		if err != nil {
			return zero, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO mutation_results VALUES(?,?,?,?,?)", company, scope, key, fingerprint, response); err != nil {
			return zero, err
		}
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return v, nil
}
func entityEvent(ctx context.Context, tx *Tx, kind, project, id string, v any) error {
	return entityEventNote(ctx, tx, kind, project, id, v, "")
}

// entityEventNote records an entity event whose feed row carries note as its summary (when not empty).
func entityEventNote(ctx context.Context, tx *Tx, kind, project, id string, v any, note string) error {
	e := protocol.Wrap(kind, id, "", v)
	e.At = tx.now().UTC() // Core time comes from the store's clock
	var state map[string]json.RawMessage
	if err := json.Unmarshal(e.Payload, &state); err != nil {
		return err
	}
	if strings.HasPrefix(kind, "message.") {
		var conversation string
		if err := json.Unmarshal(state["conversation_id"], &conversation); err != nil {
			return err
		}
		e.CorrelationID = conversation
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO entity_events(id,project_id,entity_id,body,company_id) VALUES(?,?,?,?,?)", e.ID, project, id, b, tx.company); err != nil {
		return err
	}
	row := feedRow(e, project, id, state)
	if note != "" {
		row.Summary = note
	}
	return feed(ctx, tx, row)
}
func (s *Store) Project(ctx context.Context, company, id string) (tasks.Project, error) {
	return getDoc[tasks.Project](ctx, s.DB, "SELECT body FROM projects WHERE company_id=? AND id=?", company, id)
}
func projectTx(ctx context.Context, tx *Tx, id string) (tasks.Project, error) {
	return getDoc[tasks.Project](ctx, tx, "SELECT body FROM projects WHERE company_id=? AND id=?", tx.company, id)
}
func (s *Store) Projects(ctx context.Context, company string) ([]tasks.Project, error) {
	return listDocs[tasks.Project](ctx, s.DB, "SELECT body FROM projects WHERE company_id=? ORDER BY id", company)
}
func (s *Store) CreateProject(ctx context.Context, company string, in tasks.ProjectCreate) (tasks.Project, error) {
	return mutate(ctx, s, company, "project.create", in.RequestID, in, func(tx *Tx) (tasks.Project, error) {
		p := tasks.Project{ID: in.ID, Name: in.Name, Team: in.Team, Description: in.Description, RepoURL: in.RepoURL, DefaultBranch: in.DefaultBranch, ReviewAfterConflicts: in.ReviewAfterConflicts, Rules: in.Rules, Version: 1, CreatedAt: tx.now().Unix(), UpdatedAt: tx.now().Unix(),
			CreatedBy: cmp.Or(in.CreatedBy, "owner"), ApprovalID: in.ApprovalID}
		if in.Workspace != "" {
			p.Workspace = filepath.Clean(in.Workspace)
		}
		if err := projectRepo(&p, in); err != nil {
			return p, err
		}
		if err := validReviewPolicy(p.ReviewAfterConflicts); err != nil {
			return p, err
		}
		if err := tasks.ValidateRequirements(in.Requires); err != nil {
			return p, inputError(err.Error())
		}
		p.Requires = in.Requires
		if len(p.Rules) > MaxRules {
			return p, inputError("rules up to 8 KiB")
		}
		if err := validRepo(p.RepoURL, p.DefaultBranch); err != nil {
			return p, err
		}
		if !entityName.MatchString(p.ID) {
			return p, inputError("project id: letters, digits, '_' or '-' (at most 96), starting with a letter or digit")
		}
		if strings.TrimSpace(p.Name) == "" {
			return p, inputError("project name required")
		}
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM projects WHERE id=?", p.ID).Scan(&exists); err != nil {
			return p, err
		}
		if exists > 0 {
			return p, fmt.Errorf("%w: project %s already exists", ErrConflict, p.ID)
		}
		if p.Workspace != "" {
			var other string
			err := tx.QueryRowContext(ctx, "SELECT id FROM projects WHERE company_id=? AND workspace=?", tx.company, p.Workspace).Scan(&other)
			if err == nil {
				return p, fmt.Errorf("%w: workspace %s belongs to project %s", ErrConflict, p.Workspace, other)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return p, err
			}
		}
		b, _ := json.Marshal(p)
		if _, err := tx.ExecContext(ctx, "INSERT INTO projects(id,workspace,version,body,company_id) VALUES(?,?,?,?,?)", p.ID, p.Workspace, p.Version, b, tx.company); err != nil {
			return p, err
		}
		return p, entityEventNote(ctx, tx, "project.created", p.ID, p.ID, p, createdNote(p))
	})
}

// projectRepo checks the repository fields of a new project and sets its repo mode and setup
// (project-creation D1): without repo_mode, a workspace keeps today's behaviour (no onboarding), neither
// workspace nor repo_url means a local repository; local and github create the repository, so they take no
// workspace or repo_url; existing needs one of them. Audit is for repositories that exist.
func projectRepo(p *tasks.Project, in tasks.ProjectCreate) error {
	if in.Workspace != "" && !filepath.IsAbs(in.Workspace) {
		return inputError("workspace must be an absolute path on the node")
	}
	mode := in.RepoMode
	if mode == "" {
		switch {
		case in.Workspace == "" && in.RepoURL == "":
			mode = tasks.RepoLocal
		case in.Workspace == "" || in.Audit:
			mode = tasks.RepoExisting // a repo_url alone is cloned by the node; an audit needs the onboarding
		default:
			return nil // an existing workspace as before: ready at once, no onboarding
		}
	}
	switch mode {
	case tasks.RepoLocal, tasks.RepoGitHub:
		if in.Workspace != "" || in.RepoURL != "" || in.DefaultBranch != "" {
			return inputError("repo_mode " + mode + " creates the repository: leave workspace, repo_url and default_branch empty (or use repo_mode existing)")
		}
		if in.Audit {
			return inputError("audit is for an existing repository (repo_mode existing)")
		}
	case tasks.RepoExisting:
		if in.Workspace == "" && in.RepoURL == "" {
			return inputError("repo_mode existing needs workspace (an absolute path on the node) or repo_url")
		}
	default:
		return inputError("repo_mode must be local, github or existing")
	}
	p.RepoMode = mode
	p.Setup = &tasks.ProjectSetup{State: tasks.SetupPending, Audit: in.Audit}
	return nil
}

// createdNote is the feed summary of a project's creation: who asked, who approved, the repository.
func createdNote(p tasks.Project) string {
	note := "project " + p.ID + " created by " + p.CreatedBy
	if p.ApprovalID != "" {
		note += ", approved by the owner (approval " + p.ApprovalID + ")"
	}
	switch p.RepoMode {
	case tasks.RepoLocal:
		note += "; repository: new local git repository, created on the node when the first task runs"
	case tasks.RepoGitHub:
		note += "; repository: new private GitHub repository, created through the node's gh when the first task runs"
	case tasks.RepoExisting:
		note += "; repository: existing " + cmp.Or(p.Workspace, p.RepoURL) + ", onboarded on the node before the first task"
		if p.Setup != nil && p.Setup.Audit {
			note += " (audit first)"
		}
	default:
		note += "; workspace " + p.Workspace
	}
	return note
}
func (s *Store) UpdateProject(ctx context.Context, company, id string, in tasks.ProjectUpdate) (tasks.Project, error) {
	return mutate(ctx, s, company, "project.update:"+id, in.RequestID, in, func(tx *Tx) (tasks.Project, error) {
		p, err := projectTx(ctx, tx, id)
		if err != nil {
			return p, err
		}
		if p.Version != in.Version {
			return p, ErrConflict
		}
		if strings.TrimSpace(in.Name) == "" {
			return p, inputError("project name required")
		}
		p.Name = in.Name
		p.Description = in.Description
		if in.RepoURL != nil {
			p.RepoURL = *in.RepoURL
		}
		if in.DefaultBranch != nil {
			p.DefaultBranch = *in.DefaultBranch
		}
		if in.ReviewCarry != nil {
			if len(*in.ReviewCarry) > tasks.MaxReviewCarry {
				return p, inputError(fmt.Sprintf("review_carry: at most %d directories", tasks.MaxReviewCarry))
			}
			for _, c := range *in.ReviewCarry {
				if err := tasks.ValidReviewCarry(c); err != nil {
					return p, inputError(err.Error())
				}
			}
			p.ReviewCarry = append([]string(nil), *in.ReviewCarry...)
		}
		if in.ArtifactRetentionDays != nil {
			if err = s.validRetention(*in.ArtifactRetentionDays); err != nil {
				return p, err
			}
			p.ArtifactRetentionDays = *in.ArtifactRetentionDays
		}
		if in.Rules != nil {
			if len(*in.Rules) > MaxRules {
				return p, inputError("rules up to 8 KiB")
			}
			p.Rules = *in.Rules
		}
		if in.Direction != nil {
			if len(*in.Direction) > MaxRules {
				return p, inputError("direction up to 8 KiB")
			}
			p.Direction = *in.Direction
		}
		if in.Approvals != nil {
			if err = in.Approvals.Validate(); err != nil {
				return p, inputError(err.Error())
			}
			p.Approvals = *in.Approvals
		}
		if in.Archived != nil {
			if *in.Archived && !p.Archived {
				var live int
				if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE company_id=? AND project_id=? AND status NOT IN ('DONE','CANCELLED','BACKLOG') AND COALESCE(body->>'kind','')<>'conversation'", tx.company, id).Scan(&live); err != nil {
					return p, err
				}
				if live > 0 {
					return p, fmt.Errorf("%w: project %s has %d tasks in work: finish, cancel or move them to the backlog before archiving it", ErrConflict, id, live)
				}
			}
			p.Archived = *in.Archived
		}
		if in.ReviewAfterConflicts != nil {
			if err = validReviewPolicy(*in.ReviewAfterConflicts); err != nil {
				return p, err
			}
			p.ReviewAfterConflicts = *in.ReviewAfterConflicts
		}
		if in.Requires != nil {
			if err = tasks.ValidateRequirements(*in.Requires); err != nil {
				return p, inputError(err.Error())
			}
			p.Requires = *in.Requires
		}
		if in.Team != nil && *in.Team != p.Team {
			var live int
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE company_id=? AND project_id=? AND status NOT IN ('DONE','CANCELLED') AND COALESCE(body->>'kind','')<>'conversation'", tx.company, id).Scan(&live); err != nil {
				return p, err
			}
			if live > 0 {
				return p, fmt.Errorf("%w: project %s has %d live tasks: finish or cancel them before moving it to team %s", ErrConflict, id, live, *in.Team)
			}
			p.Team = *in.Team
		}
		if err = validRepo(p.RepoURL, p.DefaultBranch); err != nil {
			return p, err
		}
		p.Version++
		p.UpdatedAt = tx.now().Unix()
		b, _ := json.Marshal(p)
		if _, err = tx.ExecContext(ctx, "UPDATE projects SET version=?,body=? WHERE id=?", p.Version, b, id); err != nil {
			return p, err
		}
		return p, entityEvent(ctx, tx, "project.updated", id, id, p)
	})
}
func (s *Store) Task(ctx context.Context, company, id string) (tasks.Task, error) {
	t, err := getDoc[tasks.Task](ctx, s.DB, "SELECT body FROM tasks WHERE company_id=? AND id=?", company, id)
	if err == nil {
		err = presentTask(ctx, s.DB, company, &t)
	}
	return t, err
}
func taskTx(ctx context.Context, tx *Tx, id string) (tasks.Task, error) {
	return getDoc[tasks.Task](ctx, tx, "SELECT body FROM tasks WHERE company_id=? AND id=?", tx.company, id)
}
func listDocs[T any](ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	vs := []T{}
	for rows.Next() {
		var b []byte
		var v T
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &v); err != nil {
			return nil, err
		}
		vs = append(vs, v)
	}
	return vs, rows.Err()
}

// Tasks lists tasks by their presented status: BLOCKED includes READY tasks held by a question, a recovery
// escalation or artifacts.
func (s *Store) Tasks(ctx context.Context, company, project, status string) ([]tasks.Task, error) {
	if status != "" && !closedset.TaskStatuses.Has(status) {
		// An unknown status is refused, not answered with an empty list (contracts-at-the-boundary §3).
		return nil, inputError(closedset.TaskStatuses.Refusal("task status", status))
	}
	stored := status
	if status == "BLOCKED" {
		stored = ""
	}
	ts, err := listDocs[tasks.Task](ctx, s.DB, "SELECT body FROM tasks WHERE company_id=? AND (?='' OR project_id=?) AND (?='' OR status=?) AND (?!='BLOCKED' OR status IN ('READY','BLOCKED')) ORDER BY priority DESC,created_at,id", company, project, project, stored, stored, status)
	if err != nil {
		return nil, err
	}
	if status == "" {
		return ts, presentTasks(ctx, s.DB, company, ts)
	}
	return s.presentedAs(ctx, company, status, ts)
}

// UnpausedReadyTasks is Tasks with status READY, without the tasks a company, project or agent pause covers: the
// scheduler asks every tick, and presenting a long paused backlog takes several queries per task. Quota, node and task
// pauses stay with tasks.Evaluate.
func (s *Store) UnpausedReadyTasks(ctx context.Context, company string) ([]tasks.Task, error) {
	ts, err := listDocs[tasks.Task](ctx, s.DB, `SELECT t.body FROM tasks t WHERE t.company_id=? AND t.status='READY'
 AND NOT EXISTS(SELECT 1 FROM pauses p WHERE p.company_id=t.company_id AND (p.until=0 OR p.until>?)
 AND (p.scope='company' OR p.scope='project' AND p.target=t.project_id OR p.scope='agent' AND p.target=t.assignee))
 ORDER BY t.priority DESC,t.created_at,t.id`, company, s.Now().Unix())
	if err != nil {
		return nil, err
	}
	return s.presentedAs(ctx, company, "READY", ts)
}

// presentedAs presents ts in place and keeps the tasks whose presented status is status.
func (s *Store) presentedAs(ctx context.Context, company, status string, ts []tasks.Task) ([]tasks.Task, error) {
	if err := presentTasks(ctx, s.DB, company, ts); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ts, func(t tasks.Task) bool { return t.Status != status }), nil
}
func (s *Store) CreateTask(ctx context.Context, company string, in tasks.Create) (tasks.Task, error) {
	return mutate(ctx, s, company, "task.create", in.RequestID, in, func(tx *Tx) (tasks.Task, error) { return createTaskTx(ctx, tx, in) })
}

// createTaskTx creates a task in tx (CreateTask's body; a schedule's firing creates its task in its own transaction).
func createTaskTx(ctx context.Context, tx *Tx, in tasks.Create) (tasks.Task, error) {
	t := tasks.Task{ID: in.ID, ProjectID: in.ProjectID, Title: in.Title, Description: in.Description, Priority: in.Priority, Assignee: in.Assignee, CreatedBy: in.CreatedBy, ParentTaskID: in.ParentTaskID, OpenSpecChange: in.OpenSpecChange, Dependencies: in.Dependencies, RequiredArtifacts: in.RequiredArtifacts, OriginTask: in.OriginTask, OriginRun: in.OriginRun, Scheduled: in.Scheduled, SideEffects: in.SideEffects, ReviewBy: strings.TrimSpace(in.ReviewBy), Status: "BACKLOG", Version: 1, CreatedAt: tx.now().Unix(), UpdatedAt: tx.now().Unix()}
	if t.ID == "" {
		t.ID = protocol.ID()
	}
	if t.CreatedBy == "" {
		t.CreatedBy = "owner"
	}
	if t.CreatedBy == "owner" {
		t.CreatedByPerson = personName(ctx)
	}
	if t.Dependencies == nil {
		t.Dependencies = []string{}
	}
	if !entityName.MatchString(t.ID) || strings.TrimSpace(t.Title) == "" || len(t.Title) > 1024 || len(t.Description) > 64*1024 || t.Priority < -1000 || t.Priority > 1000 {
		return t, inputError("valid task id/title and priority -1000..1000 required")
	}
	if err := validTaskResources(in.Resources); err != nil {
		return t, err
	}
	if len(in.Resources) > 0 {
		t.Resources = maps.Clone(in.Resources)
	}
	if _, err := projectTx(ctx, tx, t.ProjectID); err != nil {
		return t, err
	}
	if dup, err := duplicateTask(ctx, tx, t, in.Roles); err != nil || dup != nil {
		if dup != nil {
			dup.Deduplicated = true
			return *dup, nil
		}
		return t, err
	}
	kind, ok := tasks.WorkKind(in.Kind)
	if !ok {
		return t, inputError("kind must be work or spec")
	}
	t.Kind = kind
	if t.OpenSpecChange != "" && in.OriginRun != "" && strings.TrimSpace(in.Kind) == "" {
		// task-kinds: an agent linking a change says what the task does with it.
		return t, inputError(fmt.Sprintf("openspec_change %s needs kind: spec when this task writes or amends the change (its proposal need not exist yet), work when it implements a change already merged to the default branch (checked before every run)", t.OpenSpecChange))
	}
	if err := checkTaskChange(t); err != nil {
		return t, err
	}
	if t.ParentTaskID != "" {
		parent, err := taskTx(ctx, tx, t.ParentTaskID)
		if err != nil {
			return t, err
		}
		if parent.ProjectID != t.ProjectID {
			return t, inputError("parent must belong to same project")
		}
	}
	if err := requiredArtifacts(ctx, tx, t.ProjectID, t.RequiredArtifacts); err != nil {
		return t, err
	}
	if err := checkTeam(ctx, tx, t.ProjectID, t.Assignee); err != nil {
		return t, err
	}
	if in.Ready {
		if t.Assignee == "" {
			return t, inputError("assignee required to create a ready task")
		}
		t.Status = "READY" // unapproved required artifacts hold it (reads show BLOCKED)
	}
	// task-duplicate-warnings: covered work (explicit or inferred) and the tasks this one replaces.
	if err := coverTask(ctx, tx, &t, in.Covers, true); err != nil {
		return t, err
	}
	replaced, err := replaceable(ctx, tx, &t, in.Replaces)
	if err != nil {
		return t, err
	}
	b, _ := json.Marshal(t)
	if _, err := tx.ExecContext(ctx, "INSERT INTO tasks(id,project_id,status,assignee,priority,version,body,created_at,company_id) VALUES(?,?,?,?,?,?,?,?,?)", t.ID, t.ProjectID, t.Status, t.Assignee, t.Priority, t.Version, b, t.CreatedAt, tx.company); err != nil {
		return t, err
	}
	if err := dependencies(ctx, tx, t); err != nil {
		return t, err
	}
	if err := entityEvent(ctx, tx, "task.created", t.ProjectID, t.ID, t); err != nil {
		return t, err
	}
	if err := replaceTasks(ctx, tx, t, replaced, in.Actor, in.CancelAllowed); err != nil {
		return t, err
	}
	if in.Ready {
		if err := addTrigger(ctx, tx, &t, "created_ready", hasAuthorityTx(ctx, tx, t, in.Actor), in.Actor, "", "created ready"); err != nil {
			return t, err
		}
	}
	return t, warnDuplicates(ctx, tx, &t)
}

// warnDuplicates sets the duplicate warnings of a create or update answer (a warning never refuses the change).
func warnDuplicates(ctx context.Context, tx *Tx, t *tasks.Task) error {
	ws, err := duplicateCheck(ctx, tx, *t)
	if err != nil {
		return err
	}
	t.Warnings = ws
	if slices.ContainsFunc(ws, tasks.DuplicateWarning.Strong) {
		t.DuplicateHint = tasks.DuplicateHint
	}
	return nil
}

// ErrCycle refuses a parent/dependency combination in which a task would wait on itself.
var ErrCycle = fmt.Errorf("%w: cycle", ErrConflict)

func normalTitle(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// duplicateTask finds an open task created by the same origin task with the same normalized
// title and an assignee of the same role, so a retried or repeated agent run reuses it.
func duplicateTask(ctx context.Context, tx *Tx, t tasks.Task, roles map[string]string) (*tasks.Task, error) {
	if t.OriginTask == "" {
		return nil, nil
	}
	open, err := listDocs[tasks.Task](ctx, tx, "SELECT body FROM tasks WHERE company_id=? AND project_id=? AND (body->>'origin_task')=? AND status NOT IN ('DONE','CANCELLED') ORDER BY created_at,id", tx.company, t.ProjectID, t.OriginTask)
	if err != nil {
		return nil, err
	}
	role := func(agent string) string {
		if agent == "" {
			return ""
		}
		if r, ok := roles[agent]; ok {
			return "role:" + r
		}
		return "agent:" + agent
	}
	for i := range open {
		if normalTitle(open[i].Title) == normalTitle(t.Title) && role(open[i].Assignee) == role(t.Assignee) {
			return &open[i], nil
		}
	}
	return nil, nil
}

// waitsFor reports whether target is reachable from start along "waits for" edges:
// a task waits for its dependencies and a parent waits for its children.
func waitsFor(ctx context.Context, tx *Tx, start, target string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE reachable(id) AS (
 SELECT ?::text
 UNION SELECT n.id FROM reachable r CROSS JOIN LATERAL (
  SELECT d.depends_on AS id FROM task_dependencies d WHERE d.company_id=? AND d.task_id=r.id
  UNION ALL SELECT c.id FROM tasks c WHERE c.company_id=? AND (c.body->>'parent_task_id')=r.id) n
) SELECT count(*) FROM reachable WHERE id=?`, start, tx.company, tx.company, target).Scan(&n)
	return n > 0, err
}

func dependencies(ctx context.Context, tx *Tx, t tasks.Task) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM task_dependencies WHERE task_id=?", t.ID); err != nil {
		return err
	}
	if len(t.Dependencies) > 128 {
		return inputError("at most 128 dependencies per task")
	}
	seen := map[string]bool{}
	for _, dep := range t.Dependencies {
		if dep == t.ID || seen[dep] {
			return inputError("self/duplicate dependency")
		}
		seen[dep] = true
		d, err := taskTx(ctx, tx, dep)
		if err != nil {
			return err
		}
		if d.ProjectID != t.ProjectID {
			return inputError("dependencies must belong to same project")
		}
		// The task row (with its parent) already exists, so reaching the parent reaches the task.
		cycle, err := waitsFor(ctx, tx, dep, t.ID)
		if err != nil {
			return err
		}
		if cycle {
			return ErrCycle
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO task_dependencies VALUES(?,?,?)", t.ID, dep, tx.company); err != nil {
			return err
		}
	}
	return nil
}
func saveTask(ctx context.Context, tx *Tx, t *tasks.Task, kind string) error {
	return saveTaskNote(ctx, tx, t, kind, "")
}

// saveTaskNote saves the task with a feed summary of its own (e.g. a run outcome and the retry time).
func saveTaskNote(ctx context.Context, tx *Tx, t *tasks.Task, kind, note string) error {
	if t.Assignee != "" && tx.store.TeamOf != nil {
		var was string
		if err := tx.QueryRowContext(ctx, "SELECT assignee FROM tasks WHERE company_id=? AND id=?", tx.company, t.ID).Scan(&was); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if was != t.Assignee {
			if err := checkTeam(ctx, tx, t.ProjectID, t.Assignee); err != nil {
				return err
			}
		}
	}
	old := t.Version
	t.Version++
	t.UpdatedAt = tx.now().Unix()
	stored := *t // fields set on reads and answers are not stored
	stored.NotDuplicateOf, stored.PossibleDuplicates, stored.Warnings, stored.DuplicateHint = nil, nil, nil, ""
	b, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE tasks SET status=?,assignee=?,priority=?,version=?,body=? WHERE id=? AND version=?", t.Status, t.Assignee, t.Priority, t.Version, b, t.ID, old)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return ErrConflict
	}
	if err = entityEventNote(ctx, tx, kind, t.ProjectID, t.ID, t, note); err != nil {
		return err
	}
	// A person's review is an item of their people topics (owner-items-one-source).
	return syncReviewItemTx(ctx, tx, *t)
}
func (s *Store) UpdateTask(ctx context.Context, company, id string, in tasks.Update) (tasks.Task, error) {
	return mutate(ctx, s, company, "task.update:"+id, in.RequestID, in, func(tx *Tx) (tasks.Task, error) {
		t, err := taskTx(ctx, tx, id)
		if err != nil {
			return t, err
		}
		if in.OnlyNotDuplicate() {
			// Marking a pair not duplicate changes no task: any status, no version.
			return t, markNotDuplicate(ctx, tx, t, in.NotDuplicateOf, in.Actor)
		}
		if t.Version != in.Version {
			return t, ErrConflict
		}
		// A reassignment while the task's run is still QUEUED (D7): the run was dispatched to the previous
		// assignee, so it ends stale and the task is READY again for the new one.
		if in.Assignee != nil && *in.Assignee != t.Assignee && t.Status == "IN_PROGRESS" && t.CurrentRunID != "" {
			ended, err := endQueued(ctx, tx, t.CurrentRunID, "stale", "task reassigned to "+*in.Assignee)
			if err != nil {
				return t, err
			}
			if ended {
				if t, err = taskTx(ctx, tx, id); err != nil {
					return t, err
				}
			}
		}
		if t.Status != "BACKLOG" && t.Status != "READY" && t.Status != "REWORK" && t.Status != "BLOCKED" {
			return t, ErrConflict
		}
		if err = editableRun(ctx, tx, t); err != nil {
			return t, err
		}
		before := t
		if in.Title != nil {
			t.Title = *in.Title
		}
		if in.Description != nil {
			t.Description = *in.Description
		}
		if in.Priority != nil {
			t.Priority = *in.Priority
		}
		previousAssignee := t.Assignee
		if in.Assignee != nil {
			t.Assignee = *in.Assignee
		}
		if in.SideEffects != nil {
			t.SideEffects = *in.SideEffects
		}
		if in.Resources != nil {
			if err = validTaskResources(*in.Resources); err != nil {
				return t, err
			}
			t.Resources = nil
			if len(*in.Resources) > 0 {
				t.Resources = maps.Clone(*in.Resources)
			}
		}
		if in.ReviewBy != nil {
			t.ReviewBy = strings.TrimSpace(*in.ReviewBy)
		}
		if in.Model != nil {
			// Core checked the authority and the assignee's provider.
			t.Model = strings.TrimSpace(*in.Model)
		}
		if t.Assignee != previousAssignee {
			// A new assignee starts its own attempt count (reliable-recovery D2).
			t.AttemptsNoProgress, t.FailStreak, t.NotBefore = 0, 0, 0
			if err = clearRetryEscalations(ctx, tx, t, "reassigned to "+t.Assignee); err != nil {
				return t, err
			}
		}
		if in.Kind != nil {
			kind, ok := tasks.WorkKind(*in.Kind)
			if !ok || t.Kind == tasks.KindConversation {
				return t, inputError("kind must be work or spec, and a conversation keeps its kind")
			}
			t.Kind = kind
		}
		if in.OpenSpecChange != nil {
			t.OpenSpecChange = *in.OpenSpecChange
			if err = checkTaskChange(t); err != nil {
				return t, err
			}
		}
		if strings.TrimSpace(t.Title) == "" || len(t.Title) > 1024 || len(t.Description) > 64*1024 || t.Priority < -1000 || t.Priority > 1000 {
			return t, inputError("invalid title or priority")
		}
		if in.Dependencies != nil {
			t.Dependencies = *in.Dependencies
			if t.Dependencies == nil {
				t.Dependencies = []string{}
			}
			if err = dependencies(ctx, tx, t); err != nil {
				return t, err
			}
		}
		if in.RequiredArtifacts != nil {
			t.RequiredArtifacts = *in.RequiredArtifacts
			if err = requiredArtifacts(ctx, tx, t.ProjectID, t.RequiredArtifacts); err != nil {
				return t, err
			}
		}
		// task-duplicate-warnings: explicit covers replace the keys; a changed text infers inferred keys again.
		textChanged := in.Title != nil && *in.Title != before.Title || in.Description != nil && *in.Description != before.Description
		if in.OpenSpecChange != nil {
			t.OpenSpecChangeInferred = false
		}
		switch {
		case in.Covers != nil:
			err = coverTask(ctx, tx, &t, *in.Covers, false)
		case (textChanged || in.OpenSpecChange != nil) && (len(t.Covers) == 0 || t.CoversInferred):
			err = coverTask(ctx, tx, &t, nil, false)
		}
		if err != nil {
			return t, err
		}
		replaced, err := replaceable(ctx, tx, &t, in.Replaces)
		if err != nil {
			return t, err
		}
		if err = saveTask(ctx, tx, &t, "task.updated"); err != nil {
			return t, err
		}
		if err = replaceTasks(ctx, tx, t, replaced, in.Actor, in.CancelAllowed); err != nil {
			return t, err
		}
		if len(in.NotDuplicateOf) > 0 {
			if err = markNotDuplicate(ctx, tx, t, in.NotDuplicateOf, in.Actor); err != nil {
				return t, err
			}
		}
		if t.Assignee != "" && t.Assignee != previousAssignee {
			if err = addTrigger(ctx, tx, &t, "assignment", hasAuthorityTx(ctx, tx, t, in.Actor), in.Actor, "", "assigned to "+t.Assignee); err != nil {
				return t, err
			}
		}
		// The check runs again when what it compares changed: title, covers, change, assignee or replaces.
		if t.Title != before.Title || !slices.Equal(t.Covers, before.Covers) || t.OpenSpecChange != before.OpenSpecChange || t.Assignee != before.Assignee || len(replaced) > 0 {
			err = warnDuplicates(ctx, tx, &t)
		}
		return t, err
	})
}

// SetReviewBy sets a task's reviewer in any status (the review-coverage fill of open tasks); no trigger.
func (s *Store) SetReviewBy(ctx context.Context, company, id, by string) error {
	_, err := mutate(ctx, s, company, "task.review_by:"+id, "", nil, func(tx *Tx) (tasks.Task, error) {
		t, err := taskTx(ctx, tx, id)
		if err != nil {
			return t, err
		}
		t.ReviewBy = by
		return t, saveTask(ctx, tx, &t, "task.updated")
	})
	return err
}

func editableRun(ctx context.Context, tx *Tx, t tasks.Task) error {
	if t.CurrentRunID == "" {
		return nil
	}
	var status string
	var unreleased, inspect bool
	// A side-effect task's unclear run must be inspected (its escalation, or runs resolve) even when its
	// runtime is gone.
	if err := tx.QueryRowContext(ctx, "SELECT status,unreleased,EXISTS(SELECT 1 FROM escalations WHERE company_id=? AND task_id=? AND reason='inspect' AND ref_id=runs.id AND status='open') FROM runs WHERE id=?", tx.company, t.ID, t.CurrentRunID).Scan(&status, &unreleased, &inspect); err != nil {
		return err
	}
	if status != "ENDED" || unreleased || inspect && t.SideEffects {
		return ErrConflict
	}
	return nil
}
func (s *Store) TaskAction(ctx context.Context, company, id string, in tasks.Action) (tasks.Task, error) {
	return mutate(ctx, s, company, "task.action:"+id, in.RequestID, in, func(tx *Tx) (tasks.Task, error) {
		t, err := taskTx(ctx, tx, id)
		if err != nil {
			return t, err
		}
		if t.Version != in.Version {
			return t, ErrConflict
		}
		// Actions follow the presented status: a READY task held by a question or artifacts is BLOCKED.
		view := t
		if err = presentTask(ctx, tx, company, &view); err != nil {
			return t, err
		}
		switch in.Action {
		case "ready":
			if view.WaitMessageID != "" {
				return t, ErrConflict // the question is open
			}
			if view.Status != "BACKLOG" && view.Status != "REWORK" && view.Status != "BLOCKED" {
				return t, ErrConflict
			}
			if t.Status == "READY" && strings.HasPrefix(view.BlockReason, "escalation:") {
				// A task parked by a retry escalation is released again as a retry answer; other escalations
				// (inspection, a diverged workspace, a stall) are answered, not readied.
				var escalated bool
				if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM escalations WHERE company_id=? AND task_id=? AND status='open' AND reason IN ('retries_exhausted','budget_exhausted'))", tx.company, t.ID).Scan(&escalated); err != nil {
					return t, err
				}
				if !escalated {
					return t, ErrConflict
				}
			}
			if t.Assignee == "" {
				return t, inputError("assignee required")
			}
			if err = editableRun(ctx, tx, t); err != nil {
				return t, err
			}
			t.Status = "READY"
			t.BlockReason = ""
			t.CancelRequested = false
			// A release by an authority counts as a retry answer: counters, backoff and today's budget reset.
			if err = resetRetry(ctx, tx, &t); err != nil {
				return t, err
			}
			if err = clearRetryEscalations(ctx, tx, t, "released by "+in.Actor); err != nil {
				return t, err
			}
		case "block":
			// A task held by a recovery escalation (presented BLOCKED) can still be blocked by hand.
			escalated := t.Status == "READY" && strings.HasPrefix(view.BlockReason, "escalation:")
			if view.Status != "BACKLOG" && view.Status != "READY" && view.Status != "REWORK" && !escalated {
				return t, ErrConflict
			}
			if strings.TrimSpace(in.Reason) == "" {
				return t, inputError("block reason required")
			}
			if err = editableRun(ctx, tx, t); err != nil {
				return t, err
			}
			t.Status = "BLOCKED"
			t.BlockReason = "manual: " + in.Reason
		case "cancel":
			// Open children need cascade (hierarchy D2); the reason is the cancel's comment.
			return cancelTx(ctx, tx, t, in.Actor, in.Reason, in.Cascade)
		default:
			return t, inputError("unknown task action")
		}
		if in.Reason != "" {
			if err = comment(ctx, tx, t.ID, in.Actor, in.Reason); err != nil {
				return t, err
			}
		}
		if err = saveTask(ctx, tx, &t, "task.updated"); err != nil {
			return t, err
		}
		switch in.Action {
		case "ready":
			if err = clearParks(ctx, tx, t, tasks.ParkBlock, anyRef, "cleared"); err == nil {
				err = addTrigger(ctx, tx, &t, "ready", hasAuthorityTx(ctx, tx, t, in.Actor), in.Actor, "", in.Reason)
			}
		case "block":
			err = addPark(ctx, tx, t, tasks.ParkBlock, "", t.BlockReason, false)
		}
		return t, err
	})
}
func (s *Store) SubmitTask(ctx context.Context, company, id string, in tasks.Submit) (tasks.Task, error) {
	return mutate(ctx, s, company, "task.submit:"+id, in.RequestID, in, func(tx *Tx) (tasks.Task, error) {
		t, err := taskTx(ctx, tx, id)
		if err != nil {
			return t, err
		}
		waiting, err := askPark(ctx, tx, company, t.ID)
		if err != nil {
			return t, err
		}
		if t.Version != in.Version || (t.Status != "IN_REVIEW" && t.Status != "IN_PROGRESS") || t.CancelRequested || waiting != "" || t.CurrentRunID != in.RunID {
			return t, ErrConflict
		}
		if strings.TrimSpace(in.Submission.Summary) == "" {
			return t, inputError("submission summary required")
		}
		for _, a := range in.Submission.Artifacts {
			if _, err = registerArtifactTx(ctx, tx, t.ProjectID, artifacts.Register{Artifact: a, TaskID: t.ID, RunID: in.RunID, Actor: in.Actor}); err != nil {
				return t, err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO task_artifacts VALUES(?,?,?,?,?,?) ON CONFLICT(company_id,task_id,run_id,id,version) DO UPDATE SET uri=excluded.uri", t.ID, in.RunID, a.ID, a.Version, a.URI, tx.company); err != nil {
				return t, err
			}
		}
		t.Submission = &in.Submission
		err = saveTask(ctx, tx, &t, "task.submitted")
		return t, err
	})
}
func (s *Store) ReviewTask(ctx context.Context, company, id string, in tasks.Review) (tasks.Task, error) {
	return mutate(ctx, s, company, "task.review:"+id, in.RequestID, in, func(tx *Tx) (tasks.Task, error) {
		t, err := taskTx(ctx, tx, id)
		if err != nil {
			return t, err
		}
		if t.Version != in.Version || t.Status != "IN_REVIEW" {
			return t, ErrConflict
		}
		if !in.Accept && strings.TrimSpace(in.Feedback) == "" {
			return t, inputError("rejection feedback required")
		}
		if s.ExplicitExits && t.Implementer != "" {
			// A verdict (explicit-exits D1): the task returns to its implementer, who merges and ends with
			// done after an approval, or reworks it after changes requested.
			p, err := projectTx(ctx, tx, t.ProjectID)
			if err != nil {
				return t, err
			}
			// An artifact version the task produced waits for a decision (approval-gates-merge): an accepted task does not
			// end here; it returns to its implementer and waits as awaiting_approval.
			holds, err := approvalHolds(ctx, tx, tx.company, t.ID, tx.now().Unix())
			if err != nil {
				return t, err
			}
			if !in.Accept || p.RepoURL != "" || len(holds) > 0 {
				if in.Accept && p.RepoURL != "" {
					// A person's submission (people-assignees): done needs this approval.
					if err = personApproval(ctx, tx, t, in.Actor); err != nil {
						return t, err
					}
				}
				t.Status, t.Assignee, t.Reviewer, t.ReviewFeedback = "READY", t.Implementer, "", in.Feedback
				if in.Accept && tasks.IsPerson(t.Implementer) {
					t.ReviewFeedback = "" // feedback marks changes requested on a person's task (the comment keeps it)
				}
				text := "approved: merge your pull request, then end with factory_exit_done"
				switch {
				case !in.Accept:
					text = "changes requested: " + in.Feedback
				case len(holds) > 0:
					text = "approved by the review; " + holdsWords(holds) + ": the task waits for that decision, then merges its pull request (if it has one) and ends with factory_exit_done"
				}
				if err = comment(ctx, tx, id, in.Actor, in.Feedback); err != nil {
					return t, err
				}
				if err = saveTask(ctx, tx, &t, "task.reviewed"); err != nil {
					return t, err
				}
				if err = addTrigger(ctx, tx, &t, "review_result", hasAuthorityTx(ctx, tx, t, in.Actor), in.Actor, "", text); err != nil || !in.Accept {
					return t, err
				}
				return t, parkOnApproval(ctx, tx, t, holds, "reviewed by "+cmp.Or(in.Actor, "owner")+"; merge after the decision")
			}
		}
		if in.Accept {
			t.Status = "DONE"
		} else {
			t.Status = "REWORK"
		}
		t.ReviewFeedback = in.Feedback
		if err = comment(ctx, tx, id, in.Actor, in.Feedback); err != nil {
			return t, err
		}
		if err = saveTask(ctx, tx, &t, "task.reviewed"); err != nil {
			return t, err
		}
		if in.Accept {
			err = closedTask(ctx, tx, t)
		} else {
			err = addTrigger(ctx, tx, &t, "review_result", hasAuthorityTx(ctx, tx, t, in.Actor), in.Actor, "", in.Feedback)
		}
		return t, err
	})
}
func comment(ctx context.Context, tx *Tx, id, author, text string) error {
	if text == "" {
		return nil
	}
	_, err := commentWith(ctx, tx, id, author, text, "", nil)
	return err
}

// commentWith adds a comment with its locked category (owner-comments-handled) and returns its id.
func commentWith(ctx context.Context, tx *Tx, id, author, text, category string, atts []messaging.Attachment) (string, error) {
	if author == "" {
		author = "owner"
	}
	person := ""
	if author == "owner" {
		person = personName(ctx)
	}
	cid := protocol.ID()
	if atts == nil {
		atts = []messaging.Attachment{}
	}
	b, _ := json.Marshal(atts)
	_, err := tx.ExecContext(ctx, "INSERT INTO task_comments(id,task_id,author,text,created_at,company_id,person,category,attachments) VALUES(?,?,?,?,?,?,?,?,?)", cid, id, author, text, tx.now().Unix(), tx.company, person, category, string(b))
	return cid, err
}
func (s *Store) EntityEvents(ctx context.Context, company, project, id string) ([]protocol.Envelope, error) {
	return listDocs[protocol.Envelope](ctx, s.DB, "SELECT body FROM entity_events WHERE company_id=? AND (?='' OR project_id=?) AND (?='' OR entity_id=?) ORDER BY seq", company, project, project, id, id)
}

func validReviewPolicy(v string) error {
	switch v {
	case "", "agent_decides", "required":
		return nil
	}
	return inputError("review_after_conflicts must be agent_decides or required")
}

// MaxRules bounds company and project rules (they go into every brief).
const MaxRules = 8 * 1024

// CompanyRules returns the company's rules.
func (s *Store) CompanyRules(ctx context.Context, company string) (string, error) {
	var rules string
	err := s.DB.QueryRowContext(ctx, "SELECT rules FROM companies WHERE id=?", company).Scan(&rules)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return rules, err
}

// SetCompanyRules replaces the company's rules.
func (s *Store) SetCompanyRules(ctx context.Context, company, rules string) error {
	if len(rules) > MaxRules {
		return inputError("rules up to 8 KiB")
	}
	res, err := s.DB.ExecContext(ctx, "UPDATE companies SET rules=? WHERE id=?", rules, company)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

// ErrTeamMismatch is a task of a project given to an agent of another team (company-teams D4): 409
// team_mismatch.
var ErrTeamMismatch = errors.New("team_mismatch")

// checkTeam refuses assignee for a task of project when the project belongs to a team and the agent to another.
func checkTeam(ctx context.Context, tx *Tx, project, assignee string) error {
	if tx.store.TeamOf == nil || assignee == "" || project == "" {
		return nil
	}
	agentTeam := tx.store.TeamOf(tx.company, assignee)
	if agentTeam == "" {
		return nil
	}
	var team string
	err := tx.QueryRowContext(ctx, "SELECT COALESCE(body->>'team','') FROM projects WHERE company_id=? AND id=?", tx.company, project).Scan(&team)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if team != "" && team != agentTeam {
		return fmt.Errorf("%w: %w: agent %s is in team %s, project %s belongs to team %s", ErrConflict, ErrTeamMismatch, assignee, agentTeam, project, team)
	}
	return nil
}

// resourceClass is a node resource class name (node.yaml resources, agent spec.resources).
var resourceClass = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// validTaskResources checks a task's node resources (throughput-signals): at most 8 classes, each a resource class
// name with a need of 1 to 64.
func validTaskResources(r map[string]int) error {
	if len(r) > 8 {
		return inputError("resources: at most 8 classes")
	}
	for k, v := range r {
		if !resourceClass.MatchString(k) || v < 1 || v > 64 {
			return inputError("resources: class names are lowercase (a-z, 0-9, -) with a need of 1..64")
		}
	}
	return nil
}
