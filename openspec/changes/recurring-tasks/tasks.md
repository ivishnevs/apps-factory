## 1. Core

- [x] 1.1 `internal/recurrence`: rules, validation, DST resolution, Next, Latest; tests (daily, weekly, hourly, skipped
      and doubled times in Europe/Warsaw and America/New_York, catch-up).
- [x] 1.2 Migration 0050 `schedules`; `storage` CRUD, `FireDue`, reschedule on time zone change; `schedule.skipped`
      attention kind; tests (catch-up creates one, open previous does not block, disabled does not fire, concurrent
      replicas create one, skip with reason, company isolation, zone change).
- [x] 1.3 Core: `/schedules` routes with catalog checks (assignee agent, reviewer required and valid), tick step in
      `maintain`; tests (API validation, tick with a paused agent, agent leaving the catalog, company isolation).

## 2. Surfaces

- [x] 2.1 `factory schedules list|create|get|update|enable|disable|delete`; test.
- [x] 2.2 Web Schedules page (list, pause/resume, delete, create); `/api/core/schedules`.
- [x] 2.3 docs/schedules.md, task-lifecycle and README.

## 3. Later

- [ ] 3.1 Agent tools for schedules (a lead managing its team's cycles), with authority checks.
- [ ] 3.2 Owner MCP tools, once the owner MCP creates tasks.
- [ ] 3.3 Editing templates and recurrence in the web form.
