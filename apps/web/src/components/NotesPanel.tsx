import type { Note } from "@noteai/client-ts";

export interface Draft {
  title: string;
  body: string;
  tags: string;
}

interface Props {
  notes: Note[];
  selectedId: number | null;
  draft: Draft;
  busy: boolean;
  query: string;
  onQuery: (value: string) => void;
  onSearch: () => void;
  onSelect: (note: Note) => void;
  onNew: () => void;
  onDraft: (draft: Draft) => void;
  onSave: () => void;
  onDelete: (id: number) => void;
}

export function NotesPanel(props: Props) {
  const { notes, selectedId, draft, busy } = props;
  return (
    <section className="panel">
      <div className="panel-head">
        <h2>Заметки</h2>
        <button className="ghost" onClick={props.onNew}>
          + Новая
        </button>
      </div>

      <div className="search-row">
        <input
          value={props.query}
          onChange={(e) => props.onQuery(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") props.onSearch();
          }}
          placeholder="поиск по заметкам"
        />
        <button onClick={props.onSearch} disabled={busy}>
          Найти
        </button>
      </div>

      <ul className="note-list">
        {notes.length === 0 && <li className="empty">Заметок пока нет</li>}
        {notes.map((note) => (
          <li
            key={note.id}
            className={note.id === selectedId ? "active" : undefined}
            onClick={() => props.onSelect(note)}
          >
            <div className="note-title">{note.title || "(без заголовка)"}</div>
            <div className="note-body">{note.body.slice(0, 110)}</div>
            <div className="note-meta">
              {formatDate(note.updated_at)}
              {note.tags ? ` · ${note.tags}` : ""}
            </div>
          </li>
        ))}
      </ul>

      <div className="editor">
        <input
          placeholder="Заголовок"
          value={draft.title}
          onChange={(e) => props.onDraft({ ...draft, title: e.target.value })}
        />
        <textarea
          placeholder="Текст заметки"
          rows={5}
          value={draft.body}
          onChange={(e) => props.onDraft({ ...draft, body: e.target.value })}
        />
        <input
          placeholder="теги через запятую"
          value={draft.tags}
          onChange={(e) => props.onDraft({ ...draft, tags: e.target.value })}
        />
        <div className="editor-actions">
          <button onClick={props.onSave} disabled={busy}>
            {selectedId ? "Сохранить" : "Добавить"}
          </button>
          {selectedId !== null && (
            <button className="ghost danger" onClick={() => props.onDelete(selectedId)} disabled={busy}>
              Удалить
            </button>
          )}
        </div>
      </div>
    </section>
  );
}

function formatDate(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString("ru-RU", { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" });
}
