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

export interface Conversation {
  id: number;
  title: string;
  /** RFC 3339 timestamp */
  created_at: string;
  /** RFC 3339 timestamp */
  updated_at: string;
}

export interface ConversationMessage {
  id: number;
  role: "user" | "assistant" | string;
  content: string;
  /** RFC 3339 timestamp */
  created_at: string;
}

export interface ConversationDetail {
  conversation: Conversation;
  messages: ConversationMessage[];
}

/** Events emitted by POST /api/v1/ask and /api/v1/ask/confirm (SSE). */
export type AskEvent =
  | {
      type: "context";
      conversationId: number;
      noteIds: number[];
      notes: number;
      plans: number;
      model: string;
    }
  | { type: "tool_call"; id: string; name: string; arguments: Record<string, unknown> }
  | { type: "tool_result"; id: string; name: string; ok: boolean; result: unknown }
  | {
      type: "confirm_required";
      actionId: string;
      callId: string;
      tool: string;
      arguments: Record<string, unknown>;
      summary: string;
      expiresAt: string;
    }
  | { type: "delta"; text: string }
  | { type: "done"; elapsedMs: number; chars: number; notes: number; plans: number }
  | { type: "error"; message: string };

export interface Health {
  status: string;
  model: string;
  time: string;
}
