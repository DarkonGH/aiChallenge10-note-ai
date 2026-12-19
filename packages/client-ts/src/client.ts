import { SseParser } from "./sse";
import type {
  AskEvent,
  AuthResponse,
  Conversation,
  ConversationDetail,
  Health,
  Note,
  NoteInput,
  ParsedPlan,
  Plan,
  PlanInput,
  PlanPatch,
  User,
} from "./types";

export interface ClientOptions {
  /** Base URL of the API, e.g. https://notes.example.com or "" for same origin. */
  baseUrl: string;
  /** Optional bearer token configured on the server. */
  token?: string;
  /** Injection point for tests and for platforms with a custom fetch. */
  fetchImpl?: typeof fetch;
}

export class ApiError extends Error {
  constructor(
    public readonly status: number,
    message: string,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

export interface AskOptions {
  noteIds?: number[];
  /** Existing Ask AI dialog; omitted to start a new one. */
  conversationId?: number;
  signal?: AbortSignal;
  onEvent: (event: AskEvent) => void;
}

/**
 * Typed client for the note-ai API. The same instance class is used by the
 * web SPA and by the React Native app, which keeps the contract in one place.
 */
export class NoteAiClient {
  private readonly baseUrl: string;
  private readonly token?: string;
  private readonly doFetch: typeof fetch;

  constructor(options: ClientOptions) {
    this.baseUrl = options.baseUrl.replace(/\/$/, "");
    this.token = options.token;
    // Bind so that a native fetch implementation is not called as a method of
    // the client (browsers throw "Illegal invocation" otherwise).
    this.doFetch = (options.fetchImpl ?? fetch).bind(globalThis);
  }

  private url(path: string): string {
    return `${this.baseUrl}${path}`;
  }

  private headers(extra?: Record<string, string>): Record<string, string> {
    const headers: Record<string, string> = { "Content-Type": "application/json" };
    if (this.token) headers.Authorization = `Bearer ${this.token}`;
    return { ...headers, ...extra };
  }

  async health(): Promise<Health> {
    return this.request<Health>("GET", "/healthz");
  }

  async register(handle: string, password: string, code?: string): Promise<AuthResponse> {
    return this.request<AuthResponse>("POST", "/api/v1/auth/register", { handle, password, code });
  }

  async login(handle: string, password: string): Promise<AuthResponse> {
    return this.request<AuthResponse>("POST", "/api/v1/auth/login", { handle, password });
  }

  async me(): Promise<User> {
    return this.request<User>("GET", "/api/v1/me");
  }

  async listPlans(from?: string, to?: string): Promise<Plan[]> {
    const params = new URLSearchParams();
    if (from) params.set("from", from);
    if (to) params.set("to", to);
    const suffix = params.toString() ? `?${params.toString()}` : "";
    const body = await this.request<{ plans: Plan[] }>("GET", `/api/v1/plans${suffix}`);
    return body.plans;
  }

  async createPlan(input: PlanInput): Promise<Plan> {
    return this.request<Plan>("POST", "/api/v1/plans", input);
  }

  async updatePlan(id: number, patch: PlanPatch): Promise<Plan> {
    return this.request<Plan>("PATCH", `/api/v1/plans/${id}`, patch);
  }

  async deletePlan(id: number): Promise<void> {
    await this.request<void>("DELETE", `/api/v1/plans/${id}`);
  }

  async parsePlan(text: string, tz?: string): Promise<ParsedPlan> {
    return this.request<ParsedPlan>("POST", "/api/v1/plans/parse", { text, tz });
  }

  async listNotes(query?: string, limit = 100): Promise<Note[]> {
    const params = new URLSearchParams();
    if (query) params.set("q", query);
    if (limit) params.set("limit", String(limit));
    const suffix = params.toString() ? `?${params.toString()}` : "";
    const body = await this.request<{ notes: Note[] }>("GET", `/api/v1/notes${suffix}`);
    return body.notes;
  }

  async createNote(input: NoteInput): Promise<Note> {
    return this.request<Note>("POST", "/api/v1/notes", input);
  }

  async updateNote(id: number, input: NoteInput): Promise<Note> {
    return this.request<Note>("PATCH", `/api/v1/notes/${id}`, input);
  }

  async deleteNote(id: number): Promise<void> {
    await this.request<void>("DELETE", `/api/v1/notes/${id}`);
  }

  /** Streams an answer to `question` over server-sent events. */
  async ask(question: string, options: AskOptions): Promise<void> {
    return this.stream(
      "/api/v1/ask",
      { question, note_ids: options.noteIds, conversation_id: options.conversationId },
      options,
    );
  }

  async createConversation(title?: string): Promise<Conversation> {
    return this.request<Conversation>("POST", "/api/v1/conversations", title ? { title } : {});
  }

  async listConversations(): Promise<Conversation[]> {
    const body = await this.request<{ conversations: Conversation[] }>("GET", "/api/v1/conversations");
    return body.conversations;
  }

  async getConversation(id: number): Promise<ConversationDetail> {
    return this.request<ConversationDetail>("GET", `/api/v1/conversations/${id}`);
  }

  async deleteConversation(id: number): Promise<void> {
    await this.request<void>("DELETE", `/api/v1/conversations/${id}`);
  }

  /**
   * Confirms or rejects a mutating agent action. The response is a
   * continuation stream: it reports the tool result and the model answer.
   */
  async confirmAction(actionId: string, approve: boolean, options: AskOptions): Promise<void> {
    return this.stream("/api/v1/ask/confirm", { action_id: actionId, approve }, options);
  }

  private async stream(path: string, body: Record<string, unknown>, options: AskOptions): Promise<void> {
    const payload = JSON.stringify(body);
    const response = await this.doFetch(this.url(path), {
      method: "POST",
      headers: this.headers({ Accept: "text/event-stream" }),
      body: payload,
      signal: options.signal,
    });
    if (!response.ok) {
      throw new ApiError(response.status, await safeText(response));
    }

    const parser = new SseParser();
    const dispatch = (event: string, data: string) => {
      const parsed = parseEvent(event, data);
      if (parsed) options.onEvent(parsed);
    };

    // Browsers and modern React Native expose a readable stream body.
    const stream = (response as unknown as { body?: ReadableStream<Uint8Array> }).body;
    if (stream && typeof stream.getReader === "function") {
      const reader = stream.getReader();
      const decoder = new TextDecoder();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        for (const ev of parser.push(decoder.decode(value, { stream: true }))) {
          dispatch(ev.event, ev.data);
        }
      }
      for (const ev of parser.flush()) dispatch(ev.event, ev.data);
      return;
    }

    // Fallback for runtimes without streaming fetch (older React Native).
    await xhrStream(this.url(path), payload, this.headers({ Accept: "text/event-stream" }), (chunk) => {
      for (const ev of parser.push(chunk)) dispatch(ev.event, ev.data);
    }, options.signal);
    for (const ev of parser.flush()) dispatch(ev.event, ev.data);
  }

  private async request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const response = await this.doFetch(this.url(path), {
      method,
      headers: this.headers(),
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (!response.ok) {
      throw new ApiError(response.status, await safeText(response));
    }
    if (response.status === 204) return undefined as T;
    return (await response.json()) as T;
  }
}

function parseEvent(event: string, data: string): AskEvent | null {
  try {
    const payload = JSON.parse(data) as Record<string, unknown>;
    switch (event) {
      case "context":
        return {
          type: "context",
          conversationId: Number(payload.conversation_id ?? 0),
          noteIds: (payload.note_ids as number[]) ?? [],
          notes: Number(payload.notes ?? 0),
          plans: Number(payload.plans ?? 0),
          model: String(payload.model ?? ""),
        };
      case "tool_call":
        return {
          type: "tool_call",
          id: String(payload.id ?? ""),
          name: String(payload.name ?? ""),
          arguments: (payload.arguments as Record<string, unknown>) ?? {},
        };
      case "tool_result":
        return {
          type: "tool_result",
          id: String(payload.id ?? ""),
          name: String(payload.name ?? ""),
          ok: Boolean(payload.ok),
          result: payload.result,
        };
      case "confirm_required":
        return {
          type: "confirm_required",
          actionId: String(payload.action_id ?? ""),
          callId: String(payload.call_id ?? ""),
          tool: String(payload.tool ?? ""),
          arguments: (payload.arguments as Record<string, unknown>) ?? {},
          summary: String(payload.summary ?? ""),
          expiresAt: String(payload.expires_at ?? ""),
        };
      case "delta":
        return { type: "delta", text: String(payload.text ?? "") };
      case "done":
        return {
          type: "done",
          elapsedMs: Number(payload.elapsed_ms ?? 0),
          chars: Number(payload.chars ?? 0),
          notes: Number(payload.notes ?? 0),
          plans: Number(payload.plans ?? 0),
        };
      case "error":
        return { type: "error", message: String(payload.message ?? "unknown error") };
      default:
        return null;
    }
  } catch {
    return null;
  }
}

function formatErrorText(raw: string, fallback: string): string {
  const text = (raw ?? "").trim();
  if (text.startsWith("{")) {
    try {
      const payload = JSON.parse(text) as { message?: unknown; error?: unknown };
      if (typeof payload.message === "string" && payload.message.trim()) return payload.message.slice(0, 500);
      if (typeof payload.error === "string" && payload.error.trim()) return payload.error.slice(0, 500);
    } catch {
      /* not JSON */
    }
  }
  return (text || fallback || "request failed").slice(0, 500);
}

async function safeText(response: Response): Promise<string> {
  try {
    return formatErrorText(await response.text(), response.statusText);
  } catch {
    return response.statusText;
  }
}

function xhrStream(
  url: string,
  body: string,
  headers: Record<string, string>,
  onChunk: (text: string) => void,
  signal?: AbortSignal,
): Promise<void> {
  return new Promise((resolve, reject) => {
    const XHR = (globalThis as { XMLHttpRequest?: typeof XMLHttpRequest }).XMLHttpRequest;
    if (!XHR) {
      reject(new Error("no streaming support in this runtime"));
      return;
    }
    const xhr = new XHR();
    let offset = 0;
    xhr.open("POST", url);
    for (const [key, value] of Object.entries(headers)) xhr.setRequestHeader(key, value);
    xhr.onprogress = () => {
      const text = xhr.responseText ?? "";
      if (text.length > offset) {
        onChunk(text.slice(offset));
        offset = text.length;
      }
    };
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        const text = xhr.responseText ?? "";
        if (text.length > offset) onChunk(text.slice(offset));
        resolve();
      } else {
        reject(new ApiError(xhr.status, formatErrorText(xhr.responseText ?? "", xhr.statusText)));
      }
    };
    xhr.onerror = () => reject(new Error("network error"));
    xhr.onabort = () => reject(new DOMException("aborted", "AbortError"));
    if (signal) {
      if (signal.aborted) {
        xhr.abort();
        return;
      }
      signal.addEventListener("abort", () => xhr.abort(), { once: true });
    }
    xhr.send(body);
  });
}
