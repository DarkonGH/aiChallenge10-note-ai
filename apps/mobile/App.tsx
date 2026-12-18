import { StatusBar } from "expo-status-bar";
import { fetch as expoFetch } from "expo/fetch";
import * as SecureStore from "expo-secure-store";
import { useCallback, useEffect, useMemo, useRef, useState, type ComponentRef } from "react";
import {
  ActivityIndicator,
  FlatList,
  KeyboardAvoidingView,
  Modal,
  Pressable,
  RefreshControl,
  ScrollView,
  Text,
  TextInput,
  View,
} from "react-native";
import { SafeAreaProvider, useSafeAreaInsets } from "react-native-safe-area-context";
import {
  ApiError,
  NoteAiClient,
  groupAgentSteps,
  isReadOnlyTool,
  type AgentToolResult,
  type AskEvent,
  type Note,
  type User,
} from "@noteai/client-ts";
import { styles, colors } from "./src/styles";
import { describe, formatDate, isAbort } from "./src/format";
import { AuthView } from "./src/AuthView";
import { PlansTab } from "./src/PlansTab";
import { ToolResults } from "./src/ToolResults";

const API_URL = process.env.EXPO_PUBLIC_API_URL ?? "http://127.0.0.1:8095";
const API_TOKEN = process.env.EXPO_PUBLIC_API_TOKEN ?? "";
const TOKEN_KEY = "noteai.token";

type Tab = "notes" | "plans" | "ask";
type Draft = { title: string; body: string; tags: string };
type AgentStep = { id: string; name: string; status: "running" | "done" | "error" };
type PendingConfirm = {
  actionId: string;
  callId: string;
  tool: string;
  arguments: Record<string, unknown>;
  summary: string;
  expiresAt: string;
};
const EMPTY_DRAFT: Draft = { title: "", body: "", tags: "" };

async function loadStoredToken(): Promise<string> {
  try {
    const stored = await SecureStore.getItemAsync(TOKEN_KEY);
    return stored || API_TOKEN;
  } catch {
    return API_TOKEN;
  }
}

async function storeToken(value: string): Promise<void> {
  try {
    if (value) await SecureStore.setItemAsync(TOKEN_KEY, value);
    else await SecureStore.deleteItemAsync(TOKEN_KEY);
  } catch {
    /* storage unavailable */
  }
}

export default function App() {
  return (
    <SafeAreaProvider>
      <AppInner />
    </SafeAreaProvider>
  );
}

function AppInner() {
  const insets = useSafeAreaInsets();
  const [token, setToken] = useState("");
  const [tokenLoaded, setTokenLoaded] = useState(false);
  const [user, setUser] = useState<User | null>(null);
  const [checking, setChecking] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  const fetchImpl = expoFetch as unknown as typeof fetch;
  const anonClient = useMemo(() => new NoteAiClient({ baseUrl: API_URL, fetchImpl }), [fetchImpl]);
  const client = useMemo(
    () => new NoteAiClient({ baseUrl: API_URL, token: token || undefined, fetchImpl }),
    [fetchImpl, token],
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
  const [context, setContext] = useState<{ notes: number; plans: number; model: string } | null>(null);
  const [askError, setAskError] = useState<string | null>(null);
  const [steps, setSteps] = useState<AgentStep[]>([]);
  const [toolResults, setToolResults] = useState<AgentToolResult[]>([]);
  const [pending, setPending] = useState<PendingConfirm | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const scrollRef = useRef<ComponentRef<typeof ScrollView>>(null);

  useEffect(() => {
    let cancelled = false;
    loadStoredToken().then((saved) => {
      if (cancelled) return;
      setToken(saved);
      setTokenLoaded(true);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    if (!tokenLoaded) return;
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
        setNotice(null);
        setChecking(false);
      })
      .catch((e) => {
        if (cancelled) return;
        if (e instanceof ApiError && e.status === 401) {
          void storeToken("");
          setToken("");
          setUser(null);
          setNotice("Сессия истекла — войди ещё раз");
        } else {
          setError(describe(e));
        }
        setChecking(false);
      });
    return () => {
      cancelled = true;
    };
  }, [client, token, tokenLoaded]);

  const load = useCallback(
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
    if (user) void load();
  }, [user, load]);

  function onAuth(newToken: string) {
    setNotice(null);
    setToken(newToken);
    void storeToken(newToken);
  }

  function logout(message?: string) {
    abortRef.current?.abort();
    void storeToken("");
    setToken("");
    setUser(null);
    setNotes([]);
    setAnswer("");
    setContext(null);
    setSteps([]);
    setToolResults([]);
    setPending(null);
    setTab("notes");
    setNotice(message ?? null);
  }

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

  function applyAgentEvent(event: AskEvent) {
    switch (event.type) {
      case "delta":
        setAnswer((prev) => prev + event.text);
        break;
      case "context":
        setContext({ notes: event.notes, plans: event.plans ?? 0, model: event.model });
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

  async function ask() {
    const text = question.trim();
    if (!text || streaming) return;
    setQuestion("");
    setAnswer("");
    setAskError(null);
    setContext(null);
    setSteps([]);
    setToolResults([]);
    setPending(null);
    setStreaming(true);
    const controller = new AbortController();
    abortRef.current = controller;
    try {
      await client.ask(text, {
        signal: controller.signal,
        onEvent: applyAgentEvent,
      });
    } catch (e) {
      if (!isAbort(e)) setAskError(describe(e));
    } finally {
      setStreaming(false);
      abortRef.current = null;
    }
  }

  async function confirmAction(approve: boolean) {
    if (!pending || streaming) return;
    const action = pending;
    setPending(null);
    setAskError(null);
    setStreaming(true);
    const controller = new AbortController();
    abortRef.current = controller;
    try {
      await client.confirmAction(action.actionId, approve, {
        signal: controller.signal,
        onEvent: applyAgentEvent,
      });
    } catch (e) {
      if (!isAbort(e)) setAskError(describe(e));
    } finally {
      setStreaming(false);
      abortRef.current = null;
      if (approve) void load(query.trim());
    }
  }

  function stopStream() {
    abortRef.current?.abort();
  }

  if (!tokenLoaded || (checking && !user)) {
    return (
      <View style={styles.safe}>
        <StatusBar style="light" />
        <Text style={styles.loading}>Загрузка…</Text>
      </View>
    );
  }

  if (!user) {
    return (
      <View style={styles.safe}>
        <StatusBar style="light" />
        <AuthView client={anonClient} onAuth={onAuth} notice={notice} />
      </View>
    );
  }

  return (
    <View style={styles.safe}>
      <StatusBar style="light" />
      <View style={[styles.header, { paddingTop: insets.top + 12 }]}>
        <View style={styles.headerTop}>
          <View>
            <Text style={styles.title}>📝 Note AI</Text>
            <Text style={styles.subtitle}>заметки, планы и ассистент</Text>
          </View>
          <View style={styles.userRow}>
            <Text style={styles.userHandle}>@{user.handle}</Text>
            <Pressable style={styles.ghost} onPress={() => logout()}>
              <Text style={styles.ghostText}>Выйти</Text>
            </Pressable>
          </View>
        </View>
        <View style={styles.tabs}>
          <TabButton label="Заметки" active={tab === "notes"} onPress={() => setTab("notes")} />
          <TabButton label="Планы" active={tab === "plans"} onPress={() => setTab("plans")} />
          <TabButton label="ИИ" active={tab === "ask"} onPress={() => setTab("ask")} />
        </View>
      </View>

      {error && (
        <Pressable onPress={() => setError(null)} style={styles.banner}>
          <Text style={styles.bannerText}>{error}</Text>
        </Pressable>
      )}

      {tab === "notes" && (
        <View style={styles.flex}>
          <View style={styles.searchRow}>
            <TextInput
              style={[styles.input, styles.searchInput]}
              placeholder="поиск по заметкам"
              placeholderTextColor={colors.faint}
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
            contentContainerStyle={[styles.list, { paddingBottom: 110 + insets.bottom }]}
            refreshControl={
              <RefreshControl refreshing={refreshing} onRefresh={refresh} tintColor={colors.accent} />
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

          <Pressable style={[styles.fab, { bottom: 24 + insets.bottom }]} onPress={openNew}>
            <Text style={styles.fabText}>＋</Text>
          </Pressable>
        </View>
      )}

      {tab === "plans" && <PlansTab client={client} />}

      {tab === "ask" && (
        <KeyboardAvoidingView style={styles.flex} behavior="padding">
          <View style={styles.contextRow}>
            <Text style={styles.contextText}>
              {context
                ? `${context.notes} заметок и ${context.plans} планов в контексте${
                    context.model ? ` · ${context.model}` : ""
                  }`
                : `${notes.length} заметок доступно`}
            </Text>
          </View>

          <ScrollView
            ref={scrollRef}
            style={styles.flex}
            contentContainerStyle={styles.chatContent}
            onContentSizeChange={() => scrollRef.current?.scrollToEnd({ animated: true })}
          >
            {steps.length > 0 && (
              <View style={styles.agentSteps}>
                {groupAgentSteps(steps).map((step) => (
                  <View
                    key={step.name}
                    style={[
                      styles.agentStep,
                      step.status === "done" && styles.agentStepDone,
                      step.status === "error" && styles.agentStepError,
                    ]}
                  >
                    <Text style={styles.agentStepText}>
                      {step.status === "running" ? "…" : step.status === "done" ? "✓" : "!"}{" "}
                      {toolLabel(step.name)}
                      {step.count > 1 ? ` ×${step.count}` : ""}
                    </Text>
                  </View>
                ))}
              </View>
            )}
            <ToolResults results={toolResults} />
            {answer ? (
              <Text style={styles.answer}>{answer}</Text>
            ) : (
              <Text style={styles.hint}>
                {streaming
                  ? "Думаю…"
                  : pending
                    ? "Подтверди действие в карточке ниже, и ассистент продолжит."
                    : "Спроси про свои заметки или планы — ассистент сам найдёт, изменит или создаст нужное."}
              </Text>
            )}
            {askError && <Text style={styles.error}>{askError}</Text>}
            {pending && (
              <View style={styles.confirmCard}>
                <Text style={styles.confirmBadge}>Нужно подтверждение</Text>
                <Text style={styles.confirmSummary}>{pending.summary}</Text>
                <Text style={styles.confirmArgs}>{JSON.stringify(pending.arguments, null, 2)}</Text>
                <View style={styles.confirmActions}>
                  <Pressable
                    style={[styles.primary, streaming && styles.disabled]}
                    onPress={() => void confirmAction(true)}
                    disabled={streaming}
                  >
                    {streaming ? (
                      <ActivityIndicator color="#08101c" />
                    ) : (
                      <Text style={styles.primaryText}>Подтвердить</Text>
                    )}
                  </Pressable>
                  <Pressable
                    style={[styles.ghost, styles.danger]}
                    onPress={() => void confirmAction(false)}
                    disabled={streaming}
                  >
                    <Text style={[styles.ghostText, styles.dangerText]}>Отменить</Text>
                  </Pressable>
                </View>
              </View>
            )}
          </ScrollView>

          <View style={[styles.askRow, { paddingBottom: Math.max(insets.bottom, 10) }]}>
            <TextInput
              style={[styles.input, styles.askInput]}
              placeholder="что у меня на этой неделе?"
              placeholderTextColor={colors.faint}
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
        <KeyboardAvoidingView style={styles.flex} behavior="padding">
        <View style={styles.modalBackdrop}>
          <View style={[styles.modal, { paddingBottom: insets.bottom + 16 }]}>
            <Text style={styles.modalTitle}>{editing ? "Заметка" : "Новая заметка"}</Text>
            <TextInput
              style={styles.input}
              placeholder="Заголовок"
              placeholderTextColor={colors.faint}
              value={draft.title}
              onChangeText={(title) => setDraft({ ...draft, title })}
            />
            <TextInput
              style={[styles.input, styles.bodyInput]}
              placeholder="Текст заметки"
              placeholderTextColor={colors.faint}
              value={draft.body}
              onChangeText={(body) => setDraft({ ...draft, body })}
              multiline
            />
            <TextInput
              style={styles.input}
              placeholder="теги через запятую"
              placeholderTextColor={colors.faint}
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
        </KeyboardAvoidingView>
      </Modal>
    </View>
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

function TabButton({ label, active, onPress }: { label: string; active: boolean; onPress: () => void }) {
  return (
    <Pressable style={[styles.tab, active && styles.tabActive]} onPress={onPress}>
      <Text style={[styles.tabText, active && styles.tabTextActive]}>{label}</Text>
    </Pressable>
  );
}
