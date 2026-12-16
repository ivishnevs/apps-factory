"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CalendarClock, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import Link from "@/components/app/link";
import { useConfirm } from "@/components/app/confirm";
import { EmptyState, ErrorState, LoadingRows, PageHeader } from "@/components/app/page";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { core, useTeams } from "@/lib/api/client";
import type { Project } from "@/lib/api/types";
import { ago } from "@/lib/format";

// Schedules (recurring-tasks): Core creates a READY task for the schedule's agent at every occurrence, on the
// company's time zone. An open task of an earlier occurrence never holds the next one back; after downtime only
// the latest missed occurrence is created. Owners and members list, create, pause (disable), resume and delete them;
// a changed template or recurrence is edited with `factory schedules update` (the CLI) for now.
interface Rule { kind: "daily" | "weekly" | "hourly"; at?: string; weekdays?: string[]; every_hours?: number }
interface Schedule {
  id: string; project_id: string; assignee: string; title: string; description: string; priority: number; review_by: string;
  recurrence: Rule; enabled: boolean; describe: string; next_at?: number; last_occurrence?: number; last_task_id?: string; last_error?: string; version: number;
}

const weekdays = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];
const useSchedules = () => useQuery({ queryKey: ["schedules"], queryFn: () => core<Schedule[]>("/schedules"), refetchInterval: 30_000 });
const when = (unix?: number) => (unix ? new Date(unix * 1000).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }) : "");

function NewSchedule({ open, onClose }: { open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const teams = useTeams();
  const projects = useQuery({ queryKey: ["projects"], queryFn: () => core<Project[]>("/projects") });
  const agents = (teams.data?.teams ?? []).flatMap((t) => t.agents.map((a) => a.name));
  const [f, setF] = useState({ id: "", project_id: "", assignee: "", title: "", description: "", review_by: "owner", kind: "daily" as Rule["kind"], at: "09:00", every_hours: 6, weekdays: ["mon"] as string[] });
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement>) => setF({ ...f, [k]: e.target.value });
  const submit = async () => {
    setBusy(true);
    setError("");
    const recurrence: Rule = f.kind === "hourly" ? { kind: "hourly", at: f.at, every_hours: Number(f.every_hours) } : f.kind === "weekly" ? { kind: "weekly", at: f.at, weekdays: f.weekdays } : { kind: "daily", at: f.at };
    try {
      await core("/schedules", { method: "POST", body: JSON.stringify({ id: f.id || undefined, project_id: f.project_id, assignee: f.assignee, title: f.title, description: f.description, review_by: f.review_by, recurrence }) });
      toast.success("Schedule created");
      void qc.invalidateQueries({ queryKey: ["schedules"] });
      onClose();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };
  const select = "h-10 w-full rounded-md border bg-background px-3 text-sm";
  return (
    <Sheet open={open} onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="overflow-y-auto">
        <SheetHeader>
          <SheetTitle>New schedule</SheetTitle>
          <SheetDescription>A task for the agent at every occurrence, in the company&apos;s time zone. {"{{date}}"} in the title or description is the occurrence&apos;s date.</SheetDescription>
        </SheetHeader>
        <div className="space-y-3 px-4 pb-6 text-sm">
          <label className="block space-y-1"><span>Project</span>
            <select className={select} value={f.project_id} onChange={set("project_id")}>
              <option value="">Choose…</option>
              {(projects.data ?? []).map((p) => <option key={p.id} value={p.id}>{p.name || p.id}</option>)}
            </select>
          </label>
          <label className="block space-y-1"><span>Agent</span>
            <select className={select} value={f.assignee} onChange={set("assignee")}>
              <option value="">Choose…</option>
              {agents.map((a) => <option key={a} value={a}>{a}</option>)}
            </select>
          </label>
          <label className="block space-y-1"><span>Title</span><Input value={f.title} onChange={set("title")} placeholder="Daily cycle {{date}}" /></label>
          <label className="block space-y-1"><span>Description</span><Textarea rows={5} value={f.description} onChange={set("description")} /></label>
          <label className="block space-y-1"><span>Reviewer</span><Input value={f.review_by} onChange={set("review_by")} placeholder="owner, an agent or member:USER" /></label>
          <div className="grid grid-cols-2 gap-3">
            <label className="block space-y-1"><span>Repeat</span>
              <select className={select} value={f.kind} onChange={set("kind")}>
                <option value="daily">Every day</option><option value="weekly">Weekly</option><option value="hourly">Every N hours</option>
              </select>
            </label>
            <label className="block space-y-1"><span>{f.kind === "hourly" ? "Starting at" : "At"}</span><Input type="time" value={f.at} onChange={set("at")} /></label>
          </div>
          {f.kind === "hourly" && (
            <label className="block space-y-1"><span>Every</span>
              <select className={select} value={f.every_hours} onChange={set("every_hours")}>
                {[1, 2, 3, 4, 6, 8, 12, 24].map((n) => <option key={n} value={n}>{n} h</option>)}
              </select>
            </label>
          )}
          {f.kind === "weekly" && (
            <div className="flex flex-wrap gap-2">
              {weekdays.map((d) => (
                <label key={d} className="flex items-center gap-1">
                  <input type="checkbox" className="size-4" checked={f.weekdays.includes(d)} onChange={(e) => setF({ ...f, weekdays: e.target.checked ? [...f.weekdays, d] : f.weekdays.filter((x) => x !== d) })} />{d}
                </label>
              ))}
            </div>
          )}
          <label className="block space-y-1"><span>ID (optional)</span><Input value={f.id} onChange={set("id")} placeholder="daily-cycle" /></label>
          {error && <p className="text-red-600">{error}</p>}
          <Button className="w-full" disabled={busy || !f.project_id || !f.assignee || !f.title.trim()} onClick={submit}>Create</Button>
        </div>
      </SheetContent>
    </Sheet>
  );
}

export default function Page() {
  const qc = useQueryClient();
  const confirm = useConfirm();
  const schedules = useSchedules();
  const tz = useQuery({ queryKey: ["time-zone"], queryFn: () => core<{ time_zone: string }>("/settings/company/time_zone"), staleTime: 60_000 });
  const [creating, setCreating] = useState(false);
  const zone = tz.data?.time_zone;
  const toggle = async (s: Schedule) => {
    try {
      await core(`/schedules/${encodeURIComponent(s.id)}/${s.enabled ? "disable" : "enable"}`, { method: "POST" });
      void qc.invalidateQueries({ queryKey: ["schedules"] });
    } catch (e) {
      toast.error(e instanceof Error ? e.message : String(e));
    }
  };
  const remove = async (s: Schedule) => {
    if (!(await confirm({ title: `Delete schedule ${s.id}?`, description: "No more tasks are created from it. The tasks it already created stay.", confirm: "Delete", destructive: true }))) return;
    try {
      await core(`/schedules/${encodeURIComponent(s.id)}`, { method: "DELETE" });
      void qc.invalidateQueries({ queryKey: ["schedules"] });
    } catch (e) {
      toast.error(e instanceof Error ? e.message : String(e));
    }
  };
  return (
    <>
      <PageHeader title="Schedules" description={`Recurring tasks, created on the company's time zone${zone ? ` (${zone})` : ""}.`}
        actions={<Button onClick={() => setCreating(true)}><Plus className="size-4" />New schedule</Button>} />
      {schedules.isLoading ? <LoadingRows /> : schedules.error ? <ErrorState error={schedules.error} /> : (schedules.data ?? []).length === 0 ? (
        <EmptyState icon={CalendarClock} title="No schedules" hint="A schedule gives an agent the same task every day, on given weekdays or every few hours." />
      ) : (
        <ul className="divide-y rounded-xl border bg-card">
          {(schedules.data ?? []).map((s) => (
            <li key={s.id} className="flex flex-wrap items-start gap-3 px-4 py-3">
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{s.title}</span>
                  <Badge variant="outline">{s.describe}</Badge>
                  {!s.enabled && <Badge variant="secondary">paused</Badge>}
                </div>
                <p className="text-xs text-muted-foreground">
                  {s.id} · {s.assignee} in {s.project_id} · reviewer {s.review_by}
                  {s.enabled && s.next_at ? <> · next {when(s.next_at)}</> : null}
                  {s.last_task_id ? <> · last <Link href={`/tasks/${s.last_task_id}`} className="underline">task</Link> {s.last_occurrence ? ago(s.last_occurrence) : ""}</> : null}
                </p>
                {s.last_error && <p className="text-xs text-red-600">Last occurrence skipped: {s.last_error}</p>}
              </div>
              <div className="flex items-center gap-2">
                <Switch checked={s.enabled} onCheckedChange={() => void toggle(s)} aria-label={s.enabled ? "Pause schedule" : "Resume schedule"} />
                <Button variant="ghost" size="icon" onClick={() => void remove(s)} aria-label="Delete schedule"><Trash2 className="size-4" /></Button>
              </div>
            </li>
          ))}
        </ul>
      )}
      <NewSchedule open={creating} onClose={() => setCreating(false)} />
    </>
  );
}
