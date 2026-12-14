import { useState } from "react";
import { NoteAiClient } from "@noteai/client-ts";

interface Props {
  onAuth: (token: string) => void;
  onToken: (token: string) => void;
  notice?: string | null;
}

export function AuthScreen(props: Props) {
  const [mode, setMode] = useState<"login" | "register">("login");
  const [handle, setHandle] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [showToken, setShowToken] = useState(false);
  const [manualToken, setManualToken] = useState("");

  async function submit() {
    const h = handle.trim().toLowerCase();
    if (!h || !password) {
      setError("Введи логин и пароль");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const client = new NoteAiClient({ baseUrl: import.meta.env.VITE_API_BASE ?? "" });
      const result =
        mode === "login"
          ? await client.login(h, password)
          : await client.register(h, password, code.trim() || undefined);
      props.onAuth(result.token);
    } catch (e) {
      const message = e instanceof Error ? e.message : String(e);
      setError(describeAuthError(message));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth-wrap">
      <section className="auth-card">
        <div className="brand">
          <span className="logo">📝</span>
          <div>
            <h1>Note AI</h1>
            <p>личные заметки, планы и ассистент</p>
          </div>
        </div>

        <div className="tabs">
          <button
            className={mode === "login" ? "tab active" : "tab"}
            onClick={() => {
              setMode("login");
              setError(null);
            }}
            type="button"
          >
            Вход
          </button>
          <button
            className={mode === "register" ? "tab active" : "tab"}
            onClick={() => {
              setMode("register");
              setError(null);
            }}
            type="button"
          >
            Регистрация
          </button>
        </div>

        <label className="field">
          Логин
          <input
            autoCapitalize="none"
            autoComplete="username"
            placeholder="например, lena"
            value={handle}
            onChange={(e) => setHandle(e.target.value)}
          />
        </label>
        <label className="field">
          Пароль
          <input
            type="password"
            autoComplete={mode === "login" ? "current-password" : "new-password"}
            placeholder="минимум 6 символов"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void submit();
            }}
          />
        </label>
        {mode === "register" && (
          <label className="field">
            Код приглашения
            <input
              placeholder="если сервер просит код"
              value={code}
              onChange={(e) => setCode(e.target.value)}
            />
          </label>
        )}

        {props.notice && !error && <div className="banner banner-muted">{props.notice}</div>}
        {error && <div className="banner banner-error">{error}</div>}

        <button className="primary-wide" onClick={() => void submit()} disabled={busy}>
          {busy ? "Подожди…" : mode === "login" ? "Войти" : "Создать аккаунт"}
        </button>

        <div className="auth-foot">
          {!showToken ? (
            <button className="link" onClick={() => setShowToken(true)}>
              Войти по токену
            </button>
          ) : (
            <div className="token-manual">
              <input
                type="password"
                placeholder="dev-токен сервера"
                value={manualToken}
                onChange={(e) => setManualToken(e.target.value)}
              />
              <button className="ghost" onClick={() => props.onToken(manualToken.trim())} disabled={!manualToken.trim()}>
                Войти
              </button>
            </div>
          )}
        </div>
      </section>
    </div>
  );
}

function describeAuthError(message: string): string {
  if (/already taken/i.test(message)) return "Такой логин уже занят";
  if (/invalid handle or password/i.test(message)) return "Неверный логин или пароль";
  if (/invalid registration code/i.test(message)) return "Неверный код приглашения";
  if (/registration is closed/i.test(message)) return "Регистрация закрыта";
  return message;
}
