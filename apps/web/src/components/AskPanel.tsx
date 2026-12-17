import { useEffect, useRef } from "react";
import {
  parseCountResult,
  parseNoteResult,
  parsePlansResult,
  parseSearchNotesResult,
  parseToolError,
  type AgentToolResult,
} from "@noteai/client-ts";

export interface AgentStep {
  id: string;
  name: string;
  status: "running" | "done" | "error";
}

export interface PendingConfirm {
  actionId: string;
  callId: string;
  tool: string;
  arguments: Record<string, unknown>;
  summary: string;
  expiresAt: string;
}

interface Props {
  question: string;
  answer: string;
  streaming: boolean;
  context: { notes: number; plans: number; model: string } | null;
  error: string | null;
  notesCount: number;
  steps: AgentStep[];
  toolResults: AgentToolResult[];
  pending: PendingConfirm | null;
  onQuestion: (value: string) => void;
  onAsk: () => void;
  onStop: () => void;
  onConfirm: (approve: boolean) => void;
}

export function AskPanel(props: Props) {
  const { question, answer, streaming, context, error, steps, toolResults, pending } = props;
  const answerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    answerRef.current?.scrollTo({ top: answerRef.current.scrollHeight });
  }, [answer, steps, toolResults]);

  return (
    <section className="panel ask">
      <div className="panel-head">
        <h2>Спросить ИИ</h2>
        {context ? (
          <span className="pill pill-ok">
            {context.notes} заметок и {context.plans} планов{context.model ? ` · ${context.model}` : ""}
          </span>
        ) : (
          <span className="pill pill-muted">{props.notesCount} заметок доступно</span>
        )}
      </div>

      {steps.length > 0 && (
        <ul className="agent-steps">
          {steps.map((step) => (
            <li key={step.id} className={`agent-step agent-step-${step.status}`}>
              <span className="agent-step-icon">
                {step.status === "running" ? "…" : step.status === "done" ? "✓" : "!"}
              </span>
              {toolLabel(step.name)}
            </li>
          ))}
        </ul>
      )}

      <div className="chat" ref={answerRef}>
        <ToolResults results={toolResults} />
        {answer ? (
          <div className="answer">
            {answer}
            {streaming && <span className="caret" />}
          </div>
        ) : (
          <div className="empty-answer">
            {streaming
              ? "Думаю…"
              : pending
                ? "Подтверди действие в карточке ниже, и ассистент продолжит."
                : "Спроси про свои заметки или планы — ассистент сам найдёт, изменит или создаст нужное."}
          </div>
        )}
        {error && <div className="banner banner-error">{error}</div>}
      </div>

      {pending && (
        <div className="confirm-card">
          <div className="confirm-head">
            <span className="confirm-badge">Нужно подтверждение</span>
            <span className="pill pill-muted">{toolLabel(pending.tool)}</span>
          </div>
          <div className="confirm-summary">{pending.summary}</div>
          <pre className="confirm-args">{JSON.stringify(pending.arguments, null, 2)}</pre>
          <div className="confirm-actions">
            <button type="button" onClick={() => props.onConfirm(true)} disabled={streaming}>
              {streaming ? "Выполняю…" : "Подтвердить"}
            </button>
            <button
              type="button"
              className="ghost danger"
              onClick={() => props.onConfirm(false)}
              disabled={streaming}
            >
              Отменить
            </button>
          </div>
        </div>
      )}

      <form
        className="ask-form"
        onSubmit={(e) => {
          e.preventDefault();
          props.onAsk();
        }}
      >
        <textarea
          rows={3}
          placeholder="Например: что у меня на этой неделе?"
          value={question}
          onChange={(e) => props.onQuestion(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              props.onAsk();
            }
          }}
        />
        <div className="ask-actions">
          <button type="submit" disabled={streaming || !question.trim()}>
            {streaming ? "Генерирую…" : "Спросить"}
          </button>
          {streaming && (
            <button type="button" className="ghost danger" onClick={props.onStop}>
              Стоп
            </button>
          )}
        </div>
      </form>
    </section>
  );
}

function toolLabel(name: string): string {
  switch (name) {
    case "search_notes":
      return "Поиск заметок";
    case "get_note":
      return "Чтение заметки";
    case "list_plans":
      return "Список планов";
    case "count":
      return "Подсчёт";
    case "create_note":
      return "Создать заметку";
    case "update_note":
      return "Изменить заметку";
    case "delete_note":
      return "Удалить заметку";
    case "create_plan":
      return "Создать план";
    case "update_plan":
      return "Изменить план";
    case "delete_plan":
      return "Удалить план";
    default:
      return name;
  }
}


function ToolResults({ results }: { results: AgentToolResult[] }) {
  if (results.length === 0) return null;
  return (
    <div className="tool-results">
      {results.map((item) => (
        <ToolResult key={item.id} item={item} />
      ))}
    </div>
  );
}

function ToolResult({ item }: { item: AgentToolResult }) {
  if (!item.ok) {
    const error = parseToolError(item.result);
    return (
      <div className="tool-result-card tool-result-error">
        Не удалось выполнить «{toolLabel(item.name).toLowerCase()}»: {error || "неизвестная ошибка"}
      </div>
    );
  }

  switch (item.name) {
    case "search_notes": {
      const data = parseSearchNotesResult(item.result);
      if (data.notes.length === 0) {
        return <div className="tool-result-card tool-result-empty">По запросу ничего не найдено.</div>;
      }
      return (
        <div className="tool-result-card">
          <div className="tool-result-head">
            <span className="tool-result-kicker">Найденные заметки</span>
            <span className="pill pill-muted">{data.count}</span>
          </div>
          {data.notes.map((note) => (
            <div className="tool-note" key={note.noteId}>
              <div className="tool-note-title">{note.title}</div>
              {note.tags && <div className="tool-note-tags">{note.tags}</div>}
              {note.snippet && <div className="tool-note-snippet">{clip(note.snippet, 420)}</div>}
            </div>
          ))}
        </div>
      );
    }
    case "get_note": {
      const note = parseNoteResult(item.result);
      if (!note) return null;
      return (
        <div className="tool-result-card">
          <div className="tool-result-head">
            <span className="tool-result-kicker">Заметка</span>
            <span className="pill pill-muted">#{note.id}</span>
          </div>
          <div className="tool-note">
            <div className="tool-note-title">{note.title || "Без названия"}</div>
            {note.tags && <div className="tool-note-tags">{note.tags}</div>}
            {note.body && <div className="tool-note-snippet">{clip(note.body, 900)}</div>}
          </div>
        </div>
      );
    }
    case "list_plans": {
      const data = parsePlansResult(item.result);
      return (
        <div className="tool-result-card">
          <div className="tool-result-head">
            <span className="tool-result-kicker">Планы</span>
            <span className="pill pill-muted">{data.count}</span>
          </div>
          {data.plans.length === 0 ? (
            <div className="tool-result-empty">Планов нет.</div>
          ) : (
            data.plans.map((plan) => (
              <div className="tool-note tool-plan-row" key={plan.id}>
                <div className="tool-note-title">
                  {plan.done ? "✓ " : ""}
                  {plan.title}
                </div>
                <div className="tool-note-tags">{formatDue(plan.due_at)}</div>
              </div>
            ))
          )}
        </div>
      );
    }
    case "count": {
      const count = parseCountResult(item.result);
      if (count === null) return null;
      return (
        <div className="tool-result-card">
          <div className="tool-result-head">
            <span className="tool-result-kicker">Подсчёт</span>
          </div>
          <div className="tool-result-count">{count}</div>
        </div>
      );
    }
    default:
      return null;
  }
}

function clip(value: string, max: number): string {
  if (value.length <= max) return value;
  return `${value.slice(0, max).trimEnd()}…`;
}

function formatDue(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString("ru-RU", {
    day: "2-digit",
    month: "short",
    hour: "2-digit",
    minute: "2-digit",
  });
}
