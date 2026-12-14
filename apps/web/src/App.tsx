import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { NoteAiClient, type AskEvent, type Note } from "@noteai/client-ts";
import { NotesPanel, type Draft } from "./components/NotesPanel";
import { AskPanel } from "./components/AskPanel";

const TOKEN_KEY = "noteai.token";
const EMPTY_DRAFT: Draft = { title: "", body: "", tags: "" };

function loadToken(): string {
  try {
    return localStorage.getItem(TOKEN_KEY) ?? "";
  } catch {
    return "";
  }
}

export default function App() {
  const [token, setToken] = useState(loadToken);
  const [showSettings, setShowSettings] = useState(false);
  const [health, setHealth] = useState<string>("");

  const [notes, setNotes] = useState<Note[]>([]);
  const [query, setQuery] = useState("");
  const [draft, setDraft] = useState<Draft>(EMPTY_DRAFT);
  const [editingId, setEditingId] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const [question, setQuestion] = useState("");
  const [answer, setAnswer] = useState("");
  const [streaming, setStreaming] = useState(false);
  const [context, setContext] = useState<{ notes: number; model: string } | null>(null);
  const [askError, setAskError] = useState<string | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const client = useMemo(
    () => new NoteAiClient({ baseUrl: import.meta.env.VITE_API_BASE ?? "", token: token || undefined }),
    [token],
  );

  const refresh = useCallback(
    async (q = "") => {
      try {
        setError(null);
        setNotes(await client.listNotes(q, 100));
      } catch (e) {
        setError(describe(e));
      }
    },
    [client],
  );

  useEffect(() => {
    void refresh();
    client
      .health()
      .then((h) => setHealth(h.model))
      .catch(() => setHealth(""));
  }, [client, refresh]);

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

  async function ask() {
    const text = question.trim();
    if (!text || streaming) return;
    setAnswer("");
    setAskError(null);
    setContext(null);
    setStreaming(true);
    const controller = new AbortController();
    abortRef.current = controller;
    try {
      await client.ask(text, {
        signal: controller.signal,
        onEvent: (event: AskEvent) => {
          switch (event.type) {
            case "delta":
              setAnswer((prev) => prev + event.text);
              break;
            case "context":
              setContext({ notes: event.notes, model: event.model });
              break;
            case "done":
              setContext((prev) => ({ notes: event.notes, model: prev?.model ?? "" }));
              break;
            case "error":
              setAskError(event.message);
              break;
          }
        },
      });
    } catch (e) {
      if (!isAbort(e)) setAskError(describe(e));
    } finally {
      setStreaming(false);
      abortRef.current = null;
    }
  }

  function stopStream() {
    abortRef.current?.abort();
  }

  function saveToken(value: string) {
    setToken(value);
    try {
      if (value) localStorage.setItem(TOKEN_KEY, value);
      else localStorage.removeItem(TOKEN_KEY);
    } catch {
      /* private mode */
    }
    setShowSettings(false);
  }

  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <span className="logo">📝</span>
          <div>
            <h1>Note AI</h1>
            <p>личные заметки и ассистент по ним</p>
          </div>
        </div>
        <div className="topbar-right">
          <span className={`pill ${health ? "pill-ok" : "pill-muted"}`}>
            {health ? `модель: ${health}` : "модель неизвестна"}
          </span>
          <button className="ghost" onClick={() => setShowSettings((v) => !v)}>
            Токен
          </button>
        </div>
      </header>

      {showSettings && (
        <section className="settings">
          <label>
            API-токен
            <input
              type="password"
              placeholder="если сервер требует токен"
              defaultValue={token}
              onKeyDown={(e) => {
                if (e.key === "Enter") saveToken((e.target as HTMLInputElement).value.trim());
              }}
              onBlur={(e) => saveToken(e.target.value.trim())}
            />
          </label>
          <p className="hint">Хранится только в этом браузере. На сервере — в NOTEAI_API_TOKEN.</p>
        </section>
      )}

      {error && <div className="banner banner-error">{error}</div>}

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
          answer={answer}
          streaming={streaming}
          context={context}
          error={askError}
          notesCount={notes.length}
          onAsk={ask}
          onStop={stopStream}
        />
      </main>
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
