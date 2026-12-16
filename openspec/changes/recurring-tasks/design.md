# Design: recurring tasks

## D1. Rules are local slots

Every rule is a set of local times of day ("slots") on a set of weekdays: daily is one slot every day, weekly one slot on
the chosen days, hourly every N hours from `at` with N dividing 24 (so every day has the same slots). One resolution
function maps (date, slot, zone) to an instant: a doubled local time resolves to its first instant, a skipped one to the
instant of the jump. Daily, weekly and hourly therefore share one DST behaviour, tested in Europe/Warsaw and
America/New_York. Elapsed-time intervals (every 5 h counted in absolute time) were left out: they drift against the wall
clock at every DST change and differ from what people expect of "every 6 hours".

## D2. State: after, next_at

A schedule keeps `active_since` (created, enabled or recurrence changed) and `last_occurrence` (last handled). The next
occurrence is the first after max(both); `next_at` stores it for the tick's indexed query (`enabled=1 AND next_at<=now`).
At firing Core recomputes the latest occurrence in (after, now] with the current zone, so a stale `next_at` never
fires a wrong occurrence; changing the company time zone recomputes `next_at` in the same transaction.

## D3. Firing and idempotency

`FireDue` reads due schedules without a lock, computes each latest occurrence, asks Core to build the task (catalog
checks: agent exists, reviewer valid, templates rendered), then creates it through the task mutation path with
request_id `sched:<id>:<occurrence>`. Inside the company transaction (advisory company lock) it re-reads the schedule:
a changed version, a disabled schedule or an occurrence no longer after `last_occurrence` aborts without effect. A
second replica waiting on the lock then finds the stored mutation result and creates nothing. Firing does not bump the
schedule's version, so people's edits are not refused by Core's own firings; an edit racing a firing makes the firing
retry on the next tick.

## D4. Catch-up and overlap

Only the latest missed occurrence is created (no burst after downtime). Earlier open tasks are ignored: the owner wants
unprocessed work never to block a new cycle. The new task's `scheduled.previous_task_id` and description note link the
previous occurrence's task so the agent can read its result.

## D5. Failures

A build or create refusal (input, not found, conflict such as a team mismatch, forbidden) skips the occurrence: the
schedule records `last_error`, advances, and the feed gets `schedule.skipped` (an attention kind). Database errors are
returned to the tick, which logs and goes on (`isolate`), and the occurrence is retried on the next tick.

## D6. Pauses and authority

Pauses hold dispatch, not creation, so a paused project or agent still gets its READY task, which waits. Schedules are
managed by people with the member role (as task creation); agents reach no schedule route. Tasks are created by
`owner`, with the schedule creator's name as the person.
