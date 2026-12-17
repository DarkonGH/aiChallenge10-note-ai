import { useState } from "react";
import { ActivityIndicator, KeyboardAvoidingView, Pressable, ScrollView, Text, TextInput, View } from "react-native";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import type { NoteAiClient } from "@noteai/client-ts";
import { colors, styles } from "./styles";
import { describe, describeError } from "./format";

interface Props {
  client: NoteAiClient;
  onAuth: (token: string) => void;
  notice?: string | null;
}

export function AuthView({ client, onAuth, notice }: Props) {
  const insets = useSafeAreaInsets();
  const [mode, setMode] = useState<"login" | "register">("login");
  const [handle, setHandle] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit() {
    const h = handle.trim().toLowerCase();
    if (!h || !password) {
      setError("Введи логин и пароль");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const result =
        mode === "login"
          ? await client.login(h, password)
          : await client.register(h, password, code.trim() || undefined);
      onAuth(result.token);
    } catch (e) {
      setError(describeError(describe(e)));
    } finally {
      setBusy(false);
    }
  }

  return (
    <KeyboardAvoidingView style={styles.flex} behavior="padding">
    <ScrollView
      style={styles.flex}
      contentContainerStyle={[styles.authWrap, { paddingTop: insets.top + 24, paddingBottom: insets.bottom + 24 }]}
      keyboardShouldPersistTaps="handled"
    >
      <View style={styles.authCard}>
        <View style={styles.authBrand}>
          <Text style={styles.authTitle}>📝 Note AI</Text>
          <Text style={styles.authSubtitle}>заметки, планы и ассистент</Text>
        </View>

        <View style={styles.modeRow}>
          <Pressable
            style={[styles.modeBtn, mode === "login" && styles.modeBtnActive]}
            onPress={() => {
              setMode("login");
              setError(null);
            }}
          >
            <Text style={[styles.modeText, mode === "login" && styles.modeTextActive]}>Вход</Text>
          </Pressable>
          <Pressable
            style={[styles.modeBtn, mode === "register" && styles.modeBtnActive]}
            onPress={() => {
              setMode("register");
              setError(null);
            }}
          >
            <Text style={[styles.modeText, mode === "register" && styles.modeTextActive]}>Регистрация</Text>
          </Pressable>
        </View>

        <Text style={styles.fieldLabel}>Логин</Text>
        <TextInput
          style={styles.input}
          autoCapitalize="none"
          autoCorrect={false}
          placeholder="например, lena"
          placeholderTextColor={colors.faint}
          value={handle}
          onChangeText={setHandle}
        />

        <Text style={styles.fieldLabel}>Пароль</Text>
        <View style={styles.passwordRow}>
          <TextInput
            style={[styles.input, styles.searchInput]}
            secureTextEntry={!showPassword}
            autoCapitalize="none"
            autoCorrect={false}
            placeholder="минимум 6 символов"
            placeholderTextColor={colors.faint}
            value={password}
            onChangeText={setPassword}
            onSubmitEditing={() => void submit()}
          />
          <Pressable style={styles.ghost} onPress={() => setShowPassword((v) => !v)}>
            <Text style={styles.ghostText}>{showPassword ? "Скрыть" : "Показать"}</Text>
          </Pressable>
        </View>

        {mode === "register" && (
          <>
            <Text style={styles.fieldLabel}>Код приглашения</Text>
            <TextInput
              style={styles.input}
              autoCapitalize="none"
              autoCorrect={false}
              placeholder="если сервер просит код"
              placeholderTextColor={colors.faint}
              value={code}
              onChangeText={setCode}
            />
          </>
        )}

        {notice && !error && (
          <View style={[styles.banner, styles.bannerInfo]}>
            <Text style={styles.bannerInfoText}>{notice}</Text>
          </View>
        )}
        {error && (
          <View style={styles.banner}>
            <Text style={styles.bannerText}>{error}</Text>
          </View>
        )}

        <Pressable
          style={[styles.primary, (!handle.trim() || !password) && styles.disabled]}
          onPress={() => void submit()}
          disabled={busy || !handle.trim() || !password}
        >
          {busy ? (
            <ActivityIndicator color="#08101c" />
          ) : (
            <Text style={styles.primaryText}>{mode === "login" ? "Войти" : "Создать аккаунт"}</Text>
          )}
        </Pressable>
      </View>
    </ScrollView>
    </KeyboardAvoidingView>
  );
}
