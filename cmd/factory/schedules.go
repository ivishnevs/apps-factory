package main

import (
	"context"
	"fmt"
	"net/url"

	"appfactory/internal/worker"
)

const schedulesUsage = "schedules list [PROJECT] | schedules create JSON_FILE | schedules get ID | schedules update ID JSON_FILE | schedules enable|disable|delete ID"

// schedulesCommand manages recurring tasks (recurring-tasks): a schedule creates a READY task for its agent at every
// occurrence of its recurrence in the company's time zone.
func schedulesCommand(ctx context.Context, api worker.API, args []string) error {
	usage := fmt.Errorf("usage: factory %s", schedulesUsage)
	if len(args) < 2 {
		return usage
	}
	method, path := "GET", "/schedules"
	var body any
	var err error
	idPath := func(id string) string { return path + "/" + url.PathEscape(id) }
	switch args[1] {
	case "list":
		if len(args) > 3 {
			return usage
		}
		if len(args) == 3 {
			path += "?project=" + url.QueryEscape(args[2])
		}
	case "get":
		if len(args) != 3 {
			return usage
		}
		path = idPath(args[2])
	case "create":
		if len(args) != 3 {
			return fmt.Errorf("schedules create JSON_FILE (or - for stdin)")
		}
		method = "POST"
		body, err = jsonBody(args[2])
	case "update":
		if len(args) != 4 {
			return fmt.Errorf("schedules update ID JSON_FILE (with the schedule's version)")
		}
		method, path = "PATCH", idPath(args[2])
		var b map[string]any
		if b, err = jsonBody(args[3]); err == nil {
			delete(b, "request_id") // an update is checked by its version
			body = b
		}
	case "enable", "disable":
		if len(args) != 3 {
			return usage
		}
		method, path = "POST", idPath(args[2])+"/"+args[1]
	case "delete":
		if len(args) != 3 {
			return usage
		}
		method, path = "DELETE", idPath(args[2])
	default:
		return usage
	}
	if err != nil {
		return err
	}
	var result any
	if err = api.Do(ctx, method, path, body, &result); err != nil {
		return err
	}
	return printJSON(result)
}
