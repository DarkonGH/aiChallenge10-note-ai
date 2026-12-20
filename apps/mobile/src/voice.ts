import * as SecureStore from "expo-secure-store";
import * as Speech from "expo-speech";

export type VoiceName = "system" | "male" | "female";

export interface VoiceSettings {
  enabled: boolean;
  name: VoiceName;
}

const VOICE_KEY = "noteai.voice";

const DEFAULT_SETTINGS: VoiceSettings = { enabled: true, name: "system" };

export async function loadVoiceSettings(): Promise<VoiceSettings> {
  try {
    const raw = await SecureStore.getItemAsync(VOICE_KEY);
    if (!raw) return DEFAULT_SETTINGS;
    const parsed = JSON.parse(raw) as Partial<VoiceSettings>;
    const name: VoiceName = parsed.name === "male" || parsed.name === "female" ? parsed.name : "system";
    return { enabled: parsed.enabled !== false, name };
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

const FEMALE_HINTS = ["female", "жен", "ruf", "svetlana", "alena", "milena", "oksana", "irina", "katya", "yana", "polina", "elena"];
const MALE_HINTS = ["male", "муж", "rud", "dmitri", "dmitry", "pavel", "alex", "yuri", "andrey", "artem", "maxim"];

function hasHint(text: string, hints: string[]): boolean {
  return hints.some((hint) => text.includes(hint));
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

// Speak a final assistant answer. Voice selection uses an available Russian
// voice when possible; if the selected gender has no dedicated voice, pitch is
// adjusted as a graceful fallback.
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
    const ruVoices = voices.filter((voice) => (voice.language ?? "").toLowerCase().startsWith("ru"));
    let selected: (typeof ruVoices)[number] | undefined;
    if (settings.name !== "system") {
      const hints = settings.name === "female" ? FEMALE_HINTS : MALE_HINTS;
      selected = ruVoices.find((voice) => {
        const label = `${voice.identifier} ${voice.name ?? ""}`.toLowerCase();
        if (settings.name === "male" && label.includes("female")) return false;
        return hasHint(label, hints);
      });
    }
    if (!selected && ruVoices.length > 0) selected = ruVoices[0];
    const pitch = selected && settings.name !== "system"
      ? 1.0
      : settings.name === "female"
        ? 1.18
        : settings.name === "male"
          ? 0.82
          : 1.0;
    Speech.speak(cleaned, {
      language: "ru-RU",
      ...(selected ? { voice: selected.identifier } : {}),
      pitch,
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
