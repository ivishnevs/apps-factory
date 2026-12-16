# Task Engine

Core owns persistent projects, tasks, dependencies, attempts, comments, artifact references and
review decisions. Plans remain dynamic; there is no Manager -> Developer -> QA sequence in code.
A project has a unique ID, immutable canonical macOS workspace, name/description and version.
Project updates change name/description with an expected version. Use a single canonical path per physical
directory (Core cannot resolve host aliases).

Runs hold writer slots, not the project (task-worktrees D1). A run in the project workspace (agent
`spec.workspace.mode` shared or scratch, a project without `repo_url`, message runs, or a node without
`worktrees`) holds the project workspace path, so such runs of one project go one at a time. A task run in mode
`worktree` (its own branch `af/<task>…`) or `fresh_from_default` (reset to the freshly fetched default branch
at every run, no task branch) on a node with worktrees holds its own slot `<workspace>#task/<task>` and runs in
that task's worktree on the node, so tasks of one project run in parallel; the node serializes runs of one task
on its worktree (flock, process group, seal onto the local `refs/factory/wip/<task>`). After the seal the node
saves the task's local work (uncommitted files, honouring `.gitignore`, and commits on no origin branch) to the
service ref `refs/factory/wip/<task>` of the repository, through the same secret scan as every push and a 50 MB
per-file cap; the next run on any node restores those files (files, not commits) over the remote branch. Only work
that could not be saved (a secret finding, a file over the cap, no network or no repository access) ties the task
to its node (see [Node ties](#node-ties)); a `fresh_from_default` worktree never ties. The service ref is deleted
once the work is on the remote branch or the task closes.

A run of an agent that is not the task's implementer (a reviewer, QA, an accepting manager) works in a disposable
review copy checked out from the pushed head of the task branch, in its own directory, removed after the run. It
may do anything there (merge `origin/main`, run the tests), but it cannot push (no push URL, and a pre-push hook
that says "this is a review copy; your result is the verdict"), the node does not seal it, and Core ignores its
workspace report: a review never changes the task's workspace record, never ties the task and never touches the
implementer's worktree. When the branch is gone from the remote (the host deleted it after the pull request
merged), the copy is checked out at the implementer's last handed-over head (the exit's head Core recorded), which
the remote keeps under the pull request's refs. The copy is detached, so its exit facts carry the task branch's
pull request looked up by the branch name (`FACTORY_REVIEW_BRANCH`): an accepting manager's done sees the merged
pull request. A task with neither is not reviewable: the review run ends
`setup_failed` saying so. A project may list ignored directories (build or import caches) to copy into the review copy from the
task's worktree on that node: `review_carry` (the project's `workspace.review_carry`, `PATCH /projects/{id}
{"review_carry": [".cache"]}`), relative paths without `..`, empty by default; nothing else ignored by git (`.env`,
keys, local config) is ever carried.

## Lifecycle

BACKLOG -> READY -> IN_PROGRESS -> IN_REVIEW -> DONE.
IN_REVIEW can reject to REWORK; explicit ready returns it to the scheduler.
BACKLOG/READY/REWORK can be manually BLOCKED with a reason, then explicitly readied.
A run that ends without success leaves the task READY: it retries automatically after a backoff, or waits
behind an escalation's park (FAILED is retired; reliable-recovery). Reads present a READY task held by a
recovery escalation (`retries_exhausted`, `budget_exhausted`, `no_exit`, `inspect`, `workspace_diverged`) as
BLOCKED with block reason `escalation: <reason>: <summary>` (derived, not stored). CANCELLED and DONE are final.

Tasks may also declare `required_artifacts` with exact id/version/URI. Unsatisfied owner
approvals hold the task: it stays READY with reason `artifacts`, and reads present it as BLOCKED with an
`artifact:` block reason (not stored; migration 0028 converted stored ones). Approval releases it without
changing manual blocks, parks or a lost run that still holds the task. Dispatch and claim pin/check the
approved inputs; a revoked approval ends a still QUEUED run `stale`.

READY expresses permission to schedule; it does not assert prerequisites are satisfied.
All dependencies must be DONE. IN_REVIEW, failed, blocked and cancelled dependencies do not satisfy
this gate. Cross-project dependencies, duplicate/self edges and DAG cycles are rejected transactionally.
Dependencies/assignment/metadata can change before execution, after rejection or known failure.
They cannot change during active execution, review, final state, a lost run whose runtime may still run, or
an open inspection of a side-effect task.
Parent tasks must exist in the same project; parent assignment is immutable and does not imply an
execution dependency. OpenSpec change is a name; the node checks it on the task's checkout before each run.
Cycles are checked on "waits for" edges — a task waits for its dependencies and a parent for its children —
so a dependency that is the task's parent or reaches it is refused with 409 `cycle`, like any DAG cycle.

Tasks created through Factory MCP record `origin_task` and `origin_run` (from the run credential, never from
tool arguments). Creation is deduplicated: when an open task with the same origin task, the same title
(case-folded, whitespace collapsed) and an assignee of the same role exists, Core returns it with
`deduplicated: true` instead of creating another. Owner-created tasks are never deduplicated.

Scheduler dispatches READY tasks whose `why` verdict is `runnable`, by descending priority, then the oldest
unhandled trigger (the work waiting longest), then ID (trigger-log-scheduling D4). It atomically verifies the
task version, dependencies and slots, inserts the run and attempt, marks IN_PROGRESS and enqueues a
durable command; the run's prompt is built later, at claim. A unique active task-run index prevents duplicate dispatch. Queued/running runs
hold their writer slot (the `workspace_writer` index over the run's slot above) and their session
(`session_turn`); an agent runs at most `max_concurrent_runs` (and `max_concurrent_runs_per_project`) runs at
once. Different tasks, projects and agents run concurrently on node slots. A task may be IN_PROGRESS while its
run is still QUEUED for a node.

## Submission and review

A completed runtime turn implicitly submits the result to IN_REVIEW. It never marks DONE.
The owner or an authorized different agent reviews it. Named assignees cannot accept their own work.
Explicit submission in IN_REVIEW may attach summary, commit, declared checks and versioned artifact
references for the current run. Check statements are trusted per the agreed MVP specification.
Artifact references do not grant approval: see the separate [artifact approval/inbox workflow](artifact-approvals.md).
Reject requires feedback, persists a comment, sets REWORK and leaves execution paused until ready.
Rework resumes only this task's previous thread; other tasks start independent threads.

Each attempt persists RunSpec, task/attempt identifiers, provider, config hash/full resolved snapshot,
available skill names, session ID, timestamps, output and terminal status. Actual skill reads remain
observable runtime events; the skill list is the offered set, not a claim that every skill was used.
Runs have zero start/finish timestamps until they start and end.
Task events in the database preserve earlier submissions/review states even after rework. Broker entity
notifications carry bounded identity/status/version pointers; fetch snapshots/history through Core. Comments record review and
action reasons; artifact rows retain references per run/version.

## People's tasks

A task's assignee is an agent of the catalog or a person of the company, `member:<user>` (people-assignees), set in
the same field (create, `PATCH /tasks/{id}` `assignee`, `POST /tasks/{id}/reassign`; Core refuses a user who is not a
member). No new status and no new wait reason: Core dispatches no run for a person's task, and `why` says `idle`,
"assigned to NAME", with the person as clearer and their next step. Reassigning a task with a live run stops the run
first, as for any reassignment; reassigning a person's started task to an agent ("give it back") makes it READY for
the agent.

The person (or an owner of the company; the owner's CLI token and the operator act as the owner) moves it through
the statuses an agent's run would, with `POST /tasks/{id}/actions`:

- `start`: READY (or REWORK) → IN_PROGRESS, once its dependencies are DONE.
- `submit` with `summary` and `pull_request` (`#200` or its URL; required when the project has a repository) →
  IN_REVIEW, implementer the person. An agent `review_by` gets a review run (explicit exits) and returns the task with
  its verdict; a person or the owner reviews it with `POST /tasks/{id}/review`. Changes requested return it READY to
  the person with the feedback.
- `done` with `merged: true` after the approval: DONE, which releases the dependents (`dependency_done`). Core cannot
  see the forge, so the person confirms that the approved pull request is merged; done is refused without an approval.

Other members and agents get 403. Agents may read a person's task, message about it and depend on it; they may not
change its assignee, title or description, `ready`/`block`/`cancel` it, reassign it or name it in `replaces` (403 with the hint to message
instead). An agent assigns a task to a person only with `assign_reason` (or the reassign `reason`) citing the id of a
message that person wrote ("I'll do it myself"); the manager's chat brief tells it so and shows the writer as
`member:<user>`.

Dependents wait in the normal dependency wait ("waits for P, with NAME"), never as a `stalled` escalation. When a
person's task has not changed for the company's `people.remind_after` (default 72h; `GET|PUT
/settings/company/people`, `remind_after_minutes`, 1h–720h) while released tasks wait on it, the person gets one
reminder per episode (the task's `updated_at`; `person_reminders`, migration 0037) naming the waiting tasks; when the
last dependency of a person's READY task is done, they get "Your task is ready". Both are notifications to the
people's inbox (`owner`) that name the person.

`factory tasks list --assignee me` lists the signed-in person's tasks (for the owner's token: the company's
owners'); `factory tasks start ID VERSION`, `tasks submit-pr ID VERSION PR SUMMARY`, `tasks done ID VERSION
--merged`. The web board lists people in the assignee pickers, has "Mine" in the assignee filter, shows a person's
avatar on cards and the person's moves on the task; the TUI shows `@user` and filters with `a:people` or
`a:member:USER`.

## Explicit exits

With `FACTORY_EXPLICIT_EXITS=1` a turn no longer submits implicitly: each run ends with one exit tool
([contract](explicit-exits-contract.md), [tools](factory-mcp.md#explicit-exits)). Effects:

| Exit | Status | Assignee | Trigger / park |
| --- | --- | --- | --- |
| submit | IN_REVIEW | the named reviewer (its review run), else unchanged for the owner's review | `assignment` to the reviewer |
| handoff `approved` | READY | the implementer (merges, then done) | `assignment`; approval bound to `{pr_number, approved_head}` |
| handoff `changes_requested` | READY with `review_feedback` | the implementer | `assignment` |
| handoff (no verdict) | READY | `to` (may be itself; not progress then) | `assignment` |
| done | DONE (conversation: stays open) | — | dependents and the parent wake |
| ask | READY, shown BLOCKED | — | `ask` park, a question to the manager (locked categories: owner) |
| block | READY with the named tasks as dependencies (`blocked_on`), or BLOCKED on children | — | children: `children` park until the last child closes; otherwise ask |
| wait | READY | — | `wait` park until its time |

The owner's `factory tasks review` maps to a verdict: reject returns the task with the feedback, approve
returns a repository task to its implementer and ends a scratch one. Exits are refused with 410 when the run is
not the task's live run, and with 409 while authority input (for done: any trigger) is above the exit's
`ack_seq`; `done` of a repository task needs its pull request merged (squash and rebase merges pass), with
`review_after_conflicts: required` an approval of the merged head, unless an authority answered
`abandon_branch`. A turn without an exit is `no_exit`: an attempt, and an escalation to the assignee's manager
with retry (run again), reassign (to the answering manager; the owner's answer leaves the task unassigned until
`factory tasks reassign`), accept (keep status and assignee, nothing to run until new input) and cancel.

## Failure, retry and cancellation

Automatic retry (reliable-recovery D2–D3; owner decision 2026-10-14: autonomy first, dangerous or wasteful
cases are handled when they appear). When a task's run ends, the outcome table (`storage.Outcomes`, see Run
outcomes) decides in one place (`recoverTask`, after `syncTaskRun`):

- `failed`, `timed_out`, `idle_timeout`, `max_turns`, `setup_failed` count as an attempt
  (`attempts_no_progress`), `lost` does not; all of them apply the backoff: `fail_streak` + 1 and
  `not_before` = now + 1, 5, then 15 minutes. The task goes back to READY and the scheduler dispatches it
  after `not_before`, in the same workspace and session (the node's ResumePolicy may start a fresh one), with
  "Previous run: <outcome> (automatic retry)" and the previous result in the prompt. Its triggers are not
  consumed, so the retry handles the same work.
- `paused_out` (quota, auth, missing runtime) counts nothing: the task is READY again and runs when the pause
  lifts. `revoked` and `stale` keep today's behaviour (cancel → CANCELLED, kill switch → READY).
- `succeeded` ends the backoff; with progress (an exit that moved `exit_sha`, or submit, done or a handoff to
  another agent; every success without explicit exits) it also resets the attempts. Authority input (a
  directive, an owner `ready`, a `retry` answer) resets the counters, the backoff and today's budget.
- An end is applied once per run (`runs.recovered`): late events of the run change nothing.
- A failed merge is an ordinary attempt (task-worktrees D7): the implementer of an approved task whose merge
  failed (checks, branch protection, conflicts) exits `factory_exit_handoff` to itself with `merge_failed`
  (why). It counts an attempt with backoff (1, 5, 15 minutes) and the task runs again after `not_before`; the
  third failed merge in a row without progress parks the task with a `retries_exhausted` escalation.
  `merge_failed` before an approval, by another agent or to another agent is refused `invalid_exit`.
- Unmerged branches: once a day (and at Core start) Core lists tasks closed (DONE or CANCELLED) in the last 30
  days whose last exit facts show their branch ahead of the default branch with a pull request not merged and
  no `abandon_branch` answer; each gets exactly one `task.unmerged_branch` feed event (attention) addressed to
  the manager of its last assignee (`agent`), naming the PR and `factory abandon-branch TASK`.
- A task's `model` override (runtime-drivers D1, agent-configuration.md) reaches the run's `runtime_options`
  when it fits the assignee's provider; otherwise the run uses the agent's model and records
  `task.model_ignored`.
- Budget: every budget outcome (`succeeded` and all of the above except `revoked`, `paused_out`, `stale`,
  `unclaimed`, and losses caused by a node restart) counts in `task_budget` per task and company-local day
  (`factory time-zone ZONE`, an IANA name; UTC by default).
- Three attempts in a row without progress open a `retries_exhausted` escalation, 30 budget runs in a day (120 for a
  conversation task, which runs once per message or report it handles) a `budget_exhausted` escalation; the task stays READY behind the escalation's park. Answers `retry` (counters,
  backoff and today's budget reset, the task runs now), `reassign` (the owner leaves it unassigned to choose the
  new assignee; a manager takes it), on a task in review also `return` (back to its implementer as rework, with the
  escalation's cause as the review feedback), or `cancel`. Every escalation reason offers an answer other than
  `retry` and `cancel` that changes who acts or what they act on (a test asserts it). Releasing the task (`factory tasks ready`)
  has the same effect as `retry` and clears the escalation; reassigning it resets the counters for the new
  assignee. Authority input that arrived after the failing run was briefed (above its brief and the task's
  `handled_seq`) counts as a retry instead: no escalation, and the task runs with that input.
- Failure routing (contracts-at-the-boundary §2): a run that fails before its agent starts reports a failure code
  and who fixes it (`runs.failure_code`, `failure_fixer`; the task's handed-over head then in `failure_head`).
  `implementer` (`not_reviewable`: the task branch has no pushed head for a review copy; `restore_gone`: the saved
  work is gone from the remote) sends the task back to its implementer as rework with the cause in the review
  feedback and an assignment trigger, no attempt counted and no escalation; an implementer removed from the team, or
  the failed run's own agent, escalates `setup_blocked` to its manager. `owner` (`local_policy`, `secret_missing`,
  `skill`) opens one `setup_blocked` escalation to the owner at once, naming what to provide (answers `retry`,
  `reassign`, `cancel`). `node` follows node readiness; `none` (`lock`: git lock contention) the bounded retry.
  `workspace_diverged` keeps its own escalation. The same failure (code, or the text of an unclassified one) of the
  same agent's runs on the same handed-over head twice in a row is deterministic: it is not retried a third time but
  goes to the implementer when the task has handed-over work, else to a `setup_blocked` escalation.
- Lost runs: a run lost to a new node epoch, or missing from the node's inventory, is released. A run lost
  because the node went silent (or stopped past its timeout) may still be running: it keeps its writer slot
  (the project workspace or its task worktree), its session and its task (`live_run`, the run `unreleased`)
  until the node proves it gone — it registers a newer epoch (it kills the old epoch's process groups before it
  registers), sends a heartbeat without it, or reports the end of a run Core declared lost (a `revoked` or `lost`
  end is a confirmation, not an owner cancel). Then the task retries as above. Only an unreleased lost run holds its
  writer slot; nothing else of the project waits for it.
- Side effects (reliable-recovery D4): `side_effects: true` (task create/update JSON), or a `type: recovery,
  mode: inspect` policy rule of the run's agent (read from the run's config snapshot), marks a task whose runs
  act outside the workspace (publish, deploy). It is never retried automatically: any end other than
  `succeeded`, `paused_out`, `stale`, `unclaimed` or `revoked` parks that task alone with an `inspect`
  escalation (answers `retry`, `continue` — the effect happened, the next brief says so — or `cancel`); other
  tasks, the project and its workspaces keep running. `factory runs resolve RUN continue|retry|cancel EVIDENCE`
  answers it.

Late trustworthy terminal evidence still replaces a Core-decided `lost` end. `runs resolve` on a lost run whose
runtime may still run (no inspection) releases it: `retry` keeps it `lost` and the task retries after the backoff,
`continue` also resets the counters and tells the next brief that the run's work happened, `cancel` ends it
`revoked` and cancels the task. Reconciliations are audited (`run.reconciled`).

### Run outcomes

A run's status is its phase: QUEUED → CLAIMED (until `/start`) →
RUNNING → (CANCELLING while a stop is in flight) → ENDED. How it ended is only its outcome (`outcome` in run reads
and task attempts, `STATUS/outcome` in `factory show`), from the reliable-recovery table: `succeeded`, `failed`,
`setup_failed` (skills or `workspace_diverged` before the runtime started; with `node_fault` the node's environment,
see Node readiness), `change_missing` (the linked
OpenSpec change is not on the checkout: no attempt, escalated to the manager; never for a `spec` task, which
writes its change),
`timed_out`, `idle_timeout`, `max_turns`, `paused_out` (reported by the worker), `lost` (lease, start
window or node lost, or a worker's end without terminal evidence: no attempt), `revoked` (cancel, kill switch,
with the runtime's evidence) and `stale`/`unclaimed` (a queued run ended by a claim-time check or never claimed).
A node shutdown mid-run is `lost`, never `revoked`. Migration 0029 mapped UNKNOWN runs to `lost` and FAILED tasks
to READY; 0030 mapped the ended COMPLETED/FAILED/CANCELLED runs to ENDED (deriving a missing outcome from the old
status and result) and released tasks still BLOCKED on a released `run:` from before 0029 as the retry would. The
code that ends a run sets its outcome (the `run_phase` trigger refuses ENDED without one); late terminal evidence
on a lost run replaces `lost`, an owner's `runs resolve` does not. The attempt/backoff/budget flags of each outcome are `storage.Outcomes` and drive the automatic retry
above.

The hang detector stops a started run that has had no event for 30 minutes (see runtime-protocol.md, Idle
stop): it ends `idle_timeout`, a known failure, and its task is not cancelled. A worker's own
timeout reported as `outcome: timed_out` is handled the same way.

Task cancellation ends a queued run `revoked` immediately or sets CANCELLING for heartbeat-driven runtime
interruption; the task is CANCELLED whatever outcome the stopped run then reports. Writer reservation remains until a known terminal result; a lost run whose runtime may still
run keeps it until it is released, also when cancellation was requested. Calling runs cancel for a task-linked run also
updates its task. A completion racing a cancellation leaves the task CANCELLED, not accepted.

## Recurring tasks

A schedule creates a READY task for an agent at every occurrence of its recurrence (daily, weekly or every N hours on
the company time zone's wall clock), one task per occurrence (`request_id` `sched:<schedule>:<occurrence>`), at most one
after downtime, never held back by an earlier open occurrence. See [schedules.md](schedules.md).

## Versions and idempotency

Updates/actions/submit/review require the current task version; stale versions return 409.
Project update also requires version. Optional request_id records a payload fingerprint and the
original response in the mutation transaction. Same key/input replays that response; changed input
with the same key returns 409. A replay response can be older than current state: GET if needed.
CLI generates a fresh key per invocation unless a JSON mutation supplies request_id. CLI does not
blindly retry a failed HTTP request. Scheduler dispatch and Worker event replay are independently
idempotent. Invalid mutation rollback also rolls back dependency edits and events.

## Duplicate warnings

(task-duplicate-warnings) Core warns, never refuses, when two open tasks may cover the same work.

- **Covered work (`covers`).** A task lists the work it covers as keys: `<change>#<n.m>` (an OpenSpec `tasks.md`
  item), `<change>#<n>` (a group, covering its items), `pr#<number>`, `msg:<id8>` (a review finding or request).
  Core normalizes them ("PR #148" is `pr#148`). With none given Core infers them from the title and description
  (`covers_inferred`): a known change followed by items (`world-models 7.1–7.3`, `player-profile-and-xp task 3.2`,
  `<change>#4`), `tasks.md 3.2` with `openspec_change`, and `#148`, `PR 148` for pull requests. Known changes are
  the project's tasks' `openspec_change` and the changes done exits reported. A task without `openspec_change`
  that names exactly one known change gets it (`openspec_change_inferred`).
- **Replacement (`replaces`).** A create or update with `replaces: [ids]` (a split, a narrower re-plan) cancels each
  replaced task in the same transaction when the actor may cancel it (the owner, its creator or an authority over
  it, with `factory.task.cancel` allowed by policy) and it is not running (BACKLOG, READY, BLOCKED or REWORK, no live
  run, no open children, not the actor's own run task). The cancel comment and `replaced_by` name the new task,
  and open tasks that depended on it depend on the new task instead. A task already cancelled for an earlier part
  gets the new part as one more replacement and its dependents wait for that part too. A replaced task that stays
  open warns `original_open`. A done task cannot be replaced.
- **Warnings.** After a create, or an update that changes the title, `covers`, `openspec_change`, assignee or
  `replaces`, the answer carries `warnings` (and `duplicate_hint` when one is strong), each naming the other open
  task (id, title, status, assignee) and its reasons: `same_work_item` (overlapping keys, listed in `keys`),
  `same_title` (equal titles after lowercasing, removing milestone prefixes such as `3D-WQ2:` and ids, with the
  same assignee), `original_open` (a replaced task still open, or the parent left READY to run again by a split
  that is not its own run's decomposition; one task of a run warns about a given parent) and `same_change_open`
  (up to 10 open tasks of the same assignee and change, context only). Tasks created by the same run or under the
  same parent are not compared with each other.
- **Until answered.** A strong warning is kept (`task_duplicates`) and shows on both tasks as
  `possible_duplicates` (web board badge "duplicate?", TUI `≈dup`) and as an attention row
  `task.possible_duplicate` in the creator's feed (not sent to Telegram), until one of the tasks closes or a side
  marks the pair with `PATCH /tasks/{id}` `not_duplicate_of: [ids]` (any open status, no version needed when it
  is the only field; the web "Keep both" does it). A marked pair never warns again and reads list it in
  `not_duplicate_of`.
- **Cheap search.** `GET /tasks` filters `open=1`, `assignee`, `openspec_change`, `covers` (a group matches its
  items) and `query` (all words in the title); `compact=1` answers id, title, status, assignee,
  `openspec_change`, `covers`, dependencies and possible duplicates only. `factory_task_list` is compact unless
  `full: true`.

## CLI

```sh
mkdir -p .cache/my-project
./bin/factory projects create my-project "$PWD/.cache/my-project"
./bin/factory tasks create - <<'JSON'
{"id":"first-task","project_id":"my-project","title":"First task","description":"Reply TASK_ONE_OK; do not modify files.","assignee":"demo","request_id":"create-first-task"}
JSON
./bin/factory tasks create - <<'JSON'
{"id":"second-task","project_id":"my-project","title":"Second task","description":"Reply TASK_TWO_OK; do not modify files.","assignee":"demo","dependencies":["first-task"],"request_id":"create-second-task"}
JSON
./bin/factory tasks ready first-task 1
./bin/factory tasks ready second-task 1
./bin/factory tasks list my-project
./bin/factory tasks get first-task
# Once IN_REVIEW, use its current version from GET:
./bin/factory tasks review first-task VERSION accept
./bin/factory tasks attempts second-task
./bin/factory projects events my-project
```

Other commands: tasks update/submit ID JSON_FILE (or - for stdin), tasks block/cancel ID VERSION
[REASON], tasks review ID VERSION reject FEEDBACK, tasks model ID VERSION MODEL|- (the task's model override,
authority only), tasks events/comments ID,
projects get/list/events and projects update ID JSON_FILE. IDs are globally unique; use fresh IDs for
another demonstration. A native Worker must be running to execute scheduled runs.

## HTTP and authorization

POST/GET /projects; GET/PATCH /projects/{id}; GET /projects/{id}/events.
POST/GET /tasks; GET/PATCH /tasks/{id}; GET /tasks/{id}/attempts/events/comments;
POST /tasks/{id}/actions, /submit, /review. GET /tasks accepts project/status filters.
JSON contracts are defined in internal/tasks/types.go. Creation starts in BACKLOG.
Actions take {version,action,reason?,request_id?,actor?}; submit takes {version,run_id,submission,...};
review takes {version,accept,feedback?,...}. Clients cannot set arbitrary status.

All endpoints use the existing trusted owner/service token. Empty actor means owner authority.
Named task operations additionally evaluate factory.task.* policies and creation/assignment
communication permissions. Named submitters must be assignees, named reviewers cannot be assignees.
Denial returns 403; approval-required returns 423; no boolean approval bypass exists. Task creation
validates assignee configuration. Actor labels are caller-supplied metadata under the shared token,
not authenticated agent identity. Factory MCP and scoped agent credentials remain later work.

Operational limits: title <= 1 KiB, description <= 64 KiB, priority -1000..1000, <=128 dependencies,
and serialized run context <=900 KiB. Dependency/previous-result excerpts are bounded; full results
remain readable through task/attempt APIs. Oversized generated context blocks the task with a reason
rather than stranding an unpublishable broker command. Event feeds are not paginated yet.


Factory MCP extension: structured submit also accepts IN_PROGRESS for the current run, saving
only a draft. It keeps the run's writer slot; known runtime completion alone enables IN_REVIEW.
A successful completed run preserves an explicit draft instead of replacing it with final text.
See factory-mcp.md for run credentials, agent review and the audit endpoint. The legacy owner API
still permits caller-supplied actor labels; MCP derives identity exclusively from credentials.


Messaging extension: a blocking question asked during the active run is an `ask` park on the task that names
the asking run; reads show it as `wait_message_id` while it is open. A successful turn of that run becomes
READY instead of IN_REVIEW: held by the open park (presented as BLOCKED, `message: waiting for answer`), or
runnable if the question was already answered. A run that asked and then failed is applied like any failed
run (attempt, backoff, escalation) and the open park still holds the task. The answer clears the park and adds an `answer`
trigger; the next run resumes the same task thread and its brief carries the answer. No submission is
accepted while waiting. Cancellation, inspections and manual blocks keep their own handling; an answer does
not override them. See messaging.md.

## Why a task does not run

`factory tasks why ID` and `factory tasks why --project PROJECT` (add `--json` for JSON; HTTP
`GET /tasks/{id}/why`, `GET /projects/{id}/why`) print, for each non-terminal task, the first reason it does
not run now and who clears it. `tasks.Evaluate` is a pure function of a snapshot that Store loads in one
transaction; the scheduler dispatches only a `runnable` verdict and claim re-evaluates it
(trigger-log-scheduling D3).
`GET /tasks` and `GET /tasks/{id}` (and the Factory MCP task tools built on them) return every task with its
`reason` and `clearer`. When the task's run is QUEUED, `GET /tasks/{id}/why` adds `queued`: why no node claims
it yet (docs/runtime-protocol-v2.md). `GET /tasks/{id}/parks` lists the task's active parks (`?all=1` also the
cleared and overridden ones) with kind, ref, reason, who clears it and when it was set and cleared.

Order: `terminal`, `backlog`, `unassigned` (no assignee or not a configured agent), `live_run`, parks
(`parked:escalation` — an open escalation: retries or budget exhausted, inspection of a side-effect task, a
stall; `parked:inspect` — a park from before migration 0029;
`parked:ask` — unanswered blocking question; `parked:block` — manual or OpenSpec block, or the node's worktree
reset (cleared by `node`); `parked:children` — `factory_exit_block on_children`, cleared by the open children's
assignees (`agent:a,agent:b`, or `children` when unassigned): wait for them to close, or release it early with
`factory tasks ready ID VERSION`), `dependencies`,
`artifacts`, `backoff` (failed, automatic retry pending), `openspec` (a task in review whose linked change
fails Core's check, so its review run is not dispatched; a READY task is blocked at dispatch instead), `idle`
(IN_REVIEW, REWORK, a READY task without an unhandled trigger, and other states that wait for an explicit
action), `capacity` (the agent is busy on another
task, or another task's run — including a lost one whose runtime may still run — holds the project workspace's
writer slot; runs in
other tasks' worktrees never do), else `runnable`. The verdict also
lists the pending triggers the next run will be briefed on.

With registered nodes, node reasons come in too: `pinned_node_unavailable`, `no_capable_node` (no node has the
agent's driver, labels and resources) and `no_ready_node` (node-readiness: capable nodes exist, but each has a
readiness fault for the task's project — it cannot read the repository, lacks a tool the project `requires`, or a
run of the project failed there before its agent started). `no_ready_node` names every such node with its fault
and fix; it is not an escalation and spends no retries: the task waits, the owner's inbox gets a `no_ready_node`
alert while it lasts, and the first node to pass its check takes the task. A queued run says the same in its
`queued` reason (`no_ready_node`; per node `not_ready`).

### Node readiness

A run that ends before its agent started because of the node's environment — repository access (`Repository not
found`, credentials), the worktree, the runtime binary or a runtime refusing to start (`Native CLI binary … not
found`, Claude Code as root), the runtime's sandbox (bwrap, socat) or a missing required tool — is `setup_failed`
with `runs.node_fault` set (the node reports `fault` on the terminal event; Core also recognizes the texts older
nodes send, a `failed` run only when the runtime used no tokens). Such a run counts no attempt and no backoff, only
the daily budget (the guard against a node that passes its check and keeps failing); the task is offered to
another node at once, and a side-effect task is not inspected (nothing ran). The node gets a readiness fault for
the project (`node_readiness`, feed `node.not_ready`): offers, claims, queued reasons and the evaluator keep the
project's runs off it until its check passes (`node.ready`).

A project may declare `requires` (`["godot 4.7.2", "openspec", {"command": "node", "version": "20",
"version_args": ["-v"]}]`: a command on PATH and an optional minimum version read from `--version`). Core lists
every live project with a repository or requirements in the heartbeat answer (`checks`, each with a generation);
the node runs `git ls-remote` on the repository and each tool's version check, again when a check's generation or
contents change, and reports the results in its heartbeat (`readiness`). A repository or tool fault from a run is
re-checked at once; a runtime, sandbox or worktree fault (which the project check cannot see) after 10 minutes, and
every faulted check again every 10 minutes; "Check again" on the Nodes page (`POST /nodes/{id}/check`) asks at once.
A result older than a run's fault never clears it. A node that does not report readiness (an older version) has its
faults cleared by Check again, and its next run tests it. Runs also check the project's tools on the node before the
runtime starts (the claim answer carries `requires`).

## Trigger log and parks

Migration 0010 adds `task_triggers` and `task_parks` (trigger-log-scheduling D1–D2). Every cause writes its
trigger or park in its own transaction, and each appears in the feed (`task.trigger.<kind>`,
`task.parked.<kind>`, `task.unparked.<kind>`). Questions and artifact waits are no longer stored as status
BLOCKED: the `ask` park and the derived `artifacts` reason hold a READY task, and reads (task GET/list, MCP
task tools, `GET /tasks?status=BLOCKED`) present it as BLOCKED with `block_reason` and its `reason`. Manual,
children and UNKNOWN-run blocks are still stored.

- Triggers raise `tasks.wake_seq`: `ready` (ready action; authority when the owner acts), `created_ready`
  (`POST /tasks` with `ready: true`; an agent needs `factory.task.ready`), `assignment` (assignee changed),
  `owner_comment` (`POST /tasks/{id}/comments`, `factory tasks comment ID TEXT`, by the owner with authority or
  by another agent; the assignee's own comment never wakes its task), `review_result` (rejection), `answer`
  (a blocking question answered), `dependency_done` (once, when the last open dependency becomes DONE),
  `last_child_closed` (once, when the last open child becomes DONE or CANCELLED by any path),
  `artifact_approved` and `wait_ended` (a wait's timer; see Waits).
- Claim records the run's brief window `brief_from = handled_seq`, `brief_to = wake_seq` and builds the brief
  in the same transaction; a `succeeded` run sets `handled_seq = brief_to` (explicit exits replace this later).
- Claim re-checks the task (D6): a run that is no longer the task's current run, whose task was reassigned or
  cancelled, or whose `why` verdict (with the run itself ignored) is `terminal`, `backlog`, `unassigned`,
  `parked:*` or `dependencies` ends `stale` (no attempt, no backoff; feed `run.stale`) and the claim answers
  409 `{"drop": true}`; pauses, capacity and node reasons answer `{"retry": true}` and the run stays QUEUED.
  Reassigning a task whose run is still QUEUED ends that run `stale` at once and returns the task to READY.
- Reconciler (D5): a QUEUED run's command is resent after 1, 2, 4, 8, then 15 minutes (`<run>/<n>`), so a purged
  or restored command stream never strands work; a task run QUEUED for longer than `queue_ttl` (15 minutes)
  ends `unclaimed` (no attempt, no backoff; feed `run.unclaimed`) and its task is dispatched again.
- The brief (D8), built at claim: the task and its OpenSpec change; the previous run's outcome (every run after
  the first; with its last result when it did not succeed); directives and the triggers of the brief window
  with author, authority and their addressee when it was another agent (`task_triggers.addressee`, the
  assignee when the trigger was written; migration 0028); answers to blocking questions; review feedback; comments since the previous run;
  tasks created by earlier runs with their status; the branch log from the facts of the task's last exit
  (branch, commits ahead of the default branch, head, push and pull request state); dependencies with their
  results; approved artifact inputs; company and project rules; the review or exit instruction.
  `internal/storage/testdata/brief.golden` pins its format.
- Authority triggers (explicit-exits-authority D6–D7): directives, comments, answers to the task's questions
  and escalations, ready, assignment and review results by the owner or an agent with authority over the task
  (its assignee's managers, its delegator), and `artifact_approved` (a required version, or a new version of
  an artifact the task requires in another version). Approval decisions and system triggers are not. In the
  trigger's transaction an authority trigger overrides the task's interruptible parks — wait (interrupted), ask
  (the question is withdrawn as superseded), an exit block (its `blocked_on` dependencies go) and children —
  and clears the `retries_exhausted`, `budget_exhausted` and `no_exit` escalations; it counts as progress
  (attempts, fail streak, backoff and today's budget reset). `inspect`, the owner's manual block and OpenSpec or
  workspace-reset blocks keep the task until their own answer.
- Parks: `ask` (blocking question, cleared by its answer), `block` (manual or OpenSpec block, cleared by ready),
  `escalation` (an open escalation, cleared by its answer or when its condition goes away). Cancel and DONE
  override all active parks. `inspect` parks exist only from before migration 0029 (UNKNOWN runs).
- The migration backfills a `ready` trigger for READY tasks and parks for existing manual/OpenSpec blocks,
  unanswered blocking questions and UNKNOWN current runs.

## Board comments (owner-comments-handled)

The owner's comment on a task is the board's word: Core enforces its handling instead of relying on prompts
(migration 0034, `comment_outcomes`; with explicit exits; a conversation task takes the owner's chat as messages).

- **Every board comment gets an outcome.** An owner comment on an open, assigned task is owed by the task's runs
  (whoever runs it next, also after a reassignment): `done`, `forwarded` (to whom, with a note) or `declined` (with a
  reason the owner reads). The brief lists the open ones ("Board comments that need your outcome", with their ids);
  every exit (`submit`, `handoff`, `done`, `ask`, `block`, `wait`) carries `comments: [{comment_id, outcome, reason?,
  task_id?}]` and is refused with 409 `comments_unhandled` (the list and how to record each) while one has none. A
  run that ends without an exit (a crash, a timeout, no exit; a stop by the owner or Core does not count) leaves the
  comment open for the next run; after two such runs the stall sweep raises the owner alert `comment_unhandled`,
  which clears with the outcome.
- **Forwards go up the chain.** `factory_comment_forward {comment_id, note}` records `forwarded` and gives the comment
  verbatim, with the task link and the note, to the agent's manager: an open row on the manager's conversation task
  and one `board_comment` trigger. A manager that cannot act forwards it on, so a release comment on a developer's
  task reaches the lead without a parallel copy. A manager's (and the lead's) `done` names `task_id`, the task it
  created or changed for the comment.
- **The project lead sees every board comment, quietly.** The lead's conversation brief lists the project's board
  comments since its last run with their outcomes ("forwarded to manager by demo", "not handled yet by demo"); this
  wakes nothing, so a simple comment costs only the assignee's run. The lead (the project team's lead) is woken —
  the comment given to it on its conversation task — only when the outcome is `declined` (it confirms with its own
  decline or overrides with `done` and a task), when no outcome is `done` while the task is active past the team's
  `comment_outcome_within` (default `1h`; the stall sweep, once per comment), or at once when the comment is in a
  locked category (release, money, deletion, legal: named with the comment as `category`, or detected in its text
  by a fixed word list). A forward to a manager who is the lead and the lead's copy are one message. The lead cannot
  forward (the board wrote the comment): it records `done` with a task or `declined`; like everyone it cannot exit
  while a comment it was given has no outcome.
- **No comments on closed tasks.** Core refuses a comment on a DONE or CANCELLED task with 409
  `{"reason": "task_closed", "options": [reopen, ask_lead]}`. `POST /tasks/{id}/reopen {text, request_id}` reopens it
  READY for its assignee with the comment as its board comment (an authority `owner_comment` trigger);
  `POST /tasks/{id}/ask-lead {text, request_id}` sends the owner's question to the project lead with the task named.
- **Approval decisions with a comment (approval-comments-handled).** When the owner approves or rejects an approval
  (artifact, action or command) with a reason other than the default (`approved by owner`, or a bare `ok`, `lgtm`,
  `yes`, `approved`, `ок`, `да`, `одобрено`; a rejection's reason always counts), Core records the reason as a board
  comment on the approval's task, linked to it (`task_comments.approval_id`, migration 0040; the approval keeps
  `comment_id`), and the rules above apply as they are: the next brief lists it ("[on artifact approval … approved]"),
  every exit is refused until it has an outcome, the lead gets the quiet copy. The decision's `approval_decided`
  trigger is the one wake-up. A `done` outcome of such a comment needs `reason`: what was changed for it ("frame 1
  without the window"), shown on the approval. On a DONE or CANCELLED task the comment goes to the project lead's
  conversation (reason `closed`); an approval without a task, on a conversation task, decided by a delegate agent or
  revoked records no comment. Approval reads (`GET /approvals`, `GET /approvals/{id}`, the artifact approval of the
  task's materials) carry `comment: {id, status, outcome}` (status open, done, forwarded or declined; outcome in words,
  e.g. "done by launch-creative: frame 1 without the window" or "not handled yet by launch-creative").
- `GET /tasks/{id}/comments` carries each board comment's `category`, `approval_id` and `outcomes` (`agent`, `reason`:
  assignee, forward, declined, stalled, locked or closed, `status`: open, done, forwarded or declined, `note` (a
  decline's reason or what a done did), `to`, `task`, `at`).

## Owner console v0

- `factory status [PROJECT]` (`GET /status`): per project the task counts by status, active runs (including
  lost runs whose runtime may still run), how many tasks are runnable, every waiting task with its `why` reason and who clears it, and the
  inbox size.
- `factory watch [PROJECT] [--attention]` (`GET /feed`): the last 20 feed events, then new ones every 2 s; `!`
  marks events that need the owner.
- `factory log TASK` (`GET /feed?task=ID`): the whole feed history of one task.
- `factory show TASK`: the task, its `why` with pending triggers, dependencies, attempts, comments and the last
  10 feed events.

Every console command takes `--json` (`watch --json` prints one JSON object per event).

`GET /feed` filters by `project`, `task`, `attention=1` and `subtree=AGENT` and pages with `after`/`limit`. The
feed kinds and attention rules are in [reports and decisions](reports-decisions.md#event-feed-and-costs); the
Telegram channel in [messaging](messaging.md#telegram). `factory show` also lists each attempt's cost and the
task's total.

- `factory comment TASK TEXT [--urgent]`: an owner comment (authority input, `owner_comment`); `--urgent` sends an
  urgent directive that stops the running run.
- `factory run TASK [--review-by WHO]` / `factory retry TASK [--review-by WHO]`: the owner's `ready` at the task's
  current version (a BACKLOG, REWORK or held task runs now; counters and backoff reset). A task without a reviewer
  is refused ("Reviewer is required"); `--review-by` sets it first (an agent, `owner` or `member:USER`).
- `factory costs [--task T | --agent A | --model [M]] [--by task|agent|day|model|project | --day] [--since 24h]`.
- Task pause/resume/reassign/cancel are authority actions of `factory tasks …` (hierarchy); `reopen` and
  `reset-workspace` have no owner endpoint yet (a workspace reset is the `reset_workspace` escalation answer).

## Waits

`factory_exit_wait {reason, wake_at | after, deadline}` (waits-events-cost-cli D1) is the only way an agent
waits for the outside world. The wake time is at least `min_wait_interval` ahead (a `type: wait` policy rule,
15m..30m, default 15m), the deadline is required, not before the wake time and at most 14 days ahead; refusals are
409 `wait_too_short`, `deadline_required`, `wait_too_long`, `invalid_exit` with a hint. Consecutive waits without
progress form an episode (`wait_episodes`): a later wait cannot pass the first deadline (`past_episode_deadline`)
and the episode counts its waits. Progress (submit, done, a handoff), authority input and an answered wait
escalation end it.

The accepted wait parks the task (`parked:wait`, cleared by `time`; no run exists). The tick clears the park at
the wake time and adds a `wait_ended` trigger: the next run is briefed on it, checks the outside world itself and
continues or waits again. A timer that came due while Core was not running fires once on the first tick after.
When the deadline has passed at the wake, Core opens a `wait_deadline` escalation instead; a wait beyond
`max_waits` (policy, default 12) opens `wait_exhausted`. Both go to the assignee's manager with the answers
`extend` (a new episode: the task runs and may wait with a new deadline), `retry`, `reassign` (a manager's answer is
the hierarchy reassign action to that manager, with `task.reassigned` and an `assignment` trigger; the owner's
answer leaves the task unassigned for `factory tasks reassign`) and `cancel`. Authority input (a directive, an
authority comment, an owner `ready`, a reassignment, an owner or manager message on a conversation task) ends an
active wait at once (`task.wait_interrupted`) and the task runs; on a conversation task any new message does.
Task pause and reprioritize keep the wait (its timer and episode); a closed task ends its episode. Wait wakes are ordinary runs and count against the daily budget.

### Event waits (decision-waits)

A task that waits for something inside Factory parks on it instead of a timer, with the same tool:

- `factory_exit_wait {reason, decision_id}` parks on a decision of the task's project that is still `proposed` or
  `under_discussion` (`parked:decision`; a unique id prefix of 8+ characters is accepted). Recording it (approved,
  rejected) or withdrawing it (superseded) clears the park of every task parked on it and adds a `decision_recorded`
  trigger whose text is the outcome (the approved value and note, or the rejection reason); `under_discussion` wakes
  nobody. A decision already recorded is refused (`decision_recorded`, with the outcome), an unknown one
  `unknown_decision`. The park's clearer is the decision's addressee (the owner), so the task counts in the owner's
  "needs you"; the verdict carries `awaits {kind, decision_id, message_id, topic, who}`, the board says "Waits for
  your decision: TOPIC" and links to the decision's Inbox notice, and `GET /decisions/{id}` lists the waiting tasks
  (`waiting`). A dependent's `dependencies` verdict carries the root's `awaits` (with `task_id`, up to three levels).
- `factory_exit_wait {reason, from, topic?}` parks on the next message from an agent or the owner (`parked:message`,
  cleared by that sender). A message from that sender about the task (`task_id`), or about no task and addressed to
  the task's assignee, in the task's project, clears it — so does that sender's comment on the task — with a
  `message_received` trigger carrying the message into the brief. `Store.ParkOnMessage` parks a task this way from
  Core (a question answered with "I'll send details", inbox-badge-parity). A message from that sender to the assignee
  about the task that came while the task was not parked reached only the agent's conversation: when no trigger has
  carried it into a brief (and it is newer than the last one that did), the wait does not park; it adds the
  `message_received` triggers (at most five, the newest) and the task runs again with them (the result's `note` says
  so). Once a trigger carried them, a new wait on the sender parks as usual.
- `factory_exit_wait {reason, approval_id}` (approval-gates-merge) parks on an open approval of an artifact version
  the task produced (`parked:awaiting_approval`, cleared by people or the delegate holding it). Its decision moves the
  task ([artifact approvals](artifact-approvals.md#the-approval-holds-the-producing-task-approval-gates-merge));
  authority input does not override it, and it takes no deadline (the approval has its own expiry). An approved
  review of a task so held parks it the same way.
- Neither has a timer, an episode or `max_waits`. An optional `deadline` (at most 14 days ahead) never wakes the
  task: past it, the tick opens one `event_wait_deadline` escalation — to the owner for a decision or a message from
  the owner, else to the assignee's manager — with the answers `keep_waiting` (the park stays), `continue` (the park
  is overridden and the task runs now) and `cancel`. Authority input overrides an event park like a timed wait.
- A timed wait whose reason names an open decision of the project (an id or 8+ character prefix) is refused
  (`wait_on_decision`) with the hint to park on it with `decision_id`.

## Stall detection and escalations

Core's escalations reach people with Core's brief (what stopped, what each answer does, the cause) and share a topic
per agent and reason, so several of one broken agent are answered at once ([people-topics.md](people-topics.md)).

Once a minute Core's tick checks every released, non-terminal task (reliable-recovery D8):

- `stalled` — the task depends on a task that has no assignee or was cancelled (a cancelled dependency never
  becomes DONE), or on a planned task in BACKLOG that has not changed (status, assignee, priority, dependencies, or
  its own dependencies) for the company's `backlog_after` (default 24h; `GET|PUT /settings/company/stalls`,
  `backlog_after_minutes`, 1h–720h). This opens an **escalation** (below) per (task, dependency) to the assignee's
  manager, answers `keep_waiting` (the wait is planned: the escalation closes and does not reopen until the
  dependency changes or another `backlog_after` passes), `drop_dependency` ("Stop waiting for this task"; the former
  `unblock`, still accepted) or `cancel`. It clears itself when the dependency moves, is assigned and released, or
  closes. A task parked on its children (`parked:children`) stalls the same way on an open child: one escalation per
  (task, child), and `drop_dependency` releases the parent from its children park.
- A dependency on a person's task (`member:USER`, see [People's tasks](#peoples-tasks)) is never `stalled`, and a
  person's task raises no `idle` alert: the person gets a reminder instead.
- A task that waits on open dependencies is not blocked by hand: an agent's `block` of a READY task with open
  dependencies is refused (409) with the hint to keep the wait; the owner's block stays allowed. To hold a task
  for other work, add that work as a dependency.
- `sweep_failed` — a background sweep (stalls, unmerged branches, cost pricing) failed for one task or company:
  it is logged with company and task, a task gets one `task.alert.sweep_failed` per episode, and Core goes on with
  the other tasks and companies; only lost storage stops Core.
- `idle` — the task has an assignee and its `why` reason has been `idle` for 24 hours: one attention feed event
  `task.alert.idle` per episode (`task_alerts`, migration 0012), cleared with `task.alert_cleared.idle`.
- `no_progress` — the task's runs have made no progress (Failure, retry and cancellation) for 8 hours since
  the first run after its last progress: one attention event `task.alert.no_progress` per episode, cleared
  (`task.alert_cleared.no_progress`) and re-armed by progress or authority input. A task whose state says whom it
  waits for raises none (inbox-badge-parity): an active park of any kind, a last ended run whose exit waited, asked
  or blocked (so a timed "still waiting for the owner" loop and its next run raise nothing), or a verdict of open
  dependencies, capacity, a node wait or a pinned node; the wait shows where it belongs.
- `throughput` — work waits while node capacity is idle or unusable (throughput-signals, below).

Every active alert, whatever its kind, and every run to inspect is listed for the owner (`GET /alerts`,
`storage.ActiveAlerts`): kind, task and title, project, assignee, summary, since, the clearing action in words and,
for an alert the assignee's lead can act on (`no_progress`, `idle`, `stalled`, `inspect`), `with` that lead (for
`throughput`, the project's lead, who got the notice). A kind
Core does not describe yet is listed with its summary. The Inbox shows them as its Alerts section, and the pending
count counts the same items.

### Throughput signals

The stall sweep compares, per project, queued work with idle capacity (free work slots on online nodes that are
neither paused by the owner nor at a critical disk). Its causes come only from what Core already computes: the
reason of every QUEUED run (`GET /runs/{id}/why`: owner or quota pause, the agent's limit, a work or session tie,
and each node's answer: owner pause, critical disk (`node_disk_critical`), offline, driver, labels, readiness,
slots, resources), the capacity waits of tasks that have no run yet (the agent's limit, the project workspace, a
busy tied node, full nodes) and the dependency graph. Runs and tasks are grouped by reason and subject (the agent,
node, pause or project that holds them), so a reason added to the queued reasons is picked up unchanged. A reason
that only means the capacity is in use (all slots held, a resource held, the agent's limit, a tie to an active node)
counts only while some slot is idle; every other reason counts as it is. A gate is an open task that at least 3
released tasks wait on directly; the cause names them and everything behind it.

A cause seen by a sweep starts an episode (`throughput_causes`, migration 0037) that ends when a sweep no longer sees
it. Past the company's threshold (`throughput_after_minutes`, default 30, 5..1440; `GET|PUT
/settings/company/stalls`) Core raises one owner alert `throughput` on the first affected task (attention event
`task.alert.throughput`, cleared with `task.alert_cleared.throughput`) and sends the project's lead one notification
from `factory` per sweep listing the causes that became due, each with what would release it, e.g. "network-dev: 4
queued, limit 1, 4 free slots: raise the agent's limit … or reassign …", "1 run wait for hetzner-hel1: paused
(critical disk), disk critical, 4.9 GiB free (critical 5 GiB); released by itself at 14:30 UTC: free disk on
hetzner-hel1 …, or Release now its tied runs", "7 tasks wait behind MS-4 "QA verification" (READY, game-qa): …
drop or move the dependency …". The sweep never changes anything else. `GET /throughput[?project=]` lists the
current causes with `since` and `due`; the board shows them as Bottlenecks.

An escalation (reliable-recovery D5, migration 0017) is a park of kind `escalation` on the task (`why` shows
`parked:escalation` and who answers) plus a question from `factory` with the allowed answers as one
`single_choice` field. Its target is, until reporting chains exist, the configured agent with role `manager`
that has the fewest open escalations (then by name), else the owner. A manager's question goes to it as an
ordinary message run; unanswered for 24 hours it escalates to the owner, who can always answer. At most one
escalation is open per (task, reason, ref). Answering applies the answer, clears the park and adds an `answer`
trigger (authority when the owner answers); an invalid option is refused, and `cancel` on a task with open
children is refused with `needs_cascade` (the escalation stays open). A condition that goes away, or the task
closing, clears the escalation and withdraws its question (status `WITHDRAWN`). Feed: attention events
`task.escalation.<reason>`, then `task.escalation_answered.<reason>` or `task.escalation_cleared.<reason>`.

- `factory escalations [--all]` (`GET /escalations[?all=1]`) lists open (or all) escalations with their
  question id, target and answers.
- `factory answer MSG OPTION` answers an escalation question with one of its options (any single-choice
  question); other structured forms still use `factory inbox answer MSG JSON_FILE`.

Retry escalations (`retries_exhausted`, `budget_exhausted`) are described under Failure, retry and
cancellation.

## Owner controls

- Scope pauses (`factory pause`; one task is `factory tasks pause`, below): `factory pause --all | --project ID |
  --agent NAME | --quota-key KEY | --node NODE_ID [REASON]` (the positional
  forms `project ID` … still work), `factory resume …`, `factory pauses`
  (`POST /pauses`, `POST /pauses/resume`, `GET /pauses`; migration 0013): no new task or message run is
  dispatched in a paused scope; live runs continue. `why` shows `paused:company|project:<id>|agent:<name>|task`
  (after `artifacts`, before `backoff`) with the resume command. Pauses and resumes are feed events
  (`owner.paused` with attention, `owner.resumed`). A node pause (scope `node`, migration 0031) stops claims on
  that node only: its claims answer `{"retry": true, "reason": "paused"}`, its heartbeat answers `pause`, its live
  runs continue and other nodes keep claiming. A manager pauses an agent of its subtree into the same `agent`
  scope (`factory_task_pause {agent}`, `POST /agents/{name}/pause`); the owner's `factory resume --agent` ends it.
- Authority actions on one task (hierarchy): `factory tasks pause|resume ID VERSION [REASON]`, `factory tasks
  reassign ID VERSION AGENT [REASON]`, `factory tasks reprioritize ID VERSION PRIORITY`, `factory tasks cancel ID
  VERSION [REASON] --cascade` (owner; agents through Factory MCP with authority over the task, see
  agent-configuration.md#hierarchy). A task pause (`task_pauses`, migration 0032) shows `paused:task` and
  `paused_by`; pause and reprioritize leave parks active.
- Quota pauses: a worker event with `quota` pauses the agent's quota key (`spec.runtime.quota_key`, default the
  agent name; every agent sharing the key) until `resets_at` (unknown: 1 hour); a later reset extends it, an
  earlier one never shortens it. The tick ends expired pauses. `why` shows `paused:quota_key:<key>` cleared by
  `time`; `factory resume quota_key KEY` ends it early. Event `quota.paused` carries attention. Agents on other
  keys keep running. A new pause opens one `quota_paused` escalation whose scope is the key (no task, no task
  triggers; migration 0027 makes `escalations.task_id` nullable): a question to the owner with answers `wait`
  (claims resume at the reset) and `resume` (lift the pause now). It clears itself, withdrawing the question,
  when the pause ends (reset reached or `factory resume quota_key KEY`). Declared keys:
  `configs/quota_keys.yaml`.
- `factory stop [REASON]` (`POST /stop`) is the kill switch: it pauses the company and revokes every live run.
  A QUEUED run ends at once; a claimed or RUNNING run is asked to stop through its heartbeat. A run that ends
  `revoked` returns its task to READY instead of cancelling it (a turn that completes first is submitted as
  usual; a task the owner cancelled stays cancelled). `factory start` resumes the company.
- `factory rules company|PROJECT [TEXT|-]` shows or replaces standing rules (conventions, facts, fixed decisions;
  `GET|PUT /settings/company`, project `rules` in `PATCH /projects/{id}`, up to 8 KiB each). Every brief carries
  them; agents reread them with `factory_settings_get`.
- `factory pending` (`GET /pending/count`): inbox items, pending approvals, active stall alerts, runs to inspect,
  tasks in review, those waiting for the owner's review (`owner_reviews`), and the total of what the Inbox lists:
  its messages, the reviews for the owner and the alerts (`GET /alerts`; inbox-badge-parity).
- `factory answer MESSAGE_ID TEXT` answers a question without a structured form; `factory approve|reject
  APPROVAL_ID REASON` decides an approval. Structured forms still use `inbox answer ID JSON_FILE`.
- `GET /feed/stream` streams the feed as server-sent events (`id` = feed sequence; filters `project`, `task`,
  `attention`); a client reconnecting with `Last-Event-ID` or `?after=` receives every later row once. The
  stream is exempt from the server's write timeout.

## Work and conversation runs

An agent's work runs and conversation runs are limited separately (work-and-conversation-runs): `max_concurrent_runs`
counts work runs only, so a conversation never waits behind the agent's work unless the agent sets
`execution.conversation.share_work_limit`; `execution.conversation.max_concurrent_runs` optionally caps conversations
across projects. Nodes offer `conversation_slots` (node.yaml, default 1; a node that does not report them has none) on
top of `slots`: a conversation run takes a free conversation slot first, then a work slot; a work run never takes a
conversation slot and a run in a conversation slot holds no resource classes. A conversation task's clearer says in
plain words what its run does or waits for ("answering now: messages from producer and gameplay-dev (started 2 min
ago); newer messages are next", "waiting for a node: its session is on the paused node mini", "waiting for a free
conversation run: busy in Tools"); the chat shows it under the owner's unanswered message.

## Node ties

A task or a queued run may be tied to one node, for one of two reasons, and every view says it the same way:

| Tie | Shown as | Ends |
|---|---|---|
| `work` | "tied to NODE: its unsaved work is there" (with why it could not be saved) | when the work is saved remotely, or after the owner resets the workspace (`reset_workspace`) |
| `session` | "tied to NODE: its agent session is there" | automatically, the session-affinity timeout (default 90 min) after the node goes inactive |

Task views (`GET /tasks`, `GET /tasks/{id}/why`), queued-run reasons and the Nodes page carry `tie: {node,
node_name, reason, since, release, release_at, unsaved}`. A work tie outranks a session tie: the node holding the
work takes the run and starts a fresh session when the session is elsewhere. The old names stay for one release as
aliases of the tie: the verdict and escalation `pinned_node_unavailable` (a work tie whose node is removed, offline
past 30 min or unable to run the assignee), the queued reasons `pinned` (work) and `affinity` (session), the claim
refusals `pinned` and `affinity`, and the Nodes page's `tied.pinned` (now `tied.work`, with `waiting[].reason`).

## Session affinity

A run that continues a session (the (task, agent) session of a rework or re-review, or a conversation's next
message) is taken only by the node that holds the session — the node of the session's latest run — while that
node is active, however busy it is: other nodes are not offered the run and their claims are refused with retry
`affinity`; the queued reason says "tied to NODE: its agent session is there". When the holder becomes
inactive (offline, paused by the owner or by Core for a critical disk, removed, unable to run the agent, or not ready
for the run's project), a release timer starts (`session_locks`); a holder active again clears it. A critical disk
makes the holder inactive for work and review runs only: it still takes conversations (disk-pause-conversations), so a
conversation's session stays there unless its disk is below the conversation floor. "Release now" works for a
disk-paused node as for an owner-paused one.

Pausing a node that holds sessions asks what to do with them (node-readiness 4.1): `GET /nodes/{id}/sessions` lists
the sessions it holds for open tasks and the queued runs waiting for them; `POST /nodes/{id}/pause {"reason",
"sessions": "keep"|"release"}` keeps them until the release timeout (a short pause; the owner gets one
`node.paused_sessions` notice naming the waiting tasks and the release time) or releases them now. A queued
`affinity` run behind an inactive holder carries `holder` and `inactive` in its queued reason; the board and the
task show "Waits for NODE (paused) until HH:MM" (the board files it under Blocked, not To do), and "Release now"
(`POST /nodes/{id}/sessions/release`, with `{"run_id"}` for one run) lets another node take it with a fresh
session. A released lock stays released until the holder is active again or another node takes the session. When the company's timeout passes (default 90 minutes, `PUT
/settings/company/session_affinity {"release_minutes": N}`, 10 minutes to 7 days), any capable node takes the run,
starts a fresh session with the usual note, and the lock moves to it. A conversation run waits less
(work-and-conversation-runs): at most the company's conversation wait (default 10 minutes, `PUT
/settings/company/session_affinity {"conversation_wait_minutes": N}`, 1 minute to 24 hours, also on the Settings page)
from when it was queued, whether the holder is inactive or active without a free slot; then any node with a free slot
starts it fresh, and its brief opens with the conversation's recent history (its last inputs and run summaries) from
Factory. Runs without a session go anywhere. This is
the session tie; the work tie (above) is stronger: it is released only by saving the work remotely or by
`reset_workspace`. When a task is tied to one node by its work and another node holds its session, the node with
the work takes the run and starts a fresh session.

A node resumes a session only under the runtime account it ran under (session-continuity): after the node's login
changes and the owner accepts the new account, every older session starts fresh with the note. When the node ran
the session under the same account but the runtime no longer has it (its configuration directory was cleaned or
replaced), a task run ends `session_lost` before the runtime starts (no attempt, backoff or budget) and the owner
gets the `session_lost` escalation, which holds the task: `new_session` runs it in a new session with the context
from Factory, `retry` resumes the same session again (after restoring the directory or login), `cancel` cancels the
task. A conversation whose session is gone starts a new one without asking: its history is in Factory.
