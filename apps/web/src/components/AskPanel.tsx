import { useEffect, useRef } from "react";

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
  pending: PendingConfirm | null;
  onQuestion: (value: string) => void;
  onAsk: () => void;
  onStop: () => void;
  onConfirm: (approve: boolean) => void;
}

export function AskPanel(props: Props) {
  const { question, answer, streaming, context, error, steps, pending } = props;
  const answerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    answerRef.current?.scrollTo({ top: answerRef.current.scrollHeight });
  }, [answer, steps]);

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
