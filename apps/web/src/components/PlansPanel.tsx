import { useCallback, useEffect, useMemo, useState } from "react";
import { NoteAiClient, type Plan, type PlanInput } from "@noteai/client-ts";
import { downloadPlanIcs } from "../ics";

interface Props {
  client: NoteAiClient;
}

interface DraftPlan {
  title: string;
  /** Value of <input type="datetime-local">, empty when the date is unknown. */
  due: string;
  source: string;
}

function toLocalInput(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function dayKey(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

function dayLabel(key: string): string {
  const today = new Date();
  const tomorrow = new Date(today.getFullYear(), today.getMonth(), today.getDate() + 1);
  const yesterday = new Date(today.getFullYear(), today.getMonth(), today.getDate() - 1);
  if (key === dayKey(today)) return "Сегодня";
  if (key === dayKey(tomorrow)) return "Завтра";
  if (key === dayKey(yesterday)) return "Вчера";
  const [y, m, d] = key.split("-").map(Number);
  return new Date(y, m - 1, d).toLocaleDateString("ru-RU", {
    weekday: "short",
    day: "numeric",
    month: "long",
  });
}

export function PlansPanel({ client }: Props) {
  const [plans, setPlans] = useState<Plan[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [phrase, setPhrase] = useState("");
  const [parsing, setParsing] = useState(false);
  const [draft, setDraft] = useState<DraftPlan | null>(null);
  const [saving, setSaving] = useState(false);
  const [busyId, setBusyId] = useState<number | null>(null);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      setPlans(await client.listPlans());
      setError(null);
    } catch (e) {
      setError(describe(e));
    } finally {
      setLoading(false);
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  async function parsePhrase() {
    const text = phrase.trim();
    if (!text || parsing) return;
    setParsing(true);
    setError(null);
    try {
      const parsed = await client.parsePlan(text, Intl.DateTimeFormat().resolvedOptions().timeZone);
      setDraft({
        title: parsed.title.trim() || text,
        due: parsed.due_at ? toLocalInput(parsed.due_at) : "",
        source: parsed.source,
      });
    } catch (e) {
      setError(describe(e));
    } finally {
      setParsing(false);
    }
  }

  async function confirmDraft() {
    if (!draft) return;
    if (!draft.title.trim()) {
      setError("Нужно название плана");
      return;
    }
    const due = new Date(draft.due);
    if (!draft.due || Number.isNaN(due.getTime())) {
      setError("Укажи дату и время");
      return;
    }
    const input: PlanInput = { title: draft.title.trim(), due_at: due.toISOString() };
    setSaving(true);
    setError(null);
    try {
      const created = await client.createPlan(input);
      setPlans((prev) => [...prev, created].sort((a, b) => a.due_at.localeCompare(b.due_at)));
      setDraft(null);
      setPhrase("");
    } catch (e) {
      setError(describe(e));
    } finally {
      setSaving(false);
    }
  }

  async function toggleDone(plan: Plan) {
    setBusyId(plan.id);
    try {
      const updated = await client.updatePlan(plan.id, { done: !plan.done });
      setPlans((prev) => prev.map((p) => (p.id === plan.id ? updated : p)));
      setError(null);
    } catch (e) {
      setError(describe(e));
    } finally {
      setBusyId(null);
    }
  }

  async function remove(plan: Plan) {
    setBusyId(plan.id);
    try {
      await client.deletePlan(plan.id);
      setPlans((prev) => prev.filter((p) => p.id !== plan.id));
      setError(null);
    } catch (e) {
      setError(describe(e));
    } finally {
      setBusyId(null);
    }
  }

  const groups = useMemo(() => {
    const sorted = [...plans].sort((a, b) => a.due_at.localeCompare(b.due_at));
    const map = new Map<string, Plan[]>();
    for (const plan of sorted) {
      const key = dayKey(new Date(plan.due_at));
      const list = map.get(key) ?? [];
      list.push(plan);
      map.set(key, list);
    }
    return [...map.entries()];
  }, [plans]);

  return (
    <div className="plans-layout">
      <section className="panel">
        <div className="panel-head">
          <h2>Новый план</h2>
          <span className="pill pill-muted">ИИ разберёт фразу</span>
        </div>
        <div className="search-row">
          <input
            placeholder="Например: записался к стоматологу в среду в 14:00"
            value={phrase}
            onChange={(e) => setPhrase(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void parsePhrase();
            }}
          />
          <button onClick={() => void parsePhrase()} disabled={parsing || !phrase.trim()}>
            {parsing ? "Разбираю…" : "Разобрать"}
          </button>
        </div>
        <p className="hint">
          Напиши обычной фразой — модель вытащит название и дату. Потом можно поправить вручную.
        </p>

        {draft && (
          <div className="plan-draft">
            <div className="panel-head">
              <h3>Проверь план</h3>
              <span className="pill pill-ok">{draft.source === "llm" ? "ИИ" : "правило"}</span>
            </div>
            <label className="field">
              Название
              <input
                value={draft.title}
                onChange={(e) => setDraft({ ...draft, title: e.target.value })}
              />
            </label>
            <label className="field">
              Когда
              <input
                type="datetime-local"
                value={draft.due}
                onChange={(e) => setDraft({ ...draft, due: e.target.value })}
              />
            </label>
            {!draft.due && <p className="hint">Дата не распознана — выбери её вручную.</p>}
            <div className="editor-actions">
              <button onClick={() => void confirmDraft()} disabled={saving}>
                {saving ? "Сохраняю…" : "Сохранить план"}
              </button>
              <button className="ghost" onClick={() => setDraft(null)} disabled={saving}>
                Отмена
              </button>
            </div>
          </div>
        )}

        {error && <div className="banner banner-error">{error}</div>}
      </section>

      <section className="panel">
        <div className="panel-head">
          <h2>Планы</h2>
          <button className="ghost" onClick={() => void refresh()} disabled={loading}>
            {loading ? "Загружаю…" : "Обновить"}
          </button>
        </div>

        {groups.length === 0 && !loading && (
          <div className="empty-answer">Планов пока нет. Добавь первый слева — или спроси ИИ в заметках.</div>
        )}

        <div className="plan-groups">
          {groups.map(([key, list]) => (
            <div key={key} className="plan-group">
              <div className="plan-day">{dayLabel(key)}</div>
              <ul className="plan-list">
                {list.map((plan) => (
                  <PlanningItem
                    key={plan.id}
                    plan={plan}
                    busy={busyId === plan.id}
                    onToggle={() => void toggleDone(plan)}
                    onDelete={() => void remove(plan)}
                  />
                ))}
              </ul>
            </div>
          ))}
        </div>
      </section>
    </div>
  );
}

function PlanningItem(props: {
  plan: Plan;
  busy: boolean;
  onToggle: () => void;
  onDelete: () => void;
}) {
  const { plan, busy } = props;
  const due = new Date(plan.due_at);
  const time = due.toLocaleTimeString("ru-RU", { hour: "2-digit", minute: "2-digit" });
  return (
    <li className={plan.done ? "plan-item done" : "plan-item"}>
      <label className="plan-check">
        <input type="checkbox" checked={plan.done} onChange={props.onToggle} disabled={busy} />
        <span className="plan-time">{time}</span>
        <span className="plan-title">{plan.title}</span>
      </label>
      <div className="plan-actions">
        <button className="ghost" onClick={() => downloadPlanIcs(plan)} title="Скачать .ics для календаря">
          В календарь
        </button>
        <button className="ghost danger" onClick={props.onDelete} disabled={busy}>
          Удалить
        </button>
      </div>
    </li>
  );
}

function describe(value: unknown): string {
  if (value instanceof Error) return value.message;
  return String(value);
}
