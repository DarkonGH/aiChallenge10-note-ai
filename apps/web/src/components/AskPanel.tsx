import { useEffect, useRef } from "react";

interface Props {
  question: string;
  answer: string;
  streaming: boolean;
  context: { notes: number; plans: number; model: string } | null;
  error: string | null;
  notesCount: number;
  onQuestion: (value: string) => void;
  onAsk: () => void;
  onStop: () => void;
}

export function AskPanel(props: Props) {
  const { question, answer, streaming, context, error } = props;
  const answerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    answerRef.current?.scrollTo({ top: answerRef.current.scrollHeight });
  }, [answer]);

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

      <div className="chat" ref={answerRef}>
        {answer ? (
          <div className="answer">
            {answer}
            {streaming && <span className="caret" />}
          </div>
        ) : (
          <div className="empty-answer">
            {streaming ? "Думаю…" : "Спроси про свои заметки или планы — ответ придёт потоком."}
          </div>
        )}
        {error && <div className="banner banner-error">{error}</div>}
      </div>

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
