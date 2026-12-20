import * as SecureStore from "expo-secure-store";
import * as Speech from "expo-speech";

export type VoiceName = "system" | "male" | "female";

export interface VoiceSettings {
  enabled: boolean;
  name: VoiceName;
  voiceId?: string;
}

export interface VoiceOption {
  id: string;
  label: string;
  name?: string;
  language?: string;
  gender: "male" | "female" | "unknown";
}

const VOICE_KEY = "noteai.voice";

const DEFAULT_SETTINGS: VoiceSettings = { enabled: true, name: "system" };

export async function loadVoiceSettings(): Promise<VoiceSettings> {
  try {
    const raw = await SecureStore.getItemAsync(VOICE_KEY);
    if (!raw) return DEFAULT_SETTINGS;
    const parsed = JSON.parse(raw) as Partial<VoiceSettings>;
    const name: VoiceName = parsed.name === "male" || parsed.name === "female" ? parsed.name : "system";
    return {
      enabled: parsed.enabled !== false,
      name,
      voiceId: typeof parsed.voiceId === "string" && parsed.voiceId ? parsed.voiceId : undefined,
    };
  } catch {
    return DEFAULT_SETTINGS;
  }
}

export async function saveVoiceSettings(settings: VoiceSettings): Promise<void> {
  try {
    await SecureStore.setItemAsync(VOICE_KEY, JSON.stringify(settings));
  } catch {
    /* storage unavailable */
  }
}

// Strip the small amount of Markdown the model uses so TTS does not read
// asterisks, backticks and link URLs aloud.
export function cleanSpeechText(text: string): string {
  return text
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, " ")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/[*_`~#>]+/g, " ")
    .replace(/^[\s•\-–—]+/gm, " ")
    .replace(/\s+/g, " ")
    .trim();
}

const FEMALE_HINTS = ["female", "жен", "woman", "ruf", "svetlana", "alena", "milena", "oksana", "irina", "katya", "yana", "polina", "elena"];
const MALE_HINTS = ["male", "муж", "man", "rud", "dmitri", "dmitry", "pavel", "alex", "yuri", "andrey", "artem", "maxim"];

function hasHint(text: string, hints: string[]): boolean {
  return hints.some((hint) => text.includes(hint));
}

function detectGender(label: string): "male" | "female" | "unknown" {
  const low = label.toLowerCase();
  if (hasHint(low, FEMALE_HINTS)) return "female";
  if (low.includes("male") || hasHint(low, MALE_HINTS)) return "male";
  return "unknown";
}

function isRussian(voice: { language?: string; identifier?: string; name?: string }): boolean {
  const lang = (voice.language ?? "").toLowerCase();
  if (lang.startsWith("ru") || lang.includes("rus")) return true;
  const label = `${voice.identifier ?? ""} ${voice.name ?? ""}`.toLowerCase();
  return /(^|[^a-z])(ru|rus)([^a-z]|$)/.test(label) || label.includes("russian") || label.includes("русск");
}

function shortVoiceId(id: string): string {
  return id.replace(/^ru[-_]?ru[-_]?x?[-_]?/i, "").replace(/[-_]?local$/i, "") || id;
}

export interface SpeakCallbacks {
  cancelled?: () => boolean;
  onStart?: () => void;
  onDone?: () => void;
  onError?: () => void;
}

export async function stopSpeaking(): Promise<void> {
  try {
    await Speech.stop();
  } catch {
    /* speech unavailable */
  }
}

// Lists the Russian voices actually exposed by the device TTS engine. Voice
// IDs and their order differ between phones/engines, so the app never assumes
// fixed IDs or positions: metadata hints are used only for a friendly label,
// and every actual voice is selectable explicitly.
export async function listRussianVoices(): Promise<VoiceOption[]> {
  try {
    const voices = await Speech.getAvailableVoicesAsync();
    return voices
      .filter((voice) => isRussian(voice))
      .map((voice) => {
        const id = voice.identifier || voice.name || "";
        const raw = `${voice.name ?? ""} ${id}`.trim();
        const gender = detectGender(raw);
        const shortId = shortVoiceId(id);
        const base = voice.name || shortId;
        const label =
          gender === "female"
            ? `Женский · ${shortId}`
            : gender === "male"
              ? `Мужской · ${shortId}`
              : `${base} · ${shortId}`;
        return {
          id,
          label,
          name: voice.name,
          language: voice.language,
          gender,
        };
      })
      .filter((voice) => voice.id);
  } catch {
    return [];
  }
}

// Speak a final assistant answer with the chosen system voice. No artificial
// pitch/rate substitution: whatever TTS engine has installed is what speaks.
export async function speakAnswer(text: string, settings: VoiceSettings, callbacks: SpeakCallbacks = {}): Promise<void> {
  const cleaned = cleanSpeechText(text);
  if (!settings.enabled || !cleaned) {
    callbacks.onDone?.();
    return;
  }
  try {
    await Speech.stop();
    const voices = await Speech.getAvailableVoicesAsync();
    if (callbacks.cancelled?.()) return;
    const ruVoices = voices.filter((voice) => isRussian(voice));
    let selected: (typeof ruVoices)[number] | undefined;
    if (settings.voiceId) {
      selected = voices.find((voice) => (voice.identifier || voice.name) === settings.voiceId);
    }
    if (!selected && settings.name !== "system") {
      const hints = settings.name === "female" ? FEMALE_HINTS : MALE_HINTS;
      selected = ruVoices.find((voice) => {
        const label = `${voice.identifier ?? ""} ${voice.name ?? ""}`.toLowerCase();
        if (settings.name === "male" && label.includes("female")) return false;
        return hasHint(label, hints);
      });
    }
    if (!selected && ruVoices.length > 0) selected = ruVoices[0];
    Speech.speak(cleaned, {
      language: "ru-RU",
      ...(selected ? { voice: selected.identifier || selected.name } : {}),
      pitch: 1.0,
      rate: 1.0,
      onStart: callbacks.onStart,
      onDone: callbacks.onDone,
      onStopped: callbacks.onDone,
      onError: callbacks.onError,
    });
  } catch {
    callbacks.onError?.();
  }
}
