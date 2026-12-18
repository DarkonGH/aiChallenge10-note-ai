import type { Note, Plan } from "./types";

/** A completed read-only agent tool call, kept for rendering in the UI. */
export interface AgentToolResult {
  id: string;
  name: string;
  ok: boolean;
  result: unknown;
}

export interface MatchedNote {
  noteId: number;
  title: string;
  tags: string;
  snippet: string;
  score: number;
}

export interface SearchNotesResultView {
  notes: MatchedNote[];
  count: number;
}

export interface PlansResultView {
  plans: Plan[];
  count: number;
}

const READ_ONLY_TOOLS = new Set(["search_notes", "get_note", "list_plans", "count"]);

/** Whether a tool result is useful as a card in the chat before the final answer. */
export function isReadOnlyTool(name: string): boolean {
  return READ_ONLY_TOOLS.has(name);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function text(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function finiteNumber(value: unknown): number | null {
  const n = typeof value === "number" ? value : typeof value === "string" ? Number(value) : NaN;
  return Number.isFinite(n) ? n : null;
}

function numberValue(value: unknown): number {
  return finiteNumber(value) ?? 0;
}

/** RAG chunk text starts with "Заголовок:"/"Теги:" lines that are rendered separately. */
function cleanSnippet(value: string): string {
  const lines = value.split("\n");
  let start = 0;
  while (start < lines.length && /^(Заголовок|Теги):\s*/.test(lines[start])) {
    start += 1;
  }
  const body = lines.slice(start).join("\n").trim();
  return body || value.trim();
}

function asNote(raw: unknown): Note | null {
  if (!isRecord(raw)) return null;
  const id = numberValue(raw.id);
  if (id <= 0) return null;
  return {
    id,
    title: text(raw.title),
    body: text(raw.body),
    tags: text(raw.tags),
    created_at: text(raw.created_at),
    updated_at: text(raw.updated_at),
  };
}

function asPlan(raw: unknown): Plan | null {
  if (!isRecord(raw)) return null;
  const id = numberValue(raw.id);
  if (id <= 0) return null;
  return {
    id,
    title: text(raw.title),
    due_at: text(raw.due_at),
    done: Boolean(raw.done),
    created_at: text(raw.created_at),
    updated_at: text(raw.updated_at),
  };
}

/** Normalizes RAG note matches and lexical fallback notes into one view model. */
export function parseSearchNotesResult(raw: unknown): SearchNotesResultView {
  if (!isRecord(raw)) return { notes: [], count: 0 };
  const items = Array.isArray(raw.notes) ? raw.notes : [];
  const seen = new Set<number>();
  const notes: MatchedNote[] = [];
  for (const item of items) {
    if (!isRecord(item)) continue;
    const noteId = numberValue(item.note_id ?? item.id);
    if (noteId <= 0 || seen.has(noteId)) continue;
    seen.add(noteId);
    notes.push({
      noteId,
      title: text(item.title) || `Заметка #${noteId}`,
      tags: text(item.tags),
      snippet: cleanSnippet(text(item.snippet) || text(item.body)),
      score: numberValue(item.score),
    });
  }
  return { notes, count: numberValue(raw.count) || notes.length };
}

export function parseNoteResult(raw: unknown): Note | null {
  return asNote(raw);
}

export function parsePlansResult(raw: unknown): PlansResultView {
  if (!isRecord(raw)) return { plans: [], count: 0 };
  const items = Array.isArray(raw.plans) ? raw.plans : [];
  const plans = items.map(asPlan).filter((plan): plan is Plan => plan !== null);
  return { plans, count: numberValue(raw.count) || plans.length };
}

export function parseCountResult(raw: unknown): number | null {
  if (!isRecord(raw)) return null;
  return finiteNumber(raw.count);
}

export interface AggregatedToolNote {
  noteId: number;
  title: string;
  tags: string;
  snippet: string;
  score: number;
  read: boolean;
}

export interface AggregatedToolError {
  id: string;
  name: string;
  message: string;
}

export interface ToolResultsSummary {
  notes: AggregatedToolNote[];
  readCount: number;
  searched: boolean;
  plans: Plan[];
  planCount: number;
  planCalls: number;
  counts: number[];
  errors: AggregatedToolError[];
}

/** Collapses repeated read-only tool calls into one compact view for the answer. */
export function aggregateToolResults(results: AgentToolResult[]): ToolResultsSummary {
  const notes = new Map<number, AggregatedToolNote>();
  const plans = new Map<number, Plan>();
  const counts: number[] = [];
  const errors: AggregatedToolError[] = [];
  const seenErrors = new Set<string>();
  let searched = false;
  let planCount = 0;
  let planCalls = 0;

  for (const item of results) {
    if (!item.ok) {
      const message = parseToolError(item.result) || "неизвестная ошибка";
      const key = `${item.name}:${message}`;
      if (!seenErrors.has(key)) {
        seenErrors.add(key);
        errors.push({ id: item.id, name: item.name, message });
      }
      continue;
    }

    switch (item.name) {
      case "search_notes": {
        searched = true;
        const data = parseSearchNotesResult(item.result);
        for (const match of data.notes) {
          const existing = notes.get(match.noteId);
          if (!existing) {
            notes.set(match.noteId, {
              noteId: match.noteId,
              title: match.title,
              tags: match.tags,
              snippet: match.snippet,
              score: match.score,
              read: false,
            });
            continue;
          }
          if (match.title && !match.title.startsWith("Заметка #")) existing.title = match.title;
          if (match.tags) existing.tags = match.tags;
          if (!existing.read && match.snippet) existing.snippet = match.snippet;
          existing.score = Math.max(existing.score, match.score);
        }
        break;
      }
      case "get_note": {
        const note = parseNoteResult(item.result);
        if (!note) break;
        const existing = notes.get(note.id);
        const title = note.title || existing?.title || "Без названия";
        const tags = note.tags || existing?.tags || "";
        const snippet = note.body || existing?.snippet || "";
        if (existing) {
          existing.title = title;
          existing.tags = tags;
          existing.snippet = snippet;
          existing.read = true;
        } else {
          notes.set(note.id, {
            noteId: note.id,
            title,
            tags,
            snippet,
            score: 0,
            read: true,
          });
        }
        break;
      }
      case "list_plans": {
        planCalls += 1;
        const data = parsePlansResult(item.result);
        planCount = data.count || data.plans.length;
        for (const plan of data.plans) plans.set(plan.id, plan);
        break;
      }
      case "count": {
        const count = parseCountResult(item.result);
        if (count !== null && !counts.includes(count)) counts.push(count);
        break;
      }
    }
  }

  const noteList = [...notes.values()];
  return {
    notes: noteList,
    readCount: noteList.filter((note) => note.read).length,
    searched,
    plans: [...plans.values()],
    planCount,
    planCalls,
    counts,
    errors,
  };
}

export interface AgentStepLike {
  name: string;
  status: "running" | "done" | "error";
}

export interface GroupedAgentStep {
  name: string;
  status: "running" | "done" | "error";
  count: number;
}

/** Groups repeated tool steps (e.g. two searches) into single pills with a counter. */
export function groupAgentSteps(steps: AgentStepLike[]): GroupedAgentStep[] {
  const groups = new Map<string, GroupedAgentStep>();
  for (const step of steps) {
    const existing = groups.get(step.name);
    if (!existing) {
      groups.set(step.name, { name: step.name, status: step.status, count: 1 });
      continue;
    }
    existing.count += 1;
    if (step.status === "running") existing.status = "running";
    else if (step.status === "error" && existing.status !== "running") existing.status = "error";
  }
  return [...groups.values()];
}

/** Extracts a human-readable error from a failed tool result. */
export function parseToolError(raw: unknown): string {
  if (typeof raw === "string") return raw;
  if (!isRecord(raw)) return "";
  const error = text(raw.error);
  if (error) return error;
  if (raw.rejected === true) return text(raw.message) || "Действие отменено";
  return text(raw.message);
}
