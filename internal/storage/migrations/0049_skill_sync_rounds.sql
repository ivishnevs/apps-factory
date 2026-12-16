-- skill-sync-node-fallback: one sync of a private source is a round; a node that cannot fetch it hands the round to
-- the next online node of the company that has not tried it, and the source fails only when every node failed.
ALTER TABLE skill_sync_jobs ADD COLUMN round_id text NOT NULL DEFAULT '';
CREATE INDEX skill_sync_jobs_round ON skill_sync_jobs(company_id, round_id);
