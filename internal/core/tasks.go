package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"appfactory/internal/config"
	"appfactory/internal/messaging"
	"appfactory/internal/protocol"
	"appfactory/internal/storage"
	"appfactory/internal/tasks"
)

func (c *Core) taskRoutes(m *http.ServeMux) {
	c.projectRoutes(m)
	c.peopleSettingsRoutes(m)
	m.HandleFunc("GET /projects", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Store.Projects(r.Context(), c.companyFrom(r))
		reply(w, v, err)
	})
	m.HandleFunc("GET /projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Store.Project(r.Context(), c.companyFrom(r), r.PathValue("id"))
		reply(w, v, err)
	})
	m.HandleFunc("PATCH /projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.ProjectUpdate
		if !decode(w, r, &p) {
			return
		}
		if p.Team != nil {
			if _, ok := c.cat(c.companyFrom(r)).Teams[*p.Team]; !ok {
				http.Error(w, "unknown team "+*p.Team, 400)
				return
			}
		}
		v, err := c.Store.UpdateProject(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
	// Core's artifact retention ceiling (artifact-retention, FACTORY_ARTIFACT_RETENTION_MAX_DAYS): 0 is none.
	m.HandleFunc("GET /settings/artifact_retention", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]int{"max_days": c.Store.ArtifactRetentionMaxDays})
	})
	m.HandleFunc("GET /settings/company", func(w http.ResponseWriter, r *http.Request) {
		rules, err := c.Store.CompanyRules(r.Context(), c.companyFrom(r))
		reply(w, map[string]string{"scope": "company", "rules": rules}, err)
	})
	m.HandleFunc("PUT /settings/company", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Rules string `json:"rules"`
		}
		if !decode(w, r, &p) {
			return
		}
		err := c.Store.SetCompanyRules(r.Context(), c.companyFrom(r), p.Rules)
		reply(w, map[string]string{"scope": "company", "rules": p.Rules}, err)
	})
	// Session affinity's release timeout (session-affinity): how long a node holding an agent's session may be
	// inactive before another node takes its runs and starts fresh.
	// conversation_wait_minutes (work-and-conversation-runs): how long a queued conversation run waits for the node
	// holding its session, active or not, before another node starts it with a fresh session.
	m.HandleFunc("GET /settings/company/session_affinity", func(w http.ResponseWriter, r *http.Request) {
		d, err := c.Store.SessionAffinity(r.Context(), c.companyFrom(r))
		if err != nil {
			reply(w, nil, err)
			return
		}
		cw, err := c.Store.ConversationWait(r.Context(), c.companyFrom(r))
		reply(w, map[string]any{"release_minutes": int64(d / time.Minute), "conversation_wait_minutes": int64(cw / time.Minute)}, err)
	})
	m.HandleFunc("PUT /settings/company/session_affinity", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			ReleaseMinutes          int64 `json:"release_minutes"`
			ConversationWaitMinutes int64 `json:"conversation_wait_minutes"`
		}
		if !decode(w, r, &p) {
			return
		}
		company := c.companyFrom(r)
		var err error
		if p.ReleaseMinutes == 0 && p.ConversationWaitMinutes == 0 {
			err = fmt.Errorf("%w: release_minutes or conversation_wait_minutes required", storage.ErrInput)
		}
		if err == nil && p.ReleaseMinutes != 0 {
			err = c.Store.SetSessionAffinity(r.Context(), company, time.Duration(p.ReleaseMinutes)*time.Minute)
		}
		if err == nil && p.ConversationWaitMinutes != 0 {
			err = c.Store.SetConversationWait(r.Context(), company, time.Duration(p.ConversationWaitMinutes)*time.Minute)
		}
		if err != nil {
			reply(w, nil, err)
			return
		}
		d, err := c.Store.SessionAffinity(r.Context(), company)
		if err != nil {
			reply(w, nil, err)
			return
		}
		cw, err := c.Store.ConversationWait(r.Context(), company)
		reply(w, map[string]any{"release_minutes": int64(d / time.Minute), "conversation_wait_minutes": int64(cw / time.Minute)}, err)
	})
	// How long a planned BACKLOG dependency may stay unchanged before its waiting task escalates as stalled
	// (dependency-wait-escalations 1.1).
	// throughput_after_minutes: how long work may wait while capacity is idle or unusable before the throughput
	// notice and alert (throughput-signals, default 30).
	m.HandleFunc("GET /settings/company/stalls", func(w http.ResponseWriter, r *http.Request) {
		d, err := c.Store.StallBacklogAfter(r.Context(), c.companyFrom(r))
		if err != nil {
			reply(w, nil, err)
			return
		}
		tp, err := c.Store.ThroughputAfter(r.Context(), c.companyFrom(r))
		reply(w, map[string]any{"backlog_after_minutes": int64(d / time.Minute), "throughput_after_minutes": int64(tp / time.Minute)}, err)
	})
	m.HandleFunc("PUT /settings/company/stalls", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			BacklogAfterMinutes    int64 `json:"backlog_after_minutes,omitempty"`
			ThroughputAfterMinutes int64 `json:"throughput_after_minutes,omitempty"`
		}
		if !decode(w, r, &p) {
			return
		}
		var err error
		if p.BacklogAfterMinutes != 0 || p.ThroughputAfterMinutes == 0 {
			err = c.Store.SetStallBacklogAfter(r.Context(), c.companyFrom(r), time.Duration(p.BacklogAfterMinutes)*time.Minute)
		}
		if err == nil && p.ThroughputAfterMinutes != 0 {
			err = c.Store.SetThroughputAfter(r.Context(), c.companyFrom(r), time.Duration(p.ThroughputAfterMinutes)*time.Minute)
		}
		reply(w, p, err)
	})
	// throughput-signals: the current causes of queued work while capacity is idle or unusable (the board's
	// Bottlenecks), with since and due; ?project= filters.
	m.HandleFunc("GET /throughput", func(w http.ResponseWriter, r *http.Request) {
		company := c.companyFrom(r)
		waits, err := c.taskWaits(r.Context(), company)
		if err != nil {
			reply(w, nil, err)
			return
		}
		bs, err := c.Store.Bottlenecks(r.Context(), company, waits)
		out := []storage.Bottleneck{}
		for _, b := range bs {
			if p := r.URL.Query().Get("project"); p == "" || b.Project == p {
				out = append(out, b)
			}
		}
		reply(w, out, err)
	})
	// The company's time zone sets the day of the daily retry budget (reliable-recovery D2).
	m.HandleFunc("GET /settings/company/time_zone", func(w http.ResponseWriter, r *http.Request) {
		zone, err := c.Store.CompanyTimeZone(r.Context(), c.companyFrom(r))
		reply(w, map[string]string{"time_zone": zone}, err)
	})
	m.HandleFunc("PUT /settings/company/time_zone", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			TimeZone string `json:"time_zone"`
		}
		if !decode(w, r, &p) {
			return
		}
		err := c.Store.SetCompanyTimeZone(r.Context(), c.companyFrom(r), p.TimeZone)
		reply(w, map[string]string{"time_zone": p.TimeZone}, err)
	})
	m.HandleFunc("GET /projects/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Store.EntityEvents(r.Context(), c.companyFrom(r), r.PathValue("id"), "")
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Create
		if !decode(w, r, &p) {
			return
		}
		if !c.taskPermit(w, r, p.Actor, "factory.task.create", true, false) {
			return
		}
		if p.Assignee != "" && !c.assigneeExists(w, r, p.Assignee) {
			return
		}
		if p.Actor != "" && p.Assignee != "" && p.Assignee != p.Actor && (!c.taskPermit(w, r, p.Actor, "factory.task.assign", false, true) || !c.assignScope(w, r, p.Actor, p.Assignee)) {
			return
		}
		if !c.agentAssignsPerson(w, r, p.Actor, p.Assignee, p.AssignReason) {
			return
		}
		if p.Ready && !c.taskPermit(w, r, p.Actor, "factory.task.ready", false, false) {
			return
		}
		if !c.reviewGateCreate(w, r, &p) {
			return
		}
		p.CreatedBy = "owner"
		if p.Actor != "" {
			p.CreatedBy = p.Actor
		}
		p.CancelAllowed = c.cancelAllowed(c.companyFrom(r), p.Actor)
		if c.agentReplacesPerson(w, r, p.Actor, p.Replaces) {
			return
		}
		// Only Factory MCP calls carry an origin; agent-created tasks are deduplicated by it.
		if run, ok := r.Context().Value(runKey{}).(protocol.RunSpec); ok {
			p.OriginRun, p.OriginTask = run.ID, run.TaskID
			p.Roles = map[string]string{}
			for name, a := range c.cat(c.companyFrom(r)).Agents {
				p.Roles[name] = a.Spec.Role
			}
		}
		v, err := c.Store.CreateTask(r.Context(), c.companyFrom(r), p)
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks/review-fill", c.reviewFill)
	// The reviewer the review policy suggests for an assignee's task (review-coverage 3.3: the forms prefill it).
	m.HandleFunc("GET /tasks/review-suggestion", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]string{"review_by": c.suggestReviewer(c.companyFrom(r), r.URL.Query().Get("assignee"))})
	})
	m.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.list", false, false) {
			return
		}
		ctx, company, project := r.Context(), c.companyFrom(r), r.URL.Query().Get("project")
		list, err := c.Store.Tasks(ctx, company, project, r.URL.Query().Get("status"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		// task-duplicate-warnings 3.1: filters (open, assignee, openspec_change, covers, query) and the compact form.
		f, err := taskFilterOf(r.URL.Query())
		if err != nil {
			reply(w, nil, err)
			return
		}
		if f.assignee != "" {
			f.assignees = c.assigneeFilter(r, f.assignee) // people-assignees: --assignee me
		}
		list = f.apply(list)
		if f.compact {
			write(w, compactTasks(list))
			return
		}
		snaps, err := c.Store.ViewSnapshots(ctx, company, project)
		if err != nil {
			reply(w, nil, err)
			return
		}
		verdicts := map[string]tasks.Verdict{}
		for _, snap := range snaps {
			verdicts[snap.Task.ID] = c.evaluateIn(company, snap)
		}
		items, err := c.Store.PersonItems(ctx, company)
		if err != nil {
			reply(w, nil, err)
			return
		}
		out := make([]taskView, 0, len(list))
		for _, t := range list {
			v, ok := verdicts[t.ID]
			if !ok { // terminal
				v = tasks.Evaluate(tasks.Snapshot{Task: t})
			}
			pi := items[t.ID]
			if pi == nil {
				pi = []storage.PersonItem{}
			}
			out = append(out, taskView{Task: t, Reason: v.Reason, Clearer: v.Clearer, Wait: v.Wait, Tie: v.Tie, Awaits: v.Awaits, PersonItems: pi})
		}
		write(w, out)
	})
	m.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		snap, err := c.Store.ViewSnapshot(r.Context(), c.companyFrom(r), r.PathValue("id"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		v := c.evaluateIn(c.companyFrom(r), snap)
		items, err := c.Store.TaskPersonItems(r.Context(), c.companyFrom(r), snap.Task.ID)
		if err != nil {
			reply(w, nil, err)
			return
		}
		write(w, taskView{Task: snap.Task, Reason: v.Reason, Clearer: v.Clearer, Wait: v.Wait, Tie: v.Tie, Awaits: v.Awaits, PersonItems: items})
	})
	// Diagnostics only: why a task does not run now and who clears it (trigger-log-scheduling D3).
	m.HandleFunc("GET /tasks/{id}/why", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		snap, err := c.Store.ViewSnapshot(r.Context(), c.companyFrom(r), r.PathValue("id"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		v := c.evaluateIn(c.companyFrom(r), snap)
		// The task's QUEUED run: why no node claims it yet (owner-ui 6.1).
		var q *storage.QueuedReason
		if run := snap.CurrentRun; run != nil && run.Status == "QUEUED" {
			if q, err = c.Store.QueuedWhy(r.Context(), c.companyFrom(r), run.ID); err != nil {
				reply(w, nil, err)
				return
			}
		}
		write(w, struct {
			tasks.Verdict
			Queued *storage.QueuedReason `json:"queued,omitempty"`
		}{v, q})
	})
	// A task's parks (owner-ui 6.5): the active ones, all of them with ?all=1.
	m.HandleFunc("GET /tasks/{id}/parks", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		v, err := c.Store.TaskParks(r.Context(), c.companyFrom(r), r.PathValue("id"), r.URL.Query().Get("all") != "")
		reply(w, v, err)
	})
	m.HandleFunc("GET /projects/{id}/why", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.list", false, false) {
			return
		}
		if _, err := c.Store.Project(r.Context(), c.companyFrom(r), r.PathValue("id")); err != nil {
			reply(w, nil, err)
			return
		}
		snaps, err := c.Store.ViewSnapshots(r.Context(), c.companyFrom(r), r.PathValue("id"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		out := make([]tasks.Verdict, 0, len(snaps))
		for _, snap := range snaps {
			out = append(out, c.evaluateIn(c.companyFrom(r), snap))
		}
		write(w, out)
	})
	m.HandleFunc("GET /tasks/{id}/workspace", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		v, err := c.Store.TaskWorkspace(r.Context(), c.companyFrom(r), r.PathValue("id"))
		reply(w, v, err)
	})
	m.HandleFunc("GET /tasks/{id}/attempts", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		v, err := c.Store.Attempts(r.Context(), c.companyFrom(r), r.PathValue("id"))
		reply(w, v, err)
	})
	m.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		v, err := c.Store.EntityEvents(r.Context(), c.companyFrom(r), "", r.PathValue("id"))
		reply(w, v, err)
	})
	// The task's accepted exits with their git and forge facts (the pull request; the owner UI).
	m.HandleFunc("GET /tasks/{id}/exits", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		v, err := c.Store.TaskExits(r.Context(), c.companyFrom(r), r.PathValue("id"))
		reply(w, v, err)
	})
	m.HandleFunc("GET /tasks/{id}/comments", func(w http.ResponseWriter, r *http.Request) {
		if !c.taskPermit(w, r, r.URL.Query().Get("actor"), "factory.task.get", false, false) {
			return
		}
		v, err := c.Store.Comments(r.Context(), c.companyFrom(r), r.PathValue("id"))
		reply(w, v, err)
	})
	m.HandleFunc("PATCH /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Update
		if !decode(w, r, &p) {
			return
		}
		operation := "factory.task.update"
		if p.Assignee != nil && p.Title == nil && p.Description == nil && p.Priority == nil && p.OpenSpecChange == nil && p.Kind == nil && p.Dependencies == nil && p.RequiredArtifacts == nil && p.Model == nil && p.ReviewBy == nil &&
			p.Covers == nil && len(p.Replaces) == 0 && len(p.NotDuplicateOf) == 0 {
			operation = "factory.task.assign"
		}
		p.CancelAllowed = c.cancelAllowed(c.companyFrom(r), p.Actor)
		if !c.taskPermit(w, r, p.Actor, operation, false, false) {
			return
		}
		if c.agentReplacesPerson(w, r, p.Actor, p.Replaces) {
			return
		}
		if (p.Assignee != nil || p.Description != nil || p.Title != nil) && c.agentHandsOff(w, r, p.Actor, r.PathValue("id"), "reassign or rewrite") {
			return
		}
		if p.Assignee != nil {
			if *p.Assignee != "" && !c.assigneeExists(w, r, *p.Assignee) {
				return
			}
			if !c.taskPermit(w, r, p.Actor, "factory.task.assign", false, true) {
				return
			}
			if *p.Assignee != "" && !c.assignScope(w, r, p.Actor, *p.Assignee) {
				return
			}
			if !c.agentAssignsPerson(w, r, p.Actor, *p.Assignee, p.AssignReason) {
				return
			}
		}
		if p.Model != nil && !c.modelOverride(w, r, p) {
			return
		}
		if !c.reviewGateUpdate(w, r, r.PathValue("id"), &p) {
			return
		}
		v, err := c.Store.UpdateTask(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks/{id}/comments", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Comment
		if !decode(w, r, &p) {
			return
		}
		if !c.taskPermit(w, r, p.Actor, "factory.task.update", false, false) {
			return
		}
		if t, err := c.Store.Task(r.Context(), c.companyFrom(r), r.PathValue("id")); err == nil {
			p.Authority = c.hasAuthority(r.Context(), c.companyFrom(r), p.Actor, t)
		}
		v, err := c.Store.CommentTask(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
	// owner-comments-handled: a closed task takes no comment; the owner reopens it with the comment, or asks the
	// project lead about it.
	m.HandleFunc("POST /tasks/{id}/reopen", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Comment
		if !decode(w, r, &p) {
			return
		}
		if p.Actor != "" {
			http.Error(w, "only the owner reopens a closed task", 403)
			return
		}
		v, err := c.Store.ReopenTask(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks/{id}/ask-lead", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Text      string `json:"text"`
			RequestID string `json:"request_id"`
			// Attachments are images the person uploaded (POST /uploads; people-attachments).
			Attachments []messaging.Attachment `json:"attachments,omitempty"`
		}
		if !decode(w, r, &p) {
			return
		}
		company := c.companyFrom(r)
		t, err := c.Store.Task(r.Context(), company, r.PathValue("id"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		if strings.TrimSpace(p.Text) == "" && len(p.Attachments) == 0 {
			http.Error(w, "text required", 400)
			return
		}
		lead := c.teamLead(r.Context(), company, t.ProjectID, "")
		if lead == "" {
			http.Error(w, "the project has no lead to ask", 409)
			return
		}
		body := fmt.Sprintf("About task %s (%s, %s, assignee %s): %s", t.ID, t.Title, t.Status, t.Assignee, p.Text)
		v, err := c.ownerMessageTo(r.Context(), company, t.ProjectID, lead, body, "question", p.RequestID, p.Attachments...)
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks/{id}/actions", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Action
		if !decode(w, r, &p) {
			return
		}
		if p.Action == "start" || p.Action == "submit" || p.Action == "done" {
			c.personAction(w, r, p) // people-assignees
			return
		}
		if !c.taskPermit(w, r, p.Actor, "factory.task."+p.Action, false, false) {
			return
		}
		if c.agentHandsOff(w, r, p.Actor, r.PathValue("id"), p.Action) {
			return
		}
		if p.Action == "cancel" && p.Actor != "" {
			// An agent cancels a task it has authority over (hierarchy D2) or one it created.
			t, err := c.Store.Task(r.Context(), c.companyFrom(r), r.PathValue("id"))
			if err != nil {
				reply(w, nil, err)
				return
			}
			if t.CreatedBy != p.Actor && !c.hasAuthority(r.Context(), c.companyFrom(r), p.Actor, t) {
				http.Error(w, "authority over the task required to cancel it", 403)
				return
			}
		}
		if p.Action == "block" && c.dependencyWaitBlock(w, r, p.Actor) {
			return
		}
		if p.Action == "ready" {
			t, err := c.Store.Task(r.Context(), c.companyFrom(r), r.PathValue("id"))
			if err != nil {
				reply(w, nil, err)
				return
			}
			if !c.assigneeExists(w, r, t.Assignee) {
				return
			}
			if !c.reviewGateReady(w, r, t) {
				return
			}
		}
		v, err := c.Store.TaskAction(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks/{id}/submit", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Submit
		if !decode(w, r, &p) {
			return
		}
		if len(p.Submission.Artifacts) > 0 && !c.taskPermit(w, r, p.Actor, "factory.artifact.register", false, false) {
			return
		}
		if !c.taskPermit(w, r, p.Actor, "factory.task.submit", false, false) {
			return
		}
		if p.Actor != "" {
			t, err := c.Store.Task(r.Context(), c.companyFrom(r), r.PathValue("id"))
			if err != nil {
				reply(w, nil, err)
				return
			}
			if t.Assignee != p.Actor {
				http.Error(w, "only assignee can submit", 403)
				return
			}
		}
		v, err := c.Store.SubmitTask(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
	m.HandleFunc("POST /tasks/{id}/review", func(w http.ResponseWriter, r *http.Request) {
		var p tasks.Review
		if !decode(w, r, &p) {
			return
		}
		if !c.taskPermit(w, r, p.Actor, "factory.task.review", false, false) {
			return
		}
		if p.Actor != "" {
			t, err := c.Store.Task(r.Context(), c.companyFrom(r), r.PathValue("id"))
			if err != nil {
				reply(w, nil, err)
				return
			}
			if t.Assignee == p.Actor {
				http.Error(w, "assignee cannot accept own work", 403)
				return
			}
		}
		v, err := c.Store.ReviewTask(r.Context(), c.companyFrom(r), r.PathValue("id"), p)
		reply(w, v, err)
	})
}

// taskView is a task with why it does not run now (trigger-log-scheduling D3); the fields are added
// to every task read so clients and agents see the reason without a separate call.
type taskView struct {
	tasks.Task
	Reason  string        `json:"reason"`
	Clearer tasks.Clearer `json:"clearer"`
	Wait    *tasks.Wait   `json:"wait,omitempty"`
	// Tie is the task's tie to a node (node-ties).
	Tie *tasks.Tie `json:"tie,omitempty"`
	// Awaits is the decision or message it (or the dependency it waits for) is parked on (decision-waits).
	Awaits *tasks.Awaits `json:"awaits,omitempty"`
	// PersonItems are the task's open items that wait for a person (owner-items-one-source): "this task needs you"
	// means exactly one of them waits for you.
	PersonItems []storage.PersonItem `json:"person_items"`
}

// needs fills what the assignee's runs need from a node (node-agent D3) from the agent catalog.
func (c *Core) needs(company string, snap *tasks.Snapshot) {
	if a, ok := c.cat(company).Agents[snap.Task.Assignee]; ok {
		snap.Needs = tasks.NodeNeeds{Provider: a.Spec.Runtime.Provider, Labels: a.Spec.Labels, Resources: a.Spec.Resources}
		if len(snap.Task.Resources) > 0 && snap.Task.Kind != tasks.KindConversation {
			// throughput-signals: the task's node resources are added to the agent's.
			need := maps.Clone(a.Spec.Resources)
			if need == nil {
				need = map[string]int{}
			}
			for k, v := range snap.Task.Resources {
				need[k] += v
			}
			snap.Needs.Resources = need
		}
	}
}

// evaluate is evaluateIn for Core's own company.
func (c *Core) evaluate(snap tasks.Snapshot) tasks.Verdict { return c.evaluateIn(c.company(), snap) }

func (c *Core) evaluateIn(company string, snap tasks.Snapshot) tasks.Verdict {
	var a config.Agent
	a, snap.AgentConfigured = c.cat(company).Agents[snap.Task.Assignee]
	c.needs(company, &snap)
	if snap.AgentConfigured {
		b, _ := json.Marshal(a)
		caps := storage.AgentRunCaps(b)
		snap.AgentCap, snap.AgentProjectCap, snap.AgentConversationCap, snap.AgentSharedLimit = caps.Work, caps.WorkProject, caps.Conversation, caps.Shared
	}
	if snap.AgentConfigured && c.Store != nil {
		snap.MissingSecret = c.missingSecret(company, snap.Task.Assignee, a)
	}
	if snap.AgentConfigured && len(snap.QuotaPaused) > 0 {
		b, _ := json.Marshal(a)
		key := storage.QuotaKey(b, snap.Task.Assignee)
		if slices.Contains(snap.QuotaPaused, key) {
			snap.Paused = append(snap.Paused, "quota_key:"+key)
		}
	}
	return tasks.Evaluate(snap)
}
func (c *Core) agentExists(w http.ResponseWriter, company, name string) bool {
	if _, ok := c.cat(company).Agents[name]; !ok {
		http.Error(w, "valid assignee required", 400)
		return false
	}
	return true
}
func (c *Core) taskPermit(w http.ResponseWriter, r *http.Request, actor, operation string, create, assign bool) bool {
	if actor == "" {
		return true
	} // Existing shared service token authorizes owner requests; no agent identity isolation.
	a, ok := c.cat(c.companyFrom(r)).Agents[actor]
	if !ok {
		http.Error(w, "actor agent not found", 404)
		return false
	}
	d := a.Authorize(operation)
	if d.Effect != "allow" && !(d.Effect == "approval" && approvedOperation(r.Context(), operation)) {
		w.Header().Set("Content-Type", "application/json")
		status := 403
		if d.Effect == "approval" {
			status = 423
		}
		w.WriteHeader(status)
		write(w, d)
		return false
	}
	if create && !a.Spec.Communication.CanCreateTasks || assign && !config.CanAssign(c.cat(c.companyFrom(r)).Agents, actor) {
		http.Error(w, "agent communication permissions deny operation", 403)
		return false
	}
	return true
}

// assignScope refuses a task for an agent outside the actor's assignment scope (assign-by-hierarchy), naming the
// agent to give it to instead. The owner (no actor) assigns to anyone.
func (c *Core) assignScope(w http.ResponseWriter, r *http.Request, actor, assignee string) bool {
	if why := config.AssignRefusal(c.cat(c.companyFrom(r)).Agents, actor, assignee); why != "" {
		http.Error(w, "assignment outside your scope: "+why, 403)
		return false
	}
	return true
}

// Schedule dispatches the runnable tasks of every company Core serves.
func (c *Core) Schedule(ctx context.Context) error {
	for _, company := range c.companies() {
		if err := c.scheduleCompany(ctx, company); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) scheduleCompany(ctx context.Context, company string) error {
	if err := c.Store.ReconcileArtifactTasks(ctx, company); err != nil {
		return err
	}
	if err := c.Store.SyncReviewItems(ctx, company); err != nil {
		return err
	}
	ready, err := c.Store.Tasks(ctx, company, "", "READY")
	if err != nil {
		return err
	}
	pauses, err := c.Store.Pauses(ctx, company)
	if err != nil {
		return err
	}
	ready = withoutPaused(ready, pauses)
	// The dispatcher and why share one decision (trigger-log-scheduling D3): only a runnable verdict
	// dispatches (backoff, pauses, parks, dependencies, capacity and an idle task without new input wait).
	var runnable []tasks.Snapshot
	for _, t := range ready {
		snap, err := c.Store.TaskSnapshot(ctx, company, t.ID)
		if err != nil {
			return err
		}
		if v := c.evaluateIn(company, snap); v.Reason == tasks.ReasonRunnable {
			runnable = append(runnable, snap)
		}
	}
	// D4 order: priority, then the oldest unhandled trigger (the work waiting longest), then id. Dispatch
	// re-checks capacity, so a later task of a busy agent waits for the next tick.
	slices.SortStableFunc(runnable, func(a, b tasks.Snapshot) int {
		return cmp.Or(cmp.Compare(b.Task.Priority, a.Task.Priority), cmp.Compare(oldestTrigger(a), oldestTrigger(b)), strings.Compare(a.Task.ID, b.Task.ID))
	})
	for _, snap := range runnable {
		if err = c.dispatchTask(ctx, company, snap.Task, false); err != nil {
			return err
		}
	}
	now := c.Store.Now().Unix()
	if !c.ExplicitExits {
		return nil
	}
	// Review runs: the reviewer named by factory_exit_submit reviews the task while it stays IN_REVIEW.
	review, err := c.Store.Tasks(ctx, company, "", "IN_REVIEW")
	if err != nil {
		return err
	}
	for _, t := range review {
		if t.Reviewer == "" || t.Assignee != t.Reviewer || t.NotBefore > now {
			continue
		}
		snap, err := c.Store.TaskSnapshot(ctx, company, t.ID)
		if err != nil {
			return err
		}
		if snap.WakeSeq <= snap.HandledSeq || snap.CurrentRun != nil && snap.CurrentRun.Live() {
			continue
		}
		// A review that waits (an open escalation or decision, open dependencies) is not dispatched: the claim
		// re-check would end its run stale at once, and every tick would queue another one.
		if storage.StaleVerdict(c.evaluateIn(company, snap)) {
			continue
		}
		if err = c.dispatchTask(ctx, company, t, true); err != nil {
			return err
		}
	}
	return nil
}

// withoutPaused drops the READY tasks a company, project or agent pause covers. Their verdict is never runnable, so
// a tick does not load a snapshot of each one only to find the pause: a long paused backlog costs nothing. Quota,
// node and task pauses stay with tasks.Evaluate, and so does the reason shown by why.
func withoutPaused(ready []tasks.Task, pauses []storage.Pause) []tasks.Task {
	projects, agents := map[string]bool{}, map[string]bool{}
	for _, p := range pauses {
		switch p.Scope {
		case "company":
			return nil
		case "project":
			projects[p.Target] = true
		case "agent":
			agents[p.Target] = true
		}
	}
	return slices.DeleteFunc(ready, func(t tasks.Task) bool { return projects[t.ProjectID] || agents[t.Assignee] })
}

// oldestTrigger is the sequence of the task's oldest unhandled trigger (sequences grow with time).
func oldestTrigger(s tasks.Snapshot) int64 {
	if len(s.Pending) == 0 {
		return s.WakeSeq
	}
	return s.Pending[0].Seq
}

// dispatchTask dispatches the run of a READY task (or a review run of a task in review). Its brief is built
// at claim (trigger-log-scheduling D8), so the prompt stays empty here.
func (c *Core) dispatchTask(ctx context.Context, company string, t tasks.Task, review bool) error {
	a, ok := c.cat(company).Agents[t.Assignee]
	if !ok {
		return nil
	}
	p, err := c.Store.Project(ctx, company, t.ProjectID)
	if err != nil {
		return err
	}
	snapshot, hash, err := c.RunSnapshotIn(company, a)
	if err != nil {
		return err
	}
	provider := protocol.RuntimeProvider(a.Spec.Runtime.Provider)
	// A task's model override (set by an authority, validated against the assignee's provider then) applies
	// while it fits the current assignee's provider; one left by a reassignment is ignored with a feed event.
	// Without one the run takes the model of its kind: the agent's model, or its conversation model for a
	// conversation (conversation-model-and-codex-compact), with the kind's window (work-and-conversation-runs).
	options := a.RunOptions(t.Kind == tasks.KindConversation)
	ignoredModel := ""
	if t.Model != "" {
		if config.ModelFits(provider, t.Model) {
			options["model"] = t.Model
		} else {
			ignoredModel = t.Model
		}
	}
	model, _ := options["model"].(string)
	spec := protocol.RunSpec{ID: protocol.ID(), Project: t.ProjectID, Agent: t.Assignee, Provider: provider, Workspace: p.Workspace, Instructions: a.Instructions, TimeoutSeconds: int(a.Timeout.Seconds()), RuntimeOptions: options, ConfigHash: hash, ConfigSnapshot: snapshot, Skills: append([]string{}, a.AvailableSkills...)}
	if _, err = c.Store.Dispatch(ctx, company, t.ID, t.Version, spec); err == nil && ignoredModel != "" {
		return c.Store.AddFeed(ctx, company, storage.FeedItem{EventID: protocol.ID(), Type: "task.model_ignored", EntityID: t.ID, ProjectID: t.ProjectID, CreatedAt: c.Store.Now(), TaskID: t.ID, RunID: spec.ID, Agent: t.Assignee, Actor: "system",
			Summary: fmt.Sprintf("model override %s does not fit %s's provider %s; run %s uses %s", ignoredModel, t.Assignee, provider, spec.ID, model), Ref: ignoredModel})
	}
	if err != nil {
		if errors.Is(err, storage.ErrConflict) {
			return nil
		}
		if errors.Is(err, storage.ErrInput) {
			_, blockErr := c.Store.TaskAction(ctx, company, t.ID, tasks.Action{Version: t.Version, Action: "block", Reason: err.Error(), Actor: "system"})
			if blockErr != nil && !errors.Is(blockErr, storage.ErrConflict) {
				return blockErr
			}
			return nil
		}
		return err
	}
	return nil
}

// dependencyWaitBlock refuses an agent's block of a task that already waits on open dependencies and is held by
// nothing else (dependency-wait-escalations 3.1): waiting is not a manual block, which only the owner clears. The
// owner's block stays allowed. It reports whether it answered the request.
func (c *Core) dependencyWaitBlock(w http.ResponseWriter, r *http.Request, actor string) bool {
	company := c.companyFrom(r)
	if _, agent := c.cat(company).Agents[actor]; !agent {
		return false
	}
	t, err := c.Store.Task(r.Context(), company, r.PathValue("id"))
	if err != nil || t.Status != "READY" || t.BlockReason != "" {
		return false
	}
	waiting := []string{}
	for _, id := range t.Dependencies {
		if d, err := c.Store.Task(r.Context(), company, id); err == nil && d.Status != "DONE" {
			waiting = append(waiting, id)
		}
	}
	if len(waiting) == 0 {
		return false
	}
	http.Error(w, "task "+t.ID+" already waits on its dependencies ("+strings.Join(waiting, ", ")+") and starts by itself when they are done; "+
		"do not block it. If a stalled escalation asks about it, answer keep_waiting. To make it wait for other work, add that task as a dependency.", 409)
	return true
}
