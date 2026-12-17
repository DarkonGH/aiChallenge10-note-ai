import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ActivityIndicator, Alert, KeyboardAvoidingView, Pressable, ScrollView, Text, TextInput, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import * as Calendar from "expo-calendar";
import { ExpoSpeechRecognitionModule, useSpeechRecognitionEvent } from "expo-speech-recognition";
import type { NoteAiClient, Plan } from "@noteai/client-ts";
import { colors, styles } from "./styles";
import { dayKey, dayLabel, describe, formatTime, parseLocalInput, toLocalInput } from "./format";

interface Props {
  client: NoteAiClient;
}

interface DraftPlan {
  title: string;
  due: string;
  source: string;
}

export function PlansTab({ client }: Props) {
  const insets = useSafeAreaInsets();
  const [listening, setListening] = useState(false);
  const [interim, setInterim] = useState("");
  const basePhraseRef = useRef("");
  const [plans, setPlans] = useState<Plan[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [phrase, setPhrase] = useState("");
  const [parsing, setParsing] = useState(false);
  const [draft, setDraft] = useState<DraftPlan | null>(null);
  const [saving, setSaving] = useState(false);
  const [busyId, setBusyId] = useState<number | null>(null);
  const [calendarBusy, setCalendarBusy] = useState<number | null>(null);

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

  useSpeechRecognitionEvent("result", (event) => {
    const text = (event.results?.[0]?.transcript ?? "").trim();
    if (event.isFinal) {
      if (text) {
        const next = joinPhrase(basePhraseRef.current, text);
        basePhraseRef.current = next;
        setPhrase(next);
      }
      setInterim("");
      setListening(false);
    } else if (text) {
      setInterim(text);
    }
  });

  useSpeechRecognitionEvent("error", (event) => {
    setListening(false);
    setInterim("");
    setError(speechErrorMessage(event.error));
  });

  useSpeechRecognitionEvent("end", () => {
    setListening(false);
    setInterim("");
  });

  useEffect(() => {
    return () => {
      try {
        ExpoSpeechRecognitionModule.abort();
      } catch {
        /* module unavailable */
      }
    };
  }, []);

  async function toggleMic() {
    if (listening) {
      ExpoSpeechRecognitionModule.stop();
      setListening(false);
      setInterim("");
      return;
    }
    setError(null);
    try {
      const permission = await ExpoSpeechRecognitionModule.requestPermissionsAsync();
      if (!permission.granted) {
        setError("Нужно разрешение на микрофон и распознавание речи");
        return;
      }
      if (!ExpoSpeechRecognitionModule.isRecognitionAvailable()) {
        setError("Распознавание речи недоступно на этом устройстве — используй микрофон клавиатуры");
        return;
      }
      basePhraseRef.current = phrase;
      setInterim("");
      ExpoSpeechRecognitionModule.start({
        lang: "ru-RU",
        interimResults: true,
        continuous: false,
        addsPunctuation: true,
      });
      setListening(true);
    } catch (e) {
      setError(describe(e));
    }
  }

  async function parsePhrase() {
    const text = phrase.trim();
    if (!text || parsing) return;
    setParsing(true);
    setError(null);
    try {
      const parsed = await client.parsePlan(text);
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
    const due = parseLocalInput(draft.due);
    if (!due) {
      setError("Укажи дату и время в формате 2026-12-16 14:00");
      return;
    }
    setSaving(true);
    setError(null);
    try {
      const created = await client.createPlan({ title: draft.title.trim(), due_at: due.toISOString() });
      setPlans((prev) => [...prev, created].sort((a, b) => a.due_at.localeCompare(b.due_at)));
      setDraft(null);
      setPhrase("");
      basePhraseRef.current = "";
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

  async function addToCalendar(plan: Plan) {
    setCalendarBusy(plan.id);
    try {
      const permission = await Calendar.requestCalendarPermissions();
      if (!permission.granted) {
        Alert.alert("Нет доступа к календарю", "Разреши доступ к календарю в настройках телефона.");
        return;
      }
      const calendars = await Calendar.getCalendars(Calendar.EntityTypes.EVENT);
      const writable = calendars.filter((c) => c.allowsModifications);
      if (writable.length === 0) {
        Alert.alert("Не найден календарь", "На телефоне нет календаря, куда можно записать событие.");
        return;
      }
      const target = writable.find((c) => c.isPrimary) ?? writable[0];
      const start = new Date(plan.due_at);
      const end = new Date(start.getTime() + 60 * 60 * 1000);
      await target.createEvent({
        title: plan.title,
        startDate: start,
        endDate: end,
        alarms: [{ relativeOffset: -60 }],
        notes: "Добавлено из Note AI",
      });
      Alert.alert("Добавлено в календарь", `${plan.title} · напоминание за час`);
    } catch (e) {
      Alert.alert("Не удалось добавить", describe(e));
    } finally {
      setCalendarBusy(null);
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
    <KeyboardAvoidingView style={styles.flex} behavior="padding">
    <ScrollView
      style={styles.flex}
      contentContainerStyle={[styles.plansContent, { paddingBottom: 120 + insets.bottom }]}
      keyboardShouldPersistTaps="handled"
    >
      <Text style={styles.fieldLabel}>Новый план — напиши или надиктуй фразой</Text>
      <TextInput
        style={[styles.input, styles.phraseInput]}
        placeholder="к стоматологу в среду в 14:00"
        placeholderTextColor={colors.faint}
        value={listening && interim ? joinPhrase(phrase, interim) : phrase}
        onChangeText={(text) => {
          if (listening) return;
          setPhrase(text);
          basePhraseRef.current = text;
        }}
        editable={!listening}
        multiline
        textAlignVertical="top"
      />
      <View style={styles.planButtonsRow}>
        <Pressable
          style={[styles.micBtn, listening && styles.micBtnActive]}
          onPress={() => void toggleMic()}
        >
          <Text style={[styles.micBtnText, listening && styles.micBtnTextActive]}>
            {listening ? "■ Остановить" : "🎙 Микрофон"}
          </Text>
        </Pressable>
        <Pressable
          style={[styles.primary, (parsing || !phrase.trim() || listening) && styles.disabled]}
          onPress={() => void parsePhrase()}
          disabled={parsing || !phrase.trim() || listening}
        >
          {parsing ? <ActivityIndicator color="#08101c" /> : <Text style={styles.primaryText}>Разобрать</Text>}
        </Pressable>
      </View>
      {listening && <Text style={styles.hint}>Слушаю… Говори фразу — текст появится в поле выше.</Text>}

      {draft && (
        <View style={styles.planDraft}>
          <View style={styles.planDraftRow}>
            <Text style={styles.planDraftTitle}>Проверь план</Text>
            <Text style={styles.userHandle}>{draft.source === "llm" ? "ИИ" : "правило"}</Text>
          </View>
          <Text style={styles.fieldLabel}>Название</Text>
          <TextInput
            style={styles.input}
            value={draft.title}
            onChangeText={(title) => setDraft({ ...draft, title })}
          />
          <Text style={styles.fieldLabel}>Когда (YYYY-MM-DD HH:MM)</Text>
          <TextInput
            style={styles.input}
            placeholder="2026-12-16 14:00"
            placeholderTextColor={colors.faint}
            value={draft.due}
            onChangeText={(due) => setDraft({ ...draft, due })}
            autoCapitalize="none"
            keyboardType="numbers-and-punctuation"
          />
          {!draft.due && <Text style={styles.hint}>Дата не распознана — впиши её вручную.</Text>}
          <View style={styles.modalActions}>
            <Pressable style={styles.ghost} onPress={() => setDraft(null)} disabled={saving}>
              <Text style={styles.ghostText}>Отмена</Text>
            </Pressable>
            <Pressable style={styles.primary} onPress={() => void confirmDraft()} disabled={saving}>
              {saving ? (
                <ActivityIndicator color="#08101c" />
              ) : (
                <Text style={styles.primaryText}>Сохранить</Text>
              )}
            </Pressable>
          </View>
        </View>
      )}

      {error && (
        <Pressable onPress={() => setError(null)} style={styles.banner}>
          <Text style={styles.bannerText}>{error}</Text>
        </Pressable>
      )}

      <View style={styles.planDraftRow}>
        <Text style={styles.planDraftTitle}>Планы</Text>
        <Pressable style={styles.smallBtn} onPress={() => void refresh()} disabled={loading}>
          <Text style={styles.smallBtnText}>{loading ? "Загружаю…" : "Обновить"}</Text>
        </Pressable>
      </View>

      {groups.length === 0 && !loading && (
        <Text style={styles.empty}>Планов пока нет. Добавь первый фразой выше.</Text>
      )}

      {groups.map(([key, list]) => (
        <View key={key}>
          <Text style={styles.planDay}>{dayLabel(key)}</Text>
          <View style={{ gap: 8, marginTop: 6 }}>
            {list.map((plan) => (
              <View key={plan.id} style={[styles.planItem, plan.done && styles.planItemDone]}>
                <View style={styles.planMain}>
                  <Pressable
                    style={[styles.planCheck, plan.done && styles.planCheckDone]}
                    onPress={() => void toggleDone(plan)}
                    disabled={busyId === plan.id}
                  >
                    {plan.done && <Text style={styles.planCheckMark}>✓</Text>}
                  </Pressable>
                  <Text style={styles.planTime}>{formatTime(plan.due_at)}</Text>
                  <Text style={[styles.planTitle, plan.done && styles.planTitleDone]}>{plan.title}</Text>
                </View>
                <View style={styles.planActions}>
                  <Pressable
                    style={[styles.smallBtn, calendarBusy === plan.id && styles.disabled]}
                    onPress={() => void addToCalendar(plan)}
                    disabled={calendarBusy === plan.id}
                  >
                    <Text style={styles.smallBtnText}>
                      {calendarBusy === plan.id ? "Добавляю…" : "В календарь"}
                    </Text>
                  </Pressable>
                  <Pressable
                    style={[styles.smallBtn, styles.smallDanger]}
                    onPress={() => void remove(plan)}
                    disabled={busyId === plan.id}
                  >
                    <Text style={styles.smallDangerText}>Удалить</Text>
                  </Pressable>
                </View>
              </View>
            ))}
          </View>
        </View>
      ))}
    </ScrollView>
    </KeyboardAvoidingView>
  );
}

function joinPhrase(base: string, text: string): string {
  const b = base.trim();
  const t = text.trim();
  if (!b) return t;
  if (!t) return b;
  return `${b} ${t}`;
}

function speechErrorMessage(code: string): string {
  switch (code) {
    case "not-allowed":
      return "Нужно разрешение на микрофон и распознавание речи";
    case "service-not-allowed":
    case "language-not-supported":
      return "Распознавание речи недоступно на этом устройстве — используй микрофон клавиатуры";
    case "no-speech":
      return "Речь не распознана — попробуй ещё раз";
    case "network":
      return "Нет сети для распознавания речи — проверь подключение";
    case "aborted":
      return "";
    default:
      return `Не удалось распознать речь (${code}) — попробуй ещё раз или используй микрофон клавиатуры`;
  }
}
