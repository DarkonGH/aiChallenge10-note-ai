import { Text, View } from "react-native";
import {
  parseCountResult,
  parseNoteResult,
  parsePlansResult,
  parseSearchNotesResult,
  parseToolError,
  type AgentToolResult,
} from "@noteai/client-ts";
import { formatDate } from "./format";
import { styles } from "./styles";

export function ToolResults({ results }: { results: AgentToolResult[] }) {
  if (results.length === 0) return null;
  return (
    <View style={styles.toolResults}>
      {results.map((item) => (
        <ToolResult key={item.id} item={item} />
      ))}
    </View>
  );
}

function ToolResult({ item }: { item: AgentToolResult }) {
  if (!item.ok) {
    const error = parseToolError(item.result);
    return (
      <View style={[styles.toolCard, styles.toolCardError]}>
        <Text style={styles.toolErrorText}>
          Не удалось выполнить «{toolLabel(item.name).toLowerCase()}»: {error || "неизвестная ошибка"}
        </Text>
      </View>
    );
  }

  switch (item.name) {
    case "search_notes": {
      const data = parseSearchNotesResult(item.result);
      if (data.notes.length === 0) {
        return (
          <View style={styles.toolCard}>
            <Text style={styles.toolEmpty}>По запросу ничего не найдено.</Text>
          </View>
        );
      }
      return (
        <View style={styles.toolCard}>
          <View style={styles.toolHead}>
            <Text style={styles.toolKicker}>Найденные заметки</Text>
            <Text style={styles.toolCount}>{data.count}</Text>
          </View>
          {data.notes.map((note) => (
            <View style={styles.toolNote} key={note.noteId}>
              <Text style={styles.toolNoteTitle}>{note.title}</Text>
              {note.tags ? <Text style={styles.toolNoteTags}>{note.tags}</Text> : null}
              {note.snippet ? (
                <Text style={styles.toolNoteSnippet}>{clip(note.snippet, 420)}</Text>
              ) : null}
            </View>
          ))}
        </View>
      );
    }
    case "get_note": {
      const note = parseNoteResult(item.result);
      if (!note) return null;
      return (
        <View style={styles.toolCard}>
          <View style={styles.toolHead}>
            <Text style={styles.toolKicker}>Заметка</Text>
            <Text style={styles.toolCount}>#{note.id}</Text>
          </View>
          <View style={styles.toolNote}>
            <Text style={styles.toolNoteTitle}>{note.title || "Без названия"}</Text>
            {note.tags ? <Text style={styles.toolNoteTags}>{note.tags}</Text> : null}
            {note.body ? <Text style={styles.toolNoteSnippet}>{clip(note.body, 900)}</Text> : null}
          </View>
        </View>
      );
    }
    case "list_plans": {
      const data = parsePlansResult(item.result);
      return (
        <View style={styles.toolCard}>
          <View style={styles.toolHead}>
            <Text style={styles.toolKicker}>Планы</Text>
            <Text style={styles.toolCount}>{data.count}</Text>
          </View>
          {data.plans.length === 0 ? (
            <Text style={styles.toolEmpty}>Планов нет.</Text>
          ) : (
            data.plans.map((plan) => (
              <View style={styles.toolNote} key={plan.id}>
                <Text style={styles.toolNoteTitle}>
                  {plan.done ? "✓ " : ""}
                  {plan.title}
                </Text>
                <Text style={styles.toolNoteTags}>{formatDate(plan.due_at)}</Text>
              </View>
            ))
          )}
        </View>
      );
    }
    case "count": {
      const count = parseCountResult(item.result);
      if (count === null) return null;
      return (
        <View style={styles.toolCard}>
          <Text style={styles.toolKicker}>Подсчёт</Text>
          <Text style={styles.toolCountValue}>{count}</Text>
        </View>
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
    default:
      return name;
  }
}
