-- scheduler-idle-load: Core's tick asks for the open runs of an agent, of a workspace and of a node once per waiting
-- task. Without an index on the open runs each of these reads scanned the whole history of runs. Few runs are open
-- at a time, so the indexes stay small however long the history grows.
CREATE INDEX runs_open_agent ON runs(company_id, agent, created_at) WHERE status<>'ENDED';
CREATE INDEX runs_open_workspace ON runs(company_id, workspace) WHERE status<>'ENDED' OR unreleased=1;
CREATE INDEX runs_open_node ON runs(company_id, node_id, epoch) WHERE status IN ('CLAIMED','RUNNING','CANCELLING') OR node_held=1;
