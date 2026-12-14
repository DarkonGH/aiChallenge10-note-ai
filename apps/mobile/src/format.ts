export function formatDate(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString("ru-RU", { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" });
}

/** RFC 3339 -> "YYYY-MM-DD HH:MM" in the device's local time. */
export function toLocalInput(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(
    date.getMinutes(),
  )}`;
}

/** "YYYY-MM-DD HH:MM" (also accepts dots, T or comma) in local time -> Date, or null. */
export function parseLocalInput(text: string): Date | null {
  const match = text
    .trim()
    .match(/^(\d{4})[-.](\d{1,2})[-.](\d{1,2})[ T,]+(\d{1,2})[:.](\d{2})$/);
  if (!match) return null;
  const [, y, m, d, hh, mm] = match.map(Number);
  if (m < 1 || m > 12 || d < 1 || d > 31 || hh > 23 || mm > 59) return null;
  const date = new Date(y, m - 1, d, hh, mm);
  if (Number.isNaN(date.getTime())) return null;
  if (date.getMonth() !== m - 1 || date.getDate() !== d) return null;
  return date;
}

export function dayKey(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

export function dayLabel(key: string): string {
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

export function formatTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleTimeString("ru-RU", { hour: "2-digit", minute: "2-digit" });
}

export function describeError(message: string): string {
  if (/already taken/i.test(message)) return "Такой логин уже занят";
  if (/invalid handle or password/i.test(message)) return "Неверный логин или пароль";
  if (/invalid registration code/i.test(message)) return "Неверный код приглашения";
  if (/registration is closed/i.test(message)) return "Регистрация закрыта";
  return message;
}

export function describe(value: unknown): string {
  return value instanceof Error ? value.message : String(value);
}

export function isAbort(value: unknown): boolean {
  return value instanceof Error && value.name === "AbortError";
}
