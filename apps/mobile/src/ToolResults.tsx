import { Text, View } from "react-native";
import {
  aggregateToolResults,
  type AgentToolResult,
} from "@noteai/client-ts";
import { formatDate } from "./format";
import { styles } from "./styles";

export function ToolResults({ results }: { results: AgentToolResult[] }) {
  const data = aggregateToolResults(results);
  if (data.notes.length === 0 && data.planCalls === 0 && data.counts.length === 0 && data.errors.length === 0) {
    return null;
  }
  return (
    <View style={styles.toolResults}>
      {data.notes.length > 0 ? (
        <View style={styles.toolCard}>
          <View style={styles.toolHead}>
            <Text style={styles.toolKicker}>Заметки в контексте</Text>
            <Text style={styles.toolCount}>
              {data.notes.length}
              {data.readCount > 0 ? ` · прочитано ${data.readCount}` : ""}
            </Text>
          </View>
          {data.notes.map((note) => (
            <View style={styles.toolNote} key={note.noteId}>
              <Text style={styles.toolNoteTitle}>{note.title}</Text>
              {note.tags ? <Text style={styles.toolNoteTags}>{note.tags}</Text> : null}
              {note.snippet ? (
                <Text style={styles.toolNoteSnippet}>
                  {clip(note.snippet, note.read ? 900 : 420)}
                </Text>
              ) : null}
            </View>
          ))}
        </View>
      ) : data.searched ? (
        <View style={styles.toolCard}>
          <Text style={styles.toolEmpty}>По запросу ничего не найдено.</Text>
        </View>
      ) : null}

      {data.planCalls > 0 ? (
        <View style={styles.toolCard}>
          <View style={styles.toolHead}>
            <Text style={styles.toolKicker}>Планы</Text>
            <Text style={styles.toolCount}>{data.planCount}</Text>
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
      ) : null}

      {data.counts.length > 0 ? (
        <View style={styles.toolCard}>
          <Text style={styles.toolKicker}>Подсчёт</Text>
          <Text style={styles.toolCountValue}>{data.counts.join(" · ")}</Text>
        </View>
      ) : null}

      {data.errors.map((item) => (
        <View style={[styles.toolCard, styles.toolCardError]} key={item.id}>
          <Text style={styles.toolErrorText}>
            Не удалось выполнить «{toolLabel(item.name).toLowerCase()}»: {item.message}
          </Text>
        </View>
      ))}
    </View>
  );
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
