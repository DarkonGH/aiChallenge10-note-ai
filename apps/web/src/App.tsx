import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  ApiError,
  NoteAiClient,
  isReadOnlyTool,
  type AgentToolResult,
  type AskEvent,
  type ConversationMessage,
  type Note,
  type User,
} from "@noteai/client-ts";
import { NotesPanel, type Draft } from "./components/NotesPanel";
import { AskPanel, type AgentStep, type PendingConfirm } from "./components/AskPanel";
import { PlansPanel } from "./components/PlansPanel";
import { AuthScreen } from "./components/AuthScreen";

const TOKEN_KEY = "noteai.token";
const EMPTY_DRAFT: Draft = { title: "", body: "", tags: "" };

function loadToken(): string {
  try {
    return localStorage.getItem(TOKEN_KEY) ?? "";
  } catch {
    return "";
  }
}

function storeToken(value: string): void {
  try {
    if (value) localStorage.setItem(TOKEN_KEY, value);
    else localStorage.removeItem(TOKEN_KEY);
  } catch {
    /* private mode */
  }
}

export default function App() {
  const [token, setToken] = useState(loadToken);
  const [user, setUser] = useState<User | null>(null);
  const [checking, setChecking] = useState(() => Boolean(loadToken()));
  const [authNotice, setAuthNotice] = useState<string | null>(null);
  const [tab, setTab] = useState<"notes" | "plans">("notes");
  const [health, setHealth] = useState<string>("");

  const [notes, setNotes] = useState<Note[]>([]);
  const [query, setQuery] = useState("");
  const [draft, setDraft] = useState<Draft>(EMPTY_DRAFT);
  const [editingId, setEditingId] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const [question, setQuestion] = useState("");
  const [history, setHistory] = useState<ConversationMessage[]>([]);
  const [liveQuestion, setLiveQuestion] = useState("");
  const [conversationId, setConversationId] = useState<number | null>(null);
  const conversationRef = useRef<number | null>(null);
  const [answer, setAnswer] = useState("");
  const [streaming, setStreaming] = useState(false);
  const [context, setContext] = useState<{ notes: number; plans: number; model: string } | null>(null);
  const [askError, setAskError] = useState<string | null>(null);
  const [steps, setSteps] = useState<AgentStep[]>([]);
  const [toolResults, setToolResults] = useState<AgentToolResult[]>([]);
  const [pending, setPending] = useState<PendingConfirm | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const client = useMemo(
    () => new NoteAiClient({ baseUrl: import.meta.env.VITE_API_BASE ?? "", token: token || undefined }),
    [token],
  );

  useEffect(() => {
    client
      .health()
      .then((h) => setHealth(h.model))
      .catch(() => setHealth(""));
  }, [client]);

  useEffect(() => {
    if (!token) {
      setUser(null);
      setChecking(false);
      return;
    }
    let cancelled = false;
    setChecking(true);
    client
      .me()
      .then((me) => {
        if (cancelled) return;
        setUser(me);
        setAuthNotice(null);
        setChecking(false);
      })
      .catch((e) => {
        if (cancelled) return;
        if (e instanceof ApiError && e.status === 401) {
          setToken("");
          storeToken("");
          setAuthNotice("Сессия истекла — войди ещё раз");
        } else {
          setAuthNotice(describe(e));
        }
        setChecking(false);
      });
    return () => {
      cancelled = true;
    };
  }, [client, token]);

  const refresh = useCallback(
    async (q = "") => {
      if (!user) return;
      try {
        setError(null);
        setNotes(await client.listNotes(q, 100));
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) {
          logout("Сессия истекла — войди ещё раз");
          return;
        }
        setError(describe(e));
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [client, user],
  );

  useEffect(() => {
    if (user) void refresh();
  }, [user, refresh]);

  const conversationKey = user ? `noteai.conversation.${user.id}` : "";

  const rememberConversation = useCallback(
    (id: number | null, uid?: number) => {
      conversationRef.current = id;
      setConversationId(id);
      const key = uid ? `noteai.conversation.${uid}` : conversationKey;
      if (!key) return;
      try {
        if (id) localStorage.setItem(key, String(id));
        else localStorage.removeItem(key);
      } catch {
        /* private mode */
      }
    },
    [conversationKey],
  );

  useEffect(() => {
    if (!user) return;
    let cancelled = false;
    (async () => {
      let stored = 0;
      try {
        stored = Number(localStorage.getItem(`noteai.conversation.${user.id}`) ?? 0);
      } catch {
        /* private mode */
      }
      try {
        let detail = null;
        if (stored > 0) {
          try {
            detail = await client.getConversation(stored);
          } catch (e) {
            if (!(e instanceof ApiError && e.status === 404)) throw e;
          }
        }
        if (!detail) {
          const list = await client.listConversations();
          if (list.length > 0) detail = await client.getConversation(list[0].id);
        }
        if (cancelled) return;
        if (detail) {
          rememberConversation(detail.conversation.id, user.id);
          setHistory(detail.messages);
        } else {
          rememberConversation(null, user.id);
          setHistory([]);
        }
      } catch (e) {
        if (!cancelled && !(e instanceof ApiError && e.status === 401)) setAskError(describe(e));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [client, rememberConversation, user]);

  function logout(notice?: string) {
    abortRef.current?.abort();
    if (conversationKey) {
      try {
        localStorage.removeItem(conversationKey);
      } catch {
        /* private mode */
      }
    }
    setToken("");
    storeToken("");
    setUser(null);
    setNotes([]);
    setHistory([]);
    setLiveQuestion("");
    rememberConversation(null);
    setAnswer("");
    setContext(null);
    setSteps([]);
    setToolResults([]);
    setPending(null);
    setTab("notes");
    setAuthNotice(notice ?? null);
  }

  function onAuth(newToken: string) {
    setAuthNotice(null);
    setToken(newToken);
    storeToken(newToken);
  }

  async function search() {
    await refresh(query.trim());
  }

  function startNew() {
    setEditingId(null);
    setDraft(EMPTY_DRAFT);
  }

  function selectNote(note: Note) {
    setEditingId(note.id);
    setDraft({ title: note.title, body: note.body, tags: note.tags });
  }

  async function saveDraft() {
    if (!draft.title.trim() && !draft.body.trim()) {
      setError("Нужен заголовок или текст заметки");
      return;
    }
    setBusy(true);
    try {
      const saved = editingId
        ? await client.updateNote(editingId, draft)
        : await client.createNote(draft);
      setEditingId(saved.id);
      setDraft({ title: saved.title, body: saved.body, tags: saved.tags });
      await refresh(query.trim());
      setError(null);
    } catch (e) {
      setError(describe(e));
    } finally {
      setBusy(false);
    }
  }

  async function removeNote(id: number) {
    setBusy(true);
    try {
      await client.deleteNote(id);
      if (editingId === id) startNew();
      await refresh(query.trim());
      setError(null);
    } catch (e) {
      setError(describe(e));
    } finally {
      setBusy(false);
    }
  }

  function applyAgentEvent(event: AskEvent) {
    switch (event.type) {
      case "delta":
        setAnswer((prev) => prev + event.text);
        break;
      case "context":
        setContext({ notes: event.notes, plans: event.plans ?? 0, model: event.model });
        if (event.conversationId > 0 && conversationRef.current !== event.conversationId) {
          rememberConversation(event.conversationId);
        }
        break;
      case "done":
        setContext((prev) => ({
          notes: event.notes,
          plans: event.plans ?? 0,
          model: prev?.model ?? "",
        }));
        break;
      case "tool_call":
        setSteps((prev) =>
          prev.some((s) => s.id === event.id)
            ? prev
            : [...prev, { id: event.id, name: event.name, status: "running" }],
        );
        break;
      case "tool_result":
        setSteps((prev) => {
          const next = prev.map((s) =>
            s.id === event.id ? { ...s, status: event.ok ? ("done" as const) : ("error" as const) } : s,
          );
          if (next.some((s) => s.id === event.id)) return next;
          return [...next, { id: event.id, name: event.name, status: event.ok ? "done" : "error" }];
        });
        setPending((current) => (current && current.callId === event.id ? null : current));
        if (isReadOnlyTool(event.name)) {
          setToolResults((prev) =>
            prev.some((item) => item.id === event.id)
              ? prev
              : [...prev, { id: event.id, name: event.name, ok: event.ok, result: event.result }],
          );
        }
        break;
      case "confirm_required":
        setPending({
          actionId: event.actionId,
          callId: event.callId,
          tool: event.tool,
          arguments: event.arguments,
          summary: event.summary,
          expiresAt: event.expiresAt,
        });
        setSteps((prev) =>
          prev.some((s) => s.id === event.callId)
            ? prev
            : [...prev, { id: event.callId, name: event.tool, status: "running" }],
        );
        break;
      case "error":
        setAskError(event.message);
        break;
    }
  }

  async function finishTurn() {
    const id = conversationRef.current;
    if (id) {
      try {
        const detail = await client.getConversation(id);
        setHistory(detail.messages);
      } catch (e) {
        if (e instanceof ApiError && e.status === 404) {
          rememberConversation(null);
          setHistory([]);
        }
      }
    }
    setLiveQuestion("");
    setAnswer("");
    setSteps([]);
    setToolResults([]);
    setPending(null);
  }

  function newDialog() {
    if (streaming) abortRef.current?.abort();
    rememberConversation(null);
    setHistory([]);
    setLiveQuestion("");
    setAnswer("");
    setAskError(null);
    setContext(null);
    setSteps([]);
    setToolResults([]);
    setPending(null);
  }

  async function ask() {
    const text = question.trim();
    if (!text || streaming) return;
    setQuestion("");
    setLiveQuestion(text);
    setAnswer("");
    setAskError(null);
    setContext(null);
    setSteps([]);
    setToolResults([]);
    setPending(null);
    setStreaming(true);
    let needsConfirm = false;
    const controller = new AbortController();
    abortRef.current = controller;
    try {
      await client.ask(text, {
        conversationId: conversationRef.current ?? undefined,
        signal: controller.signal,
        onEvent: (event) => {
          if (event.type === "confirm_required") needsConfirm = true;
          applyAgentEvent(event);
        },
      });
    } catch (e) {
      if (!isAbort(e)) setAskError(describe(e));
    } finally {
      setStreaming(false);
      abortRef.current = null;
      if (!needsConfirm) await finishTurn();
    }
  }

  async function confirmAction(approve: boolean) {
    if (!pending || streaming) return;
    const action = pending;
    setPending(null);
    setAskError(null);
    setStreaming(true);
    let needsConfirm = false;
    const controller = new AbortController();
    abortRef.current = controller;
    try {
      await client.confirmAction(action.actionId, approve, {
        signal: controller.signal,
        onEvent: (event) => {
          if (event.type === "confirm_required") needsConfirm = true;
          applyAgentEvent(event);
        },
      });
    } catch (e) {
      if (!isAbort(e)) setAskError(describe(e));
    } finally {
      setStreaming(false);
      abortRef.current = null;
      if (approve) void refresh(query.trim());
      if (!needsConfirm) await finishTurn();
    }
  }

  function stopStream() {
    abortRef.current?.abort();
  }

  if (checking && !user) {
    return (
      <div className="auth-wrap">
        <div className="auth-card auth-loading">Проверяю сессию…</div>
      </div>
    );
  }

  if (!user) {
    return <AuthScreen onAuth={onAuth} onToken={onAuth} notice={authNotice} />;
  }

  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <span className="logo">📝</span>
          <div>
            <h1>Note AI</h1>
            <p>личные заметки, планы и ассистент</p>
          </div>
        </div>
        <nav className="main-tabs">
          <button className={tab === "notes" ? "tab active" : "tab"} onClick={() => setTab("notes")}>
            Заметки
          </button>
          <button className={tab === "plans" ? "tab active" : "tab"} onClick={() => setTab("plans")}>
            Планы
          </button>
        </nav>
        <div className="topbar-right">
          <span className={`pill ${health ? "pill-ok" : "pill-muted"}`}>
            {health ? `модель: ${health}` : "модель неизвестна"}
          </span>
          <span className="pill pill-muted">@{user.handle}</span>
          <button className="ghost" onClick={() => logout()}>
            Выйти
          </button>
        </div>
      </header>

      {error && <div className="banner banner-error">{error}</div>}

      {tab === "notes" ? (
        <main className="columns">
          <NotesPanel
            notes={notes}
            selectedId={editingId}
            draft={draft}
            busy={busy}
            query={query}
            onQuery={setQuery}
            onSearch={search}
            onSelect={selectNote}
            onNew={startNew}
            onDraft={setDraft}
            onSave={saveDraft}
            onDelete={removeNote}
          />
          <AskPanel
            question={question}
            onQuestion={setQuestion}
            history={history}
            liveQuestion={liveQuestion}
            conversationId={conversationId}
            onNewDialog={newDialog}
            answer={answer}
            streaming={streaming}
            context={context}
            error={askError}
            notesCount={notes.length}
            steps={steps}
            toolResults={toolResults}
            pending={pending}
            onAsk={ask}
            onStop={stopStream}
            onConfirm={(approve) => void confirmAction(approve)}
          />
        </main>
      ) : (
        <main>
          <PlansPanel client={client} />
        </main>
      )}
    </div>
  );
}

function describe(value: unknown): string {
  if (value instanceof Error) return value.message;
  return String(value);
}

function isAbort(value: unknown): boolean {
  return value instanceof Error && value.name === "AbortError";
}
