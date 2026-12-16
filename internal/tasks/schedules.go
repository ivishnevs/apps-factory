package tasks

import (
	"strings"

	"appfactory/internal/recurrence"
)

// Schedule is a recurring task (recurring-tasks): at every occurrence of Recurrence, on the company time zone's wall
// clock, Core creates a READY task for Assignee in ProjectID from the templates. An open task of an earlier occurrence
// never holds the next one back; each task records its occurrence and the previous occurrence's task.
type Schedule struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Assignee  string `json:"assignee"`
	// Title and Description are templates: {{date}} is the occurrence's date (YYYY-MM-DD) in the company time zone.
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Priority    int             `json:"priority"`
	ReviewBy    string          `json:"review_by"`
	Recurrence  recurrence.Rule `json:"recurrence"`
	Enabled     bool            `json:"enabled"`
	// Describe is Recurrence in words ("daily at 09:00").
	Describe        string `json:"describe"`
	CreatedBy       string `json:"created_by"`
	CreatedByPerson string `json:"created_by_person,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	// ActiveSince is when the schedule was created, enabled or its recurrence changed: occurrences before it are
	// never fired.
	ActiveSince int64 `json:"active_since"`
	// LastOccurrence is the last occurrence handled (a task created, or skipped with LastError); LastTaskID the
	// task of the last created one.
	LastOccurrence int64  `json:"last_occurrence,omitempty"`
	LastTaskID     string `json:"last_task_id,omitempty"`
	LastError      string `json:"last_error,omitempty"`
	// NextAt is the next occurrence (unix seconds), 0 while disabled.
	NextAt  int64 `json:"next_at,omitempty"`
	Version int   `json:"version"`
}

// ScheduleCreate creates a schedule; Enabled defaults to true.
type ScheduleCreate struct {
	ID          string          `json:"id,omitempty"`
	ProjectID   string          `json:"project_id"`
	Assignee    string          `json:"assignee"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Priority    int             `json:"priority"`
	ReviewBy    string          `json:"review_by"`
	Recurrence  recurrence.Rule `json:"recurrence"`
	Enabled     *bool           `json:"enabled,omitempty"`
	RequestID   string          `json:"request_id,omitempty"`
}

// ScheduleUpdate changes a schedule at Version; nil fields stay. A changed recurrence or enabling starts from now
// (no occurrence before the change fires).
type ScheduleUpdate struct {
	Version     int              `json:"version"`
	Assignee    *string          `json:"assignee,omitempty"`
	Title       *string          `json:"title,omitempty"`
	Description *string          `json:"description,omitempty"`
	Priority    *int             `json:"priority,omitempty"`
	ReviewBy    *string          `json:"review_by,omitempty"`
	Recurrence  *recurrence.Rule `json:"recurrence,omitempty"`
	Enabled     *bool            `json:"enabled,omitempty"`
}

// Scheduled is the schedule occurrence a task was created for.
type Scheduled struct {
	ScheduleID string `json:"schedule_id"`
	// Occurrence is the occurrence's instant (unix seconds).
	Occurrence int64 `json:"occurrence"`
	// PreviousTaskID is the task of the schedule's previous created occurrence ("" for the first).
	PreviousTaskID string `json:"previous_task_id,omitempty"`
}

// DatePlaceholder is replaced in a schedule's title and description by the occurrence's local date.
const DatePlaceholder = "{{date}}"

// RenderTemplate replaces the placeholders of a schedule template.
func RenderTemplate(s, date string) string { return strings.ReplaceAll(s, DatePlaceholder, date) }
