## ADDED Requirements

### Requirement: Schedules
People with the member role SHALL be able to create, list, update, enable, disable and delete schedules of their
company. A schedule SHALL name a project, an agent of the company's catalog, title and description templates, a
priority, a reviewer validated as for a ready task, and a recurrence: daily at a local time, weekly on given weekdays at
a local time, or every N hours with N dividing 24, on the company time zone's wall clock.

#### Scenario: Reviewer required
- **WHEN** a schedule is created without review_by, or with the assignee as reviewer
- **THEN** Core SHALL refuse it

#### Scenario: Another company
- **WHEN** company A has a schedule
- **THEN** company B SHALL neither see it nor get a task from it

### Requirement: Firing
Core SHALL create one READY task for the latest occurrence of each enabled schedule that is due and not yet handled,
with request_id `sched:<schedule>:<occurrence>`, recording the schedule, the occurrence and the previous occurrence's
task. An open task of an earlier occurrence SHALL NOT prevent the next one. After downtime Core SHALL create at most one
task per schedule. A disabled schedule SHALL create nothing, and enabling it SHALL NOT create occurrences missed while
disabled.

#### Scenario: Catch-up
- **WHEN** Core was down over four daily occurrences
- **THEN** it SHALL create one task, for the latest, linked to the previous task

#### Scenario: Two replicas
- **WHEN** two Core processes fire the same occurrence at once
- **THEN** exactly one task SHALL exist for it

#### Scenario: Daylight saving
- **WHEN** a daily 09:00 schedule spans a DST change
- **THEN** it SHALL fire at 09:00 local on both days; a doubled local time SHALL fire once at its first instant and a
  skipped one at the instant of the jump

#### Scenario: Skipped occurrence
- **WHEN** the schedule's agent has left the catalog at an occurrence
- **THEN** Core SHALL skip that occurrence, record the reason on the schedule, raise an attention feed event and fire
  the next occurrence normally

#### Scenario: Paused agent
- **WHEN** the schedule's agent or project is paused at an occurrence
- **THEN** the task SHALL be created READY and wait for the resume
