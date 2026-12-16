-- recurring-tasks: a schedule creates a READY task for its assignee at every occurrence of its recurrence, on the
-- company time zone's wall clock. body is the tasks.Schedule; next_at (unix seconds) is its next occurrence, which
-- Core's tick compares with now; the idempotency of an occurrence is its task's request_id sched:<id>:<occurrence>.
CREATE TABLE schedules (
  company_id text NOT NULL REFERENCES companies(id),
  id text NOT NULL,
  project_id text NOT NULL,
  enabled bigint NOT NULL DEFAULT 1,
  next_at bigint NOT NULL DEFAULT 0,
  body json NOT NULL,
  created_at bigint NOT NULL,
  PRIMARY KEY (company_id, id),
  FOREIGN KEY (company_id, project_id) REFERENCES projects(company_id, id)
);
CREATE INDEX schedules_due ON schedules(company_id, next_at) WHERE enabled=1;
