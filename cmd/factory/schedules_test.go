package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"appfactory/internal/config"
	"appfactory/internal/core"
	"appfactory/internal/storage"
	"appfactory/internal/storage/storagetest"
	"appfactory/internal/tasks"
	"appfactory/internal/worker"
)

// TestSchedulesCLI (recurring-tasks): factory schedules create, list, get, update, disable, enable and delete.
func TestSchedulesCLI(t *testing.T) {
	ctx := context.Background()
	s, err := storage.Open(storagetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	agents, err := config.Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	c := &core.Core{Store: s, Agents: agents, Token: "owner"}
	server := httptest.NewServer(c.Handler())
	defer server.Close()
	api := worker.API{URL: server.URL, Token: "owner"}
	if _, err = s.CreateProject(ctx, storage.DefaultCompany, tasks.ProjectCreate{ID: "p", Name: "p", Workspace: "/tmp/cli-schedules"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cli := func(args ...string) string {
		t.Helper()
		return capture(t, func() error { return schedulesCommand(ctx, api, append([]string{"schedules"}, args...)) })
	}
	out := cli("create", file("create.json", `{"id":"cycle","project_id":"p","assignee":"demo","review_by":"owner","title":"Cycle {{date}}","recurrence":{"kind":"daily","at":"09:00"}}`))
	if !strings.Contains(out, `"describe": "daily at 09:00"`) {
		t.Fatal(out)
	}
	if out = cli("list", "p"); !strings.Contains(out, `"id": "cycle"`) {
		t.Fatal(out)
	}
	if out = cli("update", "cycle", file("update.json", `{"version":1,"priority":5}`)); !strings.Contains(out, `"priority": 5`) {
		t.Fatal(out)
	}
	if out = cli("disable", "cycle"); !strings.Contains(out, `"enabled": false`) {
		t.Fatal(out)
	}
	if out = cli("enable", "cycle"); !strings.Contains(out, `"enabled": true`) {
		t.Fatal(out)
	}
	if out = cli("get", "cycle"); !strings.Contains(out, `"version": 4`) {
		t.Fatal(out)
	}
	cli("delete", "cycle")
	if out = cli("list"); strings.TrimSpace(out) != "[]" {
		t.Fatal(out)
	}
	if err = schedulesCommand(ctx, api, []string{"schedules", "frobnicate"}); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}
