package storage

import (
	"context"
	"strings"
	"testing"
)

// TestOpenRunsUseIndexes: the open runs the scheduler asks for per waiting task come from the partial indexes, not from
// a scan of the run history. Sequential scans are off because the planner prefers them on an empty table.
func TestOpenRunsUseIndexes(t *testing.T) {
	s := engineStore(t)
	ctx := context.Background()
	tx, err := s.begin(ctx, DefaultCompany)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL enable_seqscan=off"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ index, query string }{
		{"runs_open_agent", "SELECT id FROM runs WHERE company_id='c' AND agent='a' AND status!='ENDED' AND coalesce(task_id,'')!='t'" + kindWork.filter() + " ORDER BY created_at LIMIT 1"},
		{"runs_open_workspace", "SELECT id FROM runs WHERE company_id='c' AND workspace IN ('a','b') AND (status!='ENDED' OR unreleased=1) AND coalesce(task_id,'')!='t' ORDER BY unreleased DESC,created_at LIMIT 1"},
		{"runs_open_node", "SELECT spec,slot FROM runs WHERE company_id='c' AND node_id='n' AND epoch=1 AND (status IN ('CLAIMED','RUNNING','CANCELLING') OR node_held=1) ORDER BY seq"},
	} {
		rows, err := tx.QueryContext(ctx, "EXPLAIN "+tc.query)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err = rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if !strings.Contains(plan.String(), tc.index) {
			t.Errorf("%s is not used:\n%s", tc.index, plan.String())
		}
	}
}
