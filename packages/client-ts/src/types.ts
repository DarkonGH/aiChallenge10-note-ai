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

/** Events emitted by POST /api/v1/ask (server-sent events). */
export type AskEvent =
  | { type: "context"; noteIds: number[]; notes: number; model: string }
  | { type: "delta"; text: string }
  | { type: "done"; elapsedMs: number; chars: number; notes: number }
  | { type: "error"; message: string };

export interface Health {
  status: string;
  model: string;
  time: string;
}
