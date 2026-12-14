/** Domain types shared by the web app and the mobile app. */
export interface Note {
  id: number;
  title: string;
  body: string;
  tags: string;
  /** RFC 3339 timestamp */
  created_at: string;
  /** RFC 3339 timestamp */
  updated_at: string;
}

export interface NoteInput {
  title?: string;
  body?: string;
  tags?: string;
}

export interface User {
  id: number;
  handle: string;
  /** RFC 3339 timestamp */
  created_at: string;
}

export interface AuthResponse {
  token: string;
  user: User;
}

export interface Plan {
  id: number;
  title: string;
  /** RFC 3339 timestamp */
  due_at: string;
  done: boolean;
  /** RFC 3339 timestamp */
  created_at: string;
  /** RFC 3339 timestamp */
  updated_at: string;
}

export interface PlanInput {
  title: string;
  /** RFC 3339 timestamp */
  due_at: string;
  done?: boolean;
}

export interface PlanPatch {
  title?: string;
  /** RFC 3339 timestamp */
  due_at?: string;
  done?: boolean;
}

export interface ParsedPlan {
  title: string;
  /** RFC 3339 timestamp or empty string when the phrase has no date. */
  due_at: string;
  source: "llm" | "heuristic" | string;
}

/** Events emitted by POST /api/v1/ask (server-sent events). */
export type AskEvent =
  | { type: "context"; noteIds: number[]; notes: number; plans: number; model: string }
  | { type: "delta"; text: string }
  | { type: "done"; elapsedMs: number; chars: number; notes: number; plans: number }
  | { type: "error"; message: string };

export interface Health {
  status: string;
  model: string;
  time: string;
}
