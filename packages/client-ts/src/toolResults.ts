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

/** Extracts a human-readable error from a failed tool result. */
export function parseToolError(raw: unknown): string {
  if (typeof raw === "string") return raw;
  if (!isRecord(raw)) return "";
  const error = text(raw.error);
  if (error) return error;
  if (raw.rejected === true) return text(raw.message) || "Действие отменено";
  return text(raw.message);
}
