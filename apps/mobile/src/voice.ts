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

function isRussian(voice: { language?: string; identifier?: string; name?: string }): boolean {
  const lang = (voice.language ?? "").toLowerCase();
  if (lang.startsWith("ru") || lang.includes("rus")) return true;
  const label = `${voice.identifier ?? ""} ${voice.name ?? ""}`.toLowerCase();
  return /(^|[^a-z])(ru|rus)([^a-z]|$)/.test(label) || label.includes("russian") || label.includes("русск");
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

// Lists actual Russian TTS voices exposed by the device. Labels are neutral
// ("Голос 1", "Голос 2", ...) because Android voice names and ordering vary
// across phones and engines and do not reliably encode gender.
export async function listRussianVoices(): Promise<VoiceOption[]> {
  try {
    const voices = await Speech.getAvailableVoicesAsync();
    const ruVoices = voices.filter((voice) => isRussian(voice));
    return ruVoices
      .map((voice, index) => ({
        id: voice.identifier || voice.name || "",
        label: `Голос ${index + 1}`,
        name: voice.name,
        language: voice.language,
      }))
      .filter((voice) => voice.id);
  } catch {
    return [];
  }
}

// Speak a final assistant answer. An explicitly selected voice (voiceId) is
// used when still installed; otherwise the device chooses the default Russian
// voice. Pitch and rate are intentionally left at the system defaults.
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
    let selected: (typeof voices)[number] | undefined;
    if (settings.voiceId) {
      selected = voices.find((voice) => (voice.identifier || voice.name) === settings.voiceId);
    }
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
