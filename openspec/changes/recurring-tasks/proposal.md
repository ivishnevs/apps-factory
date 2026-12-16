Status: implemented 2026-12-16 (migration 0050; see tasks.md). Asked by the owner: a team lead gets a "daily cycle" task
every day and creates its child tasks itself; the feature is generic (any agent, any project).

## Why

Work that recurs (a daily research cycle, a weekly review, a check every few hours) has to be created by hand today,
or by an agent remembering to. Nothing in Factory creates a task on a clock. Timed waits (timer-waits) wake an existing
task, they do not create new work.

## What Changes

- **Schedules.** A schedule names a project, an agent, title and description templates (`{{date}}`), a priority, a
  required reviewer and a recurrence: daily at HH:MM, weekly on given weekdays at HH:MM, or every N hours (N divides
  24), on the company time zone's wall clock, deterministic across DST changes. It can be enabled and disabled.
- **Firing.** Core's tick creates each due occurrence's task READY, once (request_id `sched:<id>:<occurrence>` in the
  company transaction, safe with several Core replicas), at most one after downtime (the latest missed occurrence),
  never held back by an open task of an earlier occurrence. The task records its schedule, occurrence and the previous
  occurrence's task; its description names that task and its status. An occurrence that cannot be created is skipped
  with its reason and an attention feed event.
- **Surfaces.** HTTP `/schedules` (member role, company-scoped), `factory schedules ...`, a web Schedules page (list,
  pause/resume, delete, create), docs/schedules.md.

## Impact

- New table `schedules` (migration 0050), package `internal/recurrence`, `storage.FireDue`, Core tick step.
- `tasks.Task.scheduled` (body JSON, no migration).
- Changing the company time zone recomputes schedules' next occurrences.
- Not in this change: schedule tools for agents, owner MCP tools (the owner MCP has no task creation either),
  people (member) assignees, monthly or cron-style rules, editing templates in the web form.
