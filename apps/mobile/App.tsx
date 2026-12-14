import { StatusBar } from "expo-status-bar";
import { fetch as expoFetch } from "expo/fetch";
import { useCallback, useEffect, useMemo, useRef, useState, type ComponentRef } from "react";
import {
  ActivityIndicator,
  FlatList,
  KeyboardAvoidingView,
  Modal,
  Platform,
  Pressable,
  RefreshControl,
  SafeAreaView,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from "react-native";
import { NoteAiClient, type AskEvent, type Note } from "@noteai/client-ts";

const API_URL = process.env.EXPO_PUBLIC_API_URL ?? "http://127.0.0.1:8095";
const API_TOKEN = process.env.EXPO_PUBLIC_API_TOKEN ?? "";

type Tab = "notes" | "ask";
type Draft = { title: string; body: string; tags: string };
const EMPTY_DRAFT: Draft = { title: "", body: "", tags: "" };

export default function App() {
  const client = useMemo(
    () =>
      new NoteAiClient({
        baseUrl: API_URL,
        token: API_TOKEN || undefined,
        fetchImpl: expoFetch as unknown as typeof fetch,
      }),
    [],
  );

  const [tab, setTab] = useState<Tab>("notes");
  const [notes, setNotes] = useState<Note[]>([]);
  const [query, setQuery] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);

  const [editorOpen, setEditorOpen] = useState(false);
  const [editing, setEditing] = useState<Note | null>(null);
  const [draft, setDraft] = useState<Draft>(EMPTY_DRAFT);
  const [saving, setSaving] = useState(false);

  const [question, setQuestion] = useState("");
  const [answer, setAnswer] = useState("");
  const [streaming, setStreaming] = useState(false);
  const [context, setContext] = useState<{ notes: number; model: string } | null>(null);
  const [askError, setAskError] = useState<string | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const scrollRef = useRef<ComponentRef<typeof ScrollView>>(null);

  const load = useCallback(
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
    void load();
  }, [load]);

  async function refresh() {
    setRefreshing(true);
    await load(query.trim());
    setRefreshing(false);
  }

  function openNew() {
    setEditing(null);
    setDraft(EMPTY_DRAFT);
    setEditorOpen(true);
  }

  function openNote(note: Note) {
    setEditing(note);
    setDraft({ title: note.title, body: note.body, tags: note.tags });
    setEditorOpen(true);
  }

  async function saveDraft() {
    if (!draft.title.trim() && !draft.body.trim()) {
      setError("Нужен заголовок или текст");
      return;
    }
    setSaving(true);
    try {
      if (editing) await client.updateNote(editing.id, draft);
      else await client.createNote(draft);
      setEditorOpen(false);
      await load(query.trim());
    } catch (e) {
      setError(describe(e));
    } finally {
      setSaving(false);
    }
  }

  async function deleteNote() {
    if (!editing) return;
    setSaving(true);
    try {
      await client.deleteNote(editing.id);
      setEditorOpen(false);
      await load(query.trim());
    } catch (e) {
      setError(describe(e));
    } finally {
      setSaving(false);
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

  return (
    <SafeAreaView style={styles.safe}>
      <StatusBar style="light" />
      <View style={styles.header}>
        <View>
          <Text style={styles.title}>📝 Note AI</Text>
          <Text style={styles.subtitle}>заметки и ассистент</Text>
        </View>
        <View style={styles.tabs}>
          <TabButton label="Заметки" active={tab === "notes"} onPress={() => setTab("notes")} />
          <TabButton label="ИИ" active={tab === "ask"} onPress={() => setTab("ask")} />
        </View>
      </View>

      {error && (
        <Pressable onPress={() => setError(null)} style={styles.banner}>
          <Text style={styles.bannerText}>{error}</Text>
        </Pressable>
      )}

      {tab === "notes" ? (
        <View style={styles.flex}>
          <View style={styles.searchRow}>
            <TextInput
              style={styles.input}
              placeholder="поиск по заметкам"
              placeholderTextColor="#6c7890"
              value={query}
              onChangeText={setQuery}
              onSubmitEditing={() => load(query.trim())}
              returnKeyType="search"
            />
            <Pressable style={styles.primary} onPress={() => load(query.trim())}>
              <Text style={styles.primaryText}>Найти</Text>
            </Pressable>
          </View>

          <FlatList
            data={notes}
            keyExtractor={(item) => String(item.id)}
            contentContainerStyle={styles.list}
            refreshControl={
              <RefreshControl refreshing={refreshing} onRefresh={refresh} tintColor="#5aa9ff" />
            }
            ListEmptyComponent={<Text style={styles.empty}>Заметок пока нет</Text>}
            renderItem={({ item }) => (
              <Pressable style={styles.note} onPress={() => openNote(item)}>
                <Text style={styles.noteTitle}>{item.title || "(без заголовка)"}</Text>
                <Text style={styles.noteBody} numberOfLines={2}>
                  {item.body}
                </Text>
                <Text style={styles.noteMeta}>
                  {formatDate(item.updated_at)}
                  {item.tags ? ` · ${item.tags}` : ""}
                </Text>
              </Pressable>
            )}
          />

          <Pressable style={styles.fab} onPress={openNew}>
            <Text style={styles.fabText}>＋</Text>
          </Pressable>
        </View>
      ) : (
        <KeyboardAvoidingView
          style={styles.flex}
          behavior={Platform.OS === "ios" ? "padding" : undefined}
        >
          <View style={styles.contextRow}>
            <Text style={styles.contextText}>
              {context
                ? `${context.notes} заметок в контексте${context.model ? ` · ${context.model}` : ""}`
                : `${notes.length} заметок доступно`}
            </Text>
          </View>

          <ScrollView
            ref={scrollRef}
            style={styles.flex}
            contentContainerStyle={styles.chatContent}
            onContentSizeChange={() => scrollRef.current?.scrollToEnd({ animated: true })}
          >
            {answer ? (
              <Text style={styles.answer}>{answer}</Text>
            ) : (
              <Text style={styles.hint}>
                {streaming
                  ? "Думаю…"
                  : "Спроси что-нибудь про свои заметки — ответ придёт потоком."}
              </Text>
            )}
            {askError && <Text style={styles.error}>{askError}</Text>}
          </ScrollView>

          <View style={styles.askRow}>
            <TextInput
              style={[styles.input, styles.askInput]}
              placeholder="что я записывал про…"
              placeholderTextColor="#6c7890"
              value={question}
              onChangeText={setQuestion}
              multiline
            />
            {streaming ? (
              <Pressable style={[styles.primary, styles.stop]} onPress={stopStream}>
                <Text style={styles.primaryText}>Стоп</Text>
              </Pressable>
            ) : (
              <Pressable
                style={[styles.primary, (!question.trim() || streaming) && styles.disabled]}
                onPress={ask}
                disabled={!question.trim()}
              >
                <Text style={styles.primaryText}>Спросить</Text>
              </Pressable>
            )}
          </View>
        </KeyboardAvoidingView>
      )}

      <Modal visible={editorOpen} animationType="slide" transparent onRequestClose={() => setEditorOpen(false)}>
        <View style={styles.modalBackdrop}>
          <View style={styles.modal}>
            <Text style={styles.modalTitle}>{editing ? "Заметка" : "Новая заметка"}</Text>
            <TextInput
              style={styles.input}
              placeholder="Заголовок"
              placeholderTextColor="#6c7890"
              value={draft.title}
              onChangeText={(title) => setDraft({ ...draft, title })}
            />
            <TextInput
              style={[styles.input, styles.bodyInput]}
              placeholder="Текст заметки"
              placeholderTextColor="#6c7890"
              value={draft.body}
              onChangeText={(body) => setDraft({ ...draft, body })}
              multiline
            />
            <TextInput
              style={styles.input}
              placeholder="теги через запятую"
              placeholderTextColor="#6c7890"
              value={draft.tags}
              onChangeText={(tags) => setDraft({ ...draft, tags })}
            />
            <View style={styles.modalActions}>
              <Pressable style={styles.ghost} onPress={() => setEditorOpen(false)}>
                <Text style={styles.ghostText}>Отмена</Text>
              </Pressable>
              {editing && (
                <Pressable style={[styles.ghost, styles.danger]} onPress={deleteNote}>
                  <Text style={[styles.ghostText, styles.dangerText]}>Удалить</Text>
                </Pressable>
              )}
              <Pressable style={styles.primary} onPress={saveDraft} disabled={saving}>
                {saving ? (
                  <ActivityIndicator color="#08101c" />
                ) : (
                  <Text style={styles.primaryText}>Сохранить</Text>
                )}
              </Pressable>
            </View>
          </View>
        </View>
      </Modal>
    </SafeAreaView>
  );
}

function TabButton({ label, active, onPress }: { label: string; active: boolean; onPress: () => void }) {
  return (
    <Pressable style={[styles.tab, active && styles.tabActive]} onPress={onPress}>
      <Text style={[styles.tabText, active && styles.tabTextActive]}>{label}</Text>
    </Pressable>
  );
}

function formatDate(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString("ru-RU", { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" });
}

function describe(value: unknown): string {
  return value instanceof Error ? value.message : String(value);
}

function isAbort(value: unknown): boolean {
  return value instanceof Error && value.name === "AbortError";
}

const styles = StyleSheet.create({
  safe: { flex: 1, backgroundColor: "#0b0e14" },
  flex: { flex: 1 },
  header: {
    flexDirection: "row",
    alignItems: "center",
    justifyContent: "space-between",
    paddingHorizontal: 16,
    paddingTop: 48,
    paddingBottom: 12,
  },
  title: { color: "#e7ecf5", fontSize: 22, fontWeight: "700" },
  subtitle: { color: "#8b98ad", fontSize: 12, marginTop: 2 },
  tabs: { flexDirection: "row", backgroundColor: "#121722", borderRadius: 12, padding: 3 },
  tab: { paddingHorizontal: 14, paddingVertical: 7, borderRadius: 9 },
  tabActive: { backgroundColor: "#1f2b40" },
  tabText: { color: "#8b98ad", fontSize: 13 },
  tabTextActive: { color: "#e7ecf5", fontWeight: "600" },
  banner: {
    marginHorizontal: 16,
    marginBottom: 8,
    padding: 10,
    borderRadius: 10,
    backgroundColor: "rgba(255,107,107,0.12)",
    borderWidth: 1,
    borderColor: "rgba(255,107,107,0.35)",
  },
  bannerText: { color: "#ffb3b3", fontSize: 13 },
  searchRow: { flexDirection: "row", gap: 8, paddingHorizontal: 16, paddingBottom: 8 },
  input: {
    flex: 1,
    backgroundColor: "#171e2c",
    borderWidth: 1,
    borderColor: "#243044",
    borderRadius: 10,
    color: "#e7ecf5",
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: 15,
  },
  bodyInput: { minHeight: 110, textAlignVertical: "top" },
  primary: {
    backgroundColor: "#5aa9ff",
    borderRadius: 10,
    paddingHorizontal: 14,
    justifyContent: "center",
    alignItems: "center",
    minWidth: 84,
  },
  primaryText: { color: "#08101c", fontWeight: "700", fontSize: 14 },
  stop: { backgroundColor: "#ff8f8f" },
  disabled: { opacity: 0.45 },
  list: { paddingHorizontal: 16, paddingBottom: 96, gap: 8 },
  note: {
    backgroundColor: "#121722",
    borderWidth: 1,
    borderColor: "#243044",
    borderRadius: 12,
    padding: 12,
  },
  noteTitle: { color: "#e7ecf5", fontSize: 15, fontWeight: "600" },
  noteBody: { color: "#8b98ad", fontSize: 13, marginTop: 3 },
  noteMeta: { color: "#6c7890", fontSize: 11, marginTop: 6 },
  empty: { color: "#8b98ad", textAlign: "center", marginTop: 40 },
  fab: {
    position: "absolute",
    right: 20,
    bottom: 24,
    width: 56,
    height: 56,
    borderRadius: 28,
    backgroundColor: "#5aa9ff",
    justifyContent: "center",
    alignItems: "center",
    elevation: 4,
  },
  fabText: { color: "#08101c", fontSize: 26, fontWeight: "700", marginTop: -2 },
  contextRow: { paddingHorizontal: 16, paddingBottom: 8 },
  contextText: { color: "#3ecf8e", fontSize: 12 },
  chatContent: { paddingHorizontal: 16, paddingBottom: 16 },
  answer: { color: "#e7ecf5", fontSize: 15, lineHeight: 23 },
  hint: { color: "#8b98ad", fontSize: 14, lineHeight: 21, marginTop: 8 },
  error: { color: "#ff8f8f", fontSize: 13, marginTop: 12 },
  askRow: {
    flexDirection: "row",
    gap: 8,
    paddingHorizontal: 16,
    paddingVertical: 12,
    borderTopWidth: 1,
    borderTopColor: "#243044",
    alignItems: "flex-end",
  },
  askInput: { maxHeight: 120, paddingTop: 10 },
  modalBackdrop: { flex: 1, backgroundColor: "rgba(4,7,12,0.75)", justifyContent: "flex-end" },
  modal: {
    backgroundColor: "#121722",
    borderTopLeftRadius: 18,
    borderTopRightRadius: 18,
    padding: 16,
    gap: 10,
    borderTopWidth: 1,
    borderColor: "#243044",
  },
  modalTitle: { color: "#e7ecf5", fontSize: 16, fontWeight: "700", marginBottom: 4 },
  modalActions: { flexDirection: "row", gap: 8, justifyContent: "flex-end", marginTop: 6 },
  ghost: { paddingHorizontal: 12, paddingVertical: 10, borderRadius: 10, borderWidth: 1, borderColor: "#243044" },
  ghostText: { color: "#e7ecf5", fontSize: 14 },
  danger: { borderColor: "rgba(255,107,107,0.4)" },
  dangerText: { color: "#ff8f8f" },
});
