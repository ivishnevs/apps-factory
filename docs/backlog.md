# Backlog

## Known issues

- **A run whose terminal event cannot be written on a full disk stays RUNNING, recorded 2026-12-07, not planned.**
  - *What happened.* In tvorog/whspr the main Mac's data volume filled up at 2026-12-06 23:51 while the developer ran
    the Watch 4/4 integration check (task 5f7f0770, run e449bb8b) with paired simulators. The node logged
    `worktree seal`, `session record` and "terminal event publication failed; lease recovery required" (spool write
    failed); the agent process was gone. Core kept the run RUNNING and the task `IN_PROGRESS live_run` for 1 h 25 min,
    past the run's 3600 s timeout, with no inspect escalation and nothing for the owner. Free space came back (2 GiB at
    00:00, 8.6 GiB at 01:14 after the owner deleted caches), but the lost terminal event was never sent again. At 01:17
    the owner ran `factory runs cancel`: Core ended the run `lost: missing from node inventory` and the task went
    `CANCELLED`, so it had to be reopened by hand. The agent's worktree was kept by the janitor (`stale_copy`).
  - *Four defects.*
    1. *A terminal event that fails to spool is dropped.* Direction: the worker keeps the terminal event in memory
       and retries it (spool or direct report) until Core accepts it, also after the disk recovers.
    2. *Core does not notice a run missing from the node's inventory.* The node stopped running it at 23:51, yet Core
       found out only when the run was cancelled, and did not enforce the RunSpec timeout either. Direction: Core
       reconciles RUNNING runs against the node's inventory on every heartbeat and ends a missing one as `lost`
       (infra), and ends runs past their timeout plus a grace.
    3. *A lost run ends its task as cancelled.* Freeing a dead run made the task terminal. The PM saw the cancelled
       task and at once created a re-run (f28ebbf9); the owner had reopened the original meanwhile, so two developers ran
       the same check on the same simulators until the duplicate was cancelled. Direction: a run that ends `lost` or
       `infra` returns its task to READY (no agent attempt counted), whoever triggered the reconciliation.
    4. *A full disk is not the owner's alert.* The node paused claims at the critical watermark, but the run in
       progress still filled the disk, and the owner learned of it from the stuck task. Direction: crossing the
       critical watermark raises an owner escalation with the largest consumers on the node.
  - Give it its own OpenSpec change when picked up; (1)–(3) can go together.

- **A task parked on a message from a parent that is parked on its children never wakes, recorded 2026-11-26, not
  planned.**
  - *What happened.* In tvorog/books the product manager split the goal "«Акт» on Flutter" into four child tasks and
    parked the parent with `parked:children`. One child, developer's OpenSpec proposal `add-stub-assets`, passed review
    at 14:29, and developer asked the PM (by message) to send the proposal to the owner for approval, then parked with
    `parked:message` from `product-manager`. At 14:31 the CEO approved the artifact `add-stub-assets-proposal` by
    delegation (`approval.resolved`). Nothing woke either task: the child waited for the PM's message, the PM waited for
    the child to finish. The dependent implementation task (`523d…`) stayed READY on `dependencies`. The project sat
    idle for over an hour until a person looked.
  - *Why.* Two gaps. (1) A parent parked on `children` is not woken by a message from a child, so a child cannot ask
    its parent anything without deadlocking. (2) An approval of the child's own artifact does not wake the child when
    it is parked on a message, although the approval is exactly what the message was about.
  - *Direction.* Core detects the cycle instead of prompts working around it: a message to an agent whose only open
    work is a task parked on `children` wakes that task (or its conversation); resolving an approval of an artifact
    owned by a parked task wakes that task with the verdict; and a project where every open task waits on another
    open task in the same project shows as stalled with the cycle named, in the board and in `factory tasks why`. Give
    it its own OpenSpec change when picked up.

- **An HTML artifact that touches `localStorage` renders blank in the web UI, recorded 2026-11-17, not planned.**
  - *What happened.* The approval card of a Stashy design task (artifact `stashy-home-design` v5-a/v5-b, 6 MiB
    self-contained prototypes) showed only the page background and the phone frame. The prototype's script begins
    with `const LS = window.localStorage;`.
  - *Why.* HTML artifacts are served with `Content-Security-Policy: sandbox allow-scripts` (`contentPolicy`,
    `internal/web/materials.go`) and framed with `sandbox="allow-scripts"`: an opaque origin, where reading
    `window.localStorage` or `sessionStorage` throws `SecurityError`. The script stops and nothing JS-rendered appears,
    in the inbox preview, the Library viewer and "open in a new tab" alike. The same file opened locally works.
    Granting `allow-same-origin` is not an option: it would give agent-written JS the person's session and the API.
  - *Fix when picked up.* (1) When serving `text/html` for viewing (not `download=1`), inject a small script at the
    top of `<head>` that replaces unavailable `localStorage`/`sessionStorage` with in-memory stores; test it next to
    `preview_sandbox_test.go`. (2) Catalog `app-design` skill: wrap storage access in `try/catch`, the page must work
    without storage. (3) The inbox iframe is 384 px tall (`h-96`, `web/src/components/app/inbox/artifact-preview.tsx`)
    while phone prototypes are ~876 px with a side column: make it taller or scale it. Needs an OpenSpec change.

- **The web UI has its own API layer in front of Core's API (`internal/web`), architectural, recorded
  2026-11-07, not planned.**
  - *How it came about.* The web started as `factory web`, a local program on the owner's Mac that held the owner
    token and called a remote Core. A backend-for-frontend kept the token out of the browser, merged several Core
    calls into one (`/api/overview`, task detail) and served a demo mode from fixtures. With SaaS (saas-web D1) Core
    serves the web itself and signs people in by session, but the layer was moved into Core's process
    (`cmd/factory/web.go`, `web.HandlerTransport`) instead of removed.
  - *Why it is a problem.* Core now has two APIs: `/api/*` for the browser (about 20 routes in
    `internal/web/server.go`) and its own API for the CLI, agents and nodes. The layer keeps its own allowlist of Core
    paths (`catalogPath` in `internal/tui/client.go`), which drifts. On 2026-11-07 `/decisions` was missing from it,
    so every decision card in the Inbox and the chat rendered empty, while Core served the decision fine (fixed in
    `9c0051e`). Each request is also serialised twice, and `/api/overview` makes about ten in-process HTTP calls every
    5 s per open tab.
  - *Target.* One API: browser, CLI, agents (MCP) and nodes call Core's HTTP routes, which differ only in how they
    authenticate (session cookie and CSRF, or a token). Then a service layer, then storage. The aggregates the layer
    builds (overview, task detail, catalog reads, `describe`) become Core endpoints that read in one query. Demo mode
    moves to a fake Core or frontend fixtures outside the production binary.
  - *Work when picked up.* Point the frontend at Core's routes, move the aggregates into Core, delete `internal/web`
    and the allowlist. It touches the whole frontend: give it its own OpenSpec change.

- **Project readiness does not check the project's toolchain, recorded 2026-11-13, not planned.**
  - *What happened.* In tvorog a reviewer run of advent-gift (a Go backend next to the iOS app) went to node mac2,
    which had no Go. The reviewer approved TVO-647 without building or testing ("there is no `go` in the review
    environment").
  - *Why it is a problem.* A node is "ready for a project" when it can read the repository; nobody checks the tools
    the project needs. Core routes by node labels (`macos`, `xcode`, …) and readiness, so it sends work to a node that
    cannot build or test it, and nothing tells people which tool to install.
  - *Direction.* The readiness check detects what the repository needs (`go.mod` → Go, `package.json` → Node,
    `*.xcodeproj` → Xcode, and so on for common ecosystems), with an optional explicit list in the project for unusual
    cases; a node missing a tool is not ready for that project, with the reason ("no go"), so work goes to another
    node and the node's status says what to install. Give it its own OpenSpec change when picked up.
  - *Seen again 2026-11-15: a Linux node joins a company of mixed iOS/Android projects.* tvorog added
    `factory-android-1` (Linux, Android SDK, no Xcode) for Android work. No project has `requires` and no agent has
    `labels`, so Core treats the Linux node like the Macs and could give it an iOS task (stashy, tracely, the iOS side
    of advent-gift and hermes-ai). The node was paused at setup for that reason.
    - Per project `requires` does not fit mixed projects: `xcodebuild` keeps Android work off the Linux node, and
      without it the project's iOS tasks can land there.
    - Agent `labels` (`spec.labels`, node-agent D3) route per agent, not per task. Doable today by catalog only: label
      the iOS agents `macos` (developer, developer-lite, reviewer, app-release, product-designer, launch-creative), add
      an `android-developer` agent labelled `android`, reassign open Android tasks to it, and state the split in the
      agents' `capabilities` so leads assign by them (capabilities are text for planning, they do not route). Limits:
      the split relies on leads assigning by capabilities (a mistake sends an Android task to a Mac, which is safe),
      and reviews of Android tasks still run on Macs. Applied to tvorog on 2026-11-15 (catalog v28; hermes-ai's Android
      tasks reassigned to android-developer) and the node unpaused.
    - The general fix stays the per-task toolchain check above: a run needs the tools of what it touches, and a node
      without them does not claim it. Note: `app-release` already has `labels: [play]`, which only tvorog-mac carries.
- **A reviewer can approve without re-running the submission's checks, recorded 2026-11-13, not planned.**
  - *What happened.* The same review accepted `go build` and `go test` "from the implementer's report".
  - *Owner's decision on the rule (2026-11-13).* Accepting a check from the report is allowed, but the verdict must
    say so per check with the reason, and people see it on the task. Not re-running because the environment lacks a
    tool is covered by the readiness issue above (the review should run on a node that can).
  - *Relation.* `approval-gates-merge` §4 makes an `approved` verdict cover every submitted artifact; checks
    (build, tests) are not covered there yet.

- **"duplicate?" flags a parent and its own subtask, recorded 2026-11-13, not planned.**
  - *What happened.* The same task 553cc263 ("prototype v4 — add kangaroo states, onboarding and chat") was flagged
    "duplicate?" against d0daebb9 ("prototype v4 — onboarding, AI chat and all kangaroo states"), the designer's
    subtask it created.
  - *Why it is a problem.* A coordination task and the subtask it delegates naturally share their title, so the
    similarity check raises false alarms people learn to ignore.
  - *Direction.* The duplicate check skips pairs linked by parent/child (and by origin task), and flags only tasks
    with no such link.

- **A task stalls when a run loses Core mid-way, recorded 2026-11-24, not planned.**
  - *What happened.* In tvorog the Cheflet redesign (546b6fb5) depends on the audit (5478feb2), which waited for the
    PM's onboarding subtask d00f37f9. On 2026-11-24 around 02:24–02:33 the PM ran on `factory-android-1`, whose socat
    forward to Core (127.0.0.1:8080 → main Mac :8445) was dropping connections. Push and `gh pr merge 9` were refused
    by the task-merge command shim: "connection refused" on 127.0.0.1:8080. The PM retried across runs 4–11 (about
    $1.9), then parked with `wait from: ceo, expects_unprompted` ("CEO will write after the owner answers"). The
    owner's decision on f09bea5e arrived at 14:39 and nobody woke the PM to retry the merge. The chain stood still until
    the owner noticed it and a directive was sent by hand at 15:2x; the merge then went through at once.
  - *Four defects.*
    1. *A wait with no one bound to answer.* `expects_unprompted` takes the agent's word that the other side will
       write, with no deadline and no escalation. Related events (a recorded decision on the task, Core reachable
       again) do not wake the task either. Direction: an `expects_unprompted` wait gets a default deadline that
       escalates to the manager, and a recorded decision the task proposed wakes it.
    2. *An infrastructure failure is handed to the agent.* "Core unreachable from the node" came back to the PM as an
       ordinary failed merge, so the agent spent runs retrying and writing handoffs. Direction: the shim reports a
       typed `core_unreachable` error, Core treats it as a node fault (the run ends `infra`, no agent attempt is
       counted), and the merge is retried once the node reaches Core again.
    3. *A node that cannot reach Core keeps claiming work.* `factory-android-1` stayed ready while its forward to Core
       was flapping. Readiness does not check that tools inside a run (the shim on 127.0.0.1:8080) can reach Core.
       Direction: the node probes the same loopback endpoint the shim uses and stops claiming work while it fails.
    4. *The owner did not see the agent's report.* The PM said it filed report 9b08ab92 "with an action for the
       owner", but `factory escalations` was empty and the owner only noticed the stall by the redesign not moving.
       Direction: a report that asks the owner to act lands in escalations (and Telegram), not only in the inbox.
  - Give it its own OpenSpec change when picked up; (2) and (3) can go together.

- **A session tie outlives a node that cannot take the run, recorded 2026-12-21, not planned.**
  - *What happened.* In tvorog a Trip Map backend task (4749302a) started on `mac2`, then got task `resources:
    {deploy: 1}` after the owner decided deploys run only on `tvorog-mac` (the only node declaring `deploy`). Its next
    run was session-tied to `mac2`: Core offered it to no other node, `mac2` could never claim it (no `deploy`
    capacity), and because `mac2` stayed online and unpaused the release timer never started. The run ended
    `unclaimed` after 15 minutes, a new queued run was tied the same way, and the PM escalated after 30 minutes.
    `POST /nodes/{id}/sessions/release` refused ("holds this session and is active"); it worked only after pausing
    `mac2` with `sessions: keep`, releasing that run and resuming the node.
  - *Defect.* Session affinity treats a holder as active by its online/pause state only. A holder whose labels,
    resources, drivers or project readiness can never satisfy the run is not able to take it and should count as
    inactive for that run (release at once, or start the timer), the same as "unable to run the agent". "Release now"
    should also work for a run its holder cannot take.
  - Give it its own OpenSpec change when picked up (session-affinity release on capability mismatch).

The NATS company-isolation issue (a node's NATS login could damage other companies' streams, and a
revoked node kept its login) is closed by `http-node-transport`: NATS is removed and nodes reach Core only through
signed HTTPS requests, checked per company and per node.

## Optional work

Optional work moved out of finished OpenSpec changes. Nothing here is planned; give an item its own
OpenSpec change when it is picked up.

## Terminal UI (from `owner-tui`)

- 6.7 Feed start without full history replay: start from a recent window and page back on demand. Verify: client test with a large feed.
- 6.8 Connection profiles: several Core URLs / companies with a switcher instead of one env file. Verify: config test.
- 6.9 Form for multi-field questions (options per field, free text). Verify: inbox test; golden.
- 6.10 Help overlay that scrolls on terminals under 30 rows. Verify: golden at 80x24.
- 6.11 Live CI status of a task's PR (not only the checks at submission). Verify: client test with fake forge data.
- 6.12 glamour markdown once the build image moves past Go 1.25.8. Verify: artifact preview golden.

## Company self-service (from `company-self-service`)

- 6.2 Terminal UI: read-only view of the catalog (optional).
