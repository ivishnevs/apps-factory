# Recurring tasks (schedules)

A schedule makes Core create the same task for an agent on a recurrence: "every day at 09:00, a *daily cycle* task
for the lead of project P". Any agent of the company and any project can have schedules. OpenSpec change:
`openspec/changes/recurring-tasks`.

## A schedule

| Field | Meaning |
|---|---|
| `id` | optional; generated when empty |
| `project_id` | the project the tasks are created in |
| `assignee` | an agent of the company's catalog (a team project takes only its team's agents, as for tasks) |
| `title`, `description` | templates: `{{date}}` is the occurrence's date (YYYY-MM-DD) in the company time zone |
| `priority` | -1000..1000, as for tasks |
| `review_by` | required: every task is created READY, and Core requires a reviewer for a ready task. Checked like a task's (`checkReviewBy`): another agent, `owner` or `member:USER` |
| `recurrence` | `{"kind":"daily","at":"09:00"}`, `{"kind":"weekly","at":"18:30","weekdays":["mon","thu"]}` or `{"kind":"hourly","every_hours":6,"at":"00:00"}` |
| `enabled` | default true; a disabled schedule creates nothing |

Read-only fields: `describe` (the recurrence in words), `next_at` (next occurrence, unix seconds; 0 while disabled),
`last_occurrence`, `last_task_id`, `last_error` (why the last occurrence was skipped), `active_since`, `version`.

## Times

Times are on the wall clock of the company's time zone (`factory time-zone ZONE`, UTC by default). Every recurrence is
a set of local times of day on a set of weekdays; `every_hours` must divide 24, so its slots (counted from `at`) are the
same local times every day.

Daylight-saving changes are handled deterministically:

- a 09:00 schedule fires at 09:00 local on both sides of a change;
- a local time that occurs twice (the clock goes back) fires once, at the first of the two instants;
- a local time that does not exist (the clock jumps forward over it) fires at the instant of the jump (02:30 fires
  at 03:00 on the night of the jump).

Changing the company time zone moves every schedule's next occurrence to the new wall clock.

## What Core does

Core's one-second tick (`maintain`) creates the due occurrences' tasks of every company it serves, before it
dispatches, so a new task can start in the same tick.

- **One task per occurrence.** The task is created with `request_id` `sched:<schedule>:<occurrence unix>` in the
  company's transaction, after re-reading the schedule under the company lock. Two Core replicas, a retried tick or a
  restart never create a second task for the same occurrence.
- **Catch-up creates at most one.** After downtime only the latest missed occurrence gets a task, never a burst.
  Occurrences before the schedule was created, enabled or its recurrence changed are never created.
- **Overlap never blocks.** An open task of an earlier occurrence does not hold the next one back. Each task records
  `scheduled: {schedule_id, occurrence, previous_task_id}`, and its description ends with a note naming the
  schedule, the occurrence and the previous occurrence's task with its status then, so the agent can read yesterday's
  result (and is told when that task is still open).
- **Pauses.** A paused company, project or agent does not stop the task from being created: the READY task waits like
  any other paused task (pauses hold dispatch, not creation) and runs on resume. To stop the tasks themselves, disable
  the schedule.
- **Skipped occurrences.** When the task cannot be created (the agent left the catalog, the reviewer is no longer
  valid, the agent's team no longer matches the project), that occurrence is skipped: `last_error` says why, the feed
  gets an attention event `schedule.skipped`, and the schedule goes on with its next occurrence (it does not retry
  every second).
- Tasks are created by `owner` (with the name of the person who created the schedule, when one did). Deleting a
  schedule keeps its tasks.

## API and CLI

The routes need the member role, like task creation; every route is scoped to the request's company. Agents have no
schedule tools in this version.

| Route | CLI |
|---|---|
| `GET /schedules[?project=P]` | `factory schedules list [PROJECT]` |
| `POST /schedules` | `factory schedules create JSON_FILE` |
| `GET /schedules/{id}` | `factory schedules get ID` |
| `PATCH /schedules/{id}` (`version` plus the fields to change) | `factory schedules update ID JSON_FILE` |
| `POST /schedules/{id}/enable`, `/disable` | `factory schedules enable|disable ID` |
| `DELETE /schedules/{id}` | `factory schedules delete ID` |

```sh
./bin/factory schedules create - <<'JSON'
{"project_id":"research","assignee":"research-lead","review_by":"owner",
 "title":"Daily cycle {{date}}","description":"Plan today's research and create the child tasks.",
 "recurrence":{"kind":"daily","at":"09:00"}}
JSON
```

The web app has a **Schedules** page: the list with next run, last task and the last skip reason, pause/resume,
delete and a form for a new schedule. Editing templates is done with `factory schedules update` for now.
