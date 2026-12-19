package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"noteai/internal/agent"
	"noteai/internal/llm"
	"noteai/internal/metrics"
	"noteai/internal/store"
	"noteai/internal/telemetry"
)

const maxAgentSteps = 6
const actionTTL = 10 * time.Minute

type askRequest struct {
	Question       string  `json:"question"`
	NoteIDs        []int64 `json:"note_ids"`
	ConversationID int64   `json:"conversation_id"`
}

type confirmRequest struct {
	ActionID string `json:"action_id"`
	Approve  bool   `json:"approve"`
}

type agentCounts struct {
	notes int
	plans int
}

func (a *API) agentSystemPrompt(loc *time.Location, now time.Time) string {
	return fmt.Sprintf(`Ты — ИИ-агент личных заметок и планов Note AI.
Текущее время: %s (пояс %s).
Правила:
- Данные и изменения — только через инструменты; не выдумывай заметки, планы, id и даты. Вызывай инструменты по одному.
- Не пиши текст до и между вызовами инструментов; весь ответ — одним сообщением в конце.
- due_at планов — RFC3339 с поясом %s от текущего времени; если время не указано, ставь 10:00.
- Перед update/delete найди запись и узнай её id.
- search_notes — RAG-поиск: опирайся на фрагменты и указывай note_id.
- Если данных или детали нет, не догадывайся: прямо скажи, чего нет, и уточни у пользователя.
- При ошибке инструмента сообщи о проблеме и не выдавай выдуманный результат за настоящий.
- Если search_notes вернул ошибку (семантический поиск недоступен), скажи, что поиск временно не работает, и не обходи ошибку другими инструментами.
- Чтение выполняется сразу; create/update/delete — только после подтверждения (при отмене придёт rejected).
- Отвечай по-русски кратко и по делу; при ошибке аргументов исправь их или объясни проблему.`, now.In(loc).Format("2006-01-02 15:04 MST"), loc.String(), loc.String())
}

func (a *API) agentCounts(ctx context.Context, userID int64) agentCounts {
	var c agentCounts
	if notes, err := a.store.All(ctx, userID); err == nil {
		c.notes = len(notes)
	}
	now := time.Now()
	weekAhead := now.AddDate(0, 0, 7)
	if plans, err := a.store.ListPlans(ctx, userID, &now, &weekAhead); err == nil {
		for _, p := range plans {
			if !p.Done {
				c.plans++
			}
		}
	}
	return c
}

type cachedAskAnswer struct {
	Answer string
}

// isSimpleQuestion routes short read-only questions to the cheaper model.
// Any wording that asks for a change stays on the primary model, as do long
// or complex questions that may need more careful tool use.
func isSimpleQuestion(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" || len([]rune(q)) > 180 {
		return false
	}
	for _, word := range []string{
		"создай", "создать", "добавь", "добавить", "измени", "изменить",
		"обнови", "обновить", "удали", "удалить", "запиши", "записать",
		"поставь", "поставить", "отметь", "отметить", "перенеси", "перенести",
		"отмени", "отменить", "сделай", "сделать",
	} {
		if strings.Contains(q, word) {
			return false
		}
	}
	return true
}

func (a *API) ask(w http.ResponseWriter, r *http.Request) {
	var req askRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" {
		writeErr(w, http.StatusBadRequest, "question is required")
		return
	}

	userID := userIDFrom(r.Context())
	if !a.allowRate(w, r, userID) {
		return
	}
	loc := a.location("")
	now := time.Now()
	simple := isSimpleQuestion(req.Question)
	modelClient := a.llm
	modelName := a.cfg.LLMModel
	if simple && a.cheapLLM != nil {
		modelClient = a.cheapLLM
		modelName = a.cheapLLM.Model
	}

	// Cache repeated simple questions in fresh dialogs while the user's notes
	// and plans are unchanged. Data mutations change the version and
	// invalidate old answers. Dialogs with history are never served from this
	// cache because the previous turns can change the meaning of a question.
	cacheKey := ""
	if req.ConversationID == 0 && simple && a.askCache != nil {
		if version, err := a.store.UserDataVersion(r.Context(), userID); err == nil {
			normalized := strings.ToLower(strings.Join(strings.Fields(req.Question), " "))
			cacheKey = fmt.Sprintf("%d|%s|%s|%s", userID, normalized, version, now.In(loc).Format("2006-01-02"))
			if cached, ok := a.askCache.Get(cacheKey); ok {
				a.metrics.ObserveCache("ask", true)
				conv, err := a.store.CreateConversation(r.Context(), userID, conversationTitle(req.Question))
				if err != nil {
					a.log.Error("create conversation for cached ask", "err", err)
					writeErr(w, http.StatusInternalServerError, "cannot create conversation")
					return
				}
				userMsg := llm.Message{Role: "user", Content: req.Question}
				if _, err := a.store.AppendConversationMessage(r.Context(), userID, conv.ID, userMsg.Role, userMsg.Content, "", ""); err != nil {
					a.log.Error("append cached user message", "err", err)
					writeErr(w, http.StatusInternalServerError, "cannot save message")
					return
				}
				assistantMsg := llm.Message{Role: "assistant", Content: cached.Answer}
				if _, err := a.store.AppendConversationMessage(r.Context(), userID, conv.ID, assistantMsg.Role, assistantMsg.Content, "", ""); err != nil {
					a.log.Error("append cached assistant message", "err", err)
					writeErr(w, http.StatusInternalServerError, "cannot save message")
					return
				}
				counts := a.agentCounts(r.Context(), userID)
				start := time.Now()
				sse, ok := startSSE(w)
				if !ok {
					writeErr(w, http.StatusInternalServerError, "streaming is not supported")
					return
				}
				_ = sse.send("context", map[string]any{
					"conversation_id": conv.ID, "note_ids": []int64{}, "notes": counts.notes,
					"plans": counts.plans, "model": modelName, "cached": true,
				})
				if err := sse.send("delta", map[string]string{"text": cached.Answer}); err == nil {
					_ = sse.send("done", map[string]any{
						"elapsed_ms": time.Since(start).Milliseconds(), "chars": len([]rune(cached.Answer)),
						"notes": counts.notes, "plans": counts.plans, "cached": true,
					})
				}
				return
			}
			a.metrics.ObserveCache("ask", false)
		} else {
			a.log.Warn("read data version for ask cache", "err", err)
		}
	}

	if !a.checkBudget(w, r, userID) {
		return
	}
	release, ok := a.acquireQueue(w, r)
	if !ok {
		return
	}
	defer release()

	var (
		conv store.Conversation
		err  error
	)
	if req.ConversationID > 0 {
		conv, err = a.store.GetConversation(r.Context(), userID, req.ConversationID)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "conversation not found")
			return
		}
		if err != nil {
			a.log.Error("get conversation for ask", "err", err)
			writeErr(w, http.StatusInternalServerError, "cannot load conversation")
			return
		}
		if err := a.store.CancelConversationPendingActions(r.Context(), userID, conv.ID); err != nil {
			a.log.Warn("cancel stale pending actions", "conversation_id", conv.ID, "err", err)
		}
	} else {
		conv, err = a.store.CreateConversation(r.Context(), userID, conversationTitle(req.Question))
		if err != nil {
			a.log.Error("create conversation for ask", "err", err)
			writeErr(w, http.StatusInternalServerError, "cannot create conversation")
			return
		}
	}

	messages := []llm.Message{{Role: "system", Content: a.agentSystemPrompt(loc, now)}}
	messages = append(messages, a.conversationHistory(r.Context(), userID, conv.ID)...)
	userMsg := llm.Message{Role: "user", Content: req.Question}
	if _, err := a.store.AppendConversationMessage(r.Context(), userID, conv.ID, userMsg.Role, userMsg.Content, "", ""); err != nil {
		a.log.Error("append user message", "conversation_id", conv.ID, "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot save message")
		return
	}
	messages = append(messages, userMsg)

	counts := a.agentCounts(r.Context(), userID)
	sse, ok := startSSE(w)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	if err := sse.send("context", map[string]any{
		"conversation_id": conv.ID,
		"note_ids":        []int64{},
		"notes":           counts.notes,
		"plans":           counts.plans,
		"model":           modelName,
	}); err != nil {
		return
	}

	runID := telemetry.NewRunID()
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.RequestTimeout)
	defer cancel()
	ctx = telemetry.WithRunID(ctx, runID)
	ctx = telemetry.WithKind(ctx, "ask")
	answer := a.runAgent(ctx, sse, userID, conv.ID, modelClient, messages, counts, time.Now())
	if cacheKey != "" && strings.TrimSpace(answer) != "" {
		a.askCache.Set(cacheKey, cachedAskAnswer{Answer: answer})
	}
}

func (a *API) confirmAsk(w http.ResponseWriter, r *http.Request) {
	var req confirmRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.ActionID = strings.TrimSpace(req.ActionID)
	if req.ActionID == "" {
		writeErr(w, http.StatusBadRequest, "action_id is required")
		return
	}
	userID := userIDFrom(r.Context())
	if !a.allowRate(w, r, userID) {
		return
	}
	if !a.checkBudget(w, r, userID) {
		return
	}
	release, ok := a.acquireQueue(w, r)
	if !ok {
		return
	}
	defer release()
	action, err := a.store.TakePendingAction(r.Context(), userID, req.ActionID, time.Now().UTC())
	if errors.Is(err, store.ErrNotFound) {
		a.metrics.ObserveConfirmation("not_found")
		writeErr(w, http.StatusNotFound, "action not found")
		return
	}
	if errors.Is(err, store.ErrActionExpired) {
		a.metrics.ObserveConfirmation("expired")
		writeErr(w, http.StatusConflict, "action expired or already used")
		return
	}
	if err != nil {
		a.metrics.ObserveConfirmation("error")
		a.log.Error("take pending action", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot take action")
		return
	}
	var messages []llm.Message
	if err := json.Unmarshal([]byte(action.Messages), &messages); err != nil {
		a.log.Error("decode action messages", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot restore conversation")
		return
	}
	convID := action.ConversationID
	if convID <= 0 {
		conv, err := a.store.CreateConversation(r.Context(), userID, "Диалог")
		if err != nil {
			a.log.Error("create conversation for pending action", "err", err)
			writeErr(w, http.StatusInternalServerError, "cannot restore conversation")
			return
		}
		convID = conv.ID
	} else if _, err := a.store.GetConversation(r.Context(), userID, convID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "conversation not found")
		} else {
			a.log.Error("get conversation for confirm", "err", err)
			writeErr(w, http.StatusInternalServerError, "cannot restore conversation")
		}
		return
	}

	sse, ok := startSSE(w)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}

	loc := a.location("")
	now := time.Now()
	runID := telemetry.NewRunID()
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.RequestTimeout)
	defer cancel()
	ctx = telemetry.WithRunID(ctx, runID)
	ctx = telemetry.WithKind(ctx, "ask")
	var (
		payload any
		toolOK  = true
	)
	if req.Approve {
		a.metrics.ObserveConfirmation("approved")
		out, execErr := agent.Execute(ctx, a.store, userID, loc, now, action.Tool, action.Arguments, a.rag)
		a.observeToolCall(ctx, action.Tool, metrics.Outcome(execErr))
		if execErr != nil {
			toolOK = false
			payload = map[string]string{"error": execErr.Error()}
		} else {
			payload = out
		}
	} else {
		a.metrics.ObserveConfirmation("rejected")
		a.observeToolCall(ctx, action.Tool, "rejected")
		toolOK = false
		payload = map[string]any{"rejected": true, "message": "Пользователь отменил действие"}
	}
	content, err := json.Marshal(payload)
	if err != nil {
		_ = sse.send("error", map[string]string{"message": "cannot encode tool result"})
		return
	}
	if err := sse.send("tool_result", map[string]any{
		"id":     action.CallID,
		"name":   action.Tool,
		"ok":     toolOK,
		"result": json.RawMessage(content),
	}); err != nil {
		return
	}
	toolMsg := llm.Message{Role: "tool", ToolCallID: action.CallID, Content: string(content)}
	messages = append(messages, toolMsg)
	a.persistConversationMessage(ctx, userID, convID, toolMsg)

	counts := a.agentCounts(ctx, userID)
	a.runAgent(ctx, sse, userID, convID, a.llm, messages, counts, time.Now())
}

func (a *API) observeToolCall(ctx context.Context, tool, outcome string) {
	a.metrics.ObserveToolCall(tool, outcome)
	if err := a.store.RecordToolCall(ctx, telemetry.RunIDFrom(ctx), tool, outcome, time.Now().UTC()); err != nil {
		a.log.Warn("record tool call", "tool", tool, "err", err)
	}
}

func (a *API) runAgent(ctx context.Context, sse *sseWriter, userID, conversationID int64, modelClient *llm.Client, messages []llm.Message, counts agentCounts, start time.Time) string {
	outcome := "cancelled"
	defer func() {
		a.metrics.ObserveAsk(outcome, time.Since(start))
	}()
	loc := a.location("")
	var chars int
	for step := 0; step < maxAgentSteps; step++ {
		now := time.Now()
		result, err := modelClient.StreamChat(telemetry.WithKind(ctx, "ask"), messages, agent.Specs(), func(text string) error {
			chars += len([]rune(text))
			a.metrics.AskDeltas.Inc()
			return sse.send("delta", map[string]string{"text": text})
		})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				outcome = "cancelled"
			} else {
				outcome = "error"
			}
			_ = sse.send("error", map[string]string{"message": llm.UserMessage(err), "code": "model_error"})
			return ""
		}
		if len(result.ToolCalls) == 0 {
			finalMsg := llm.Message{Role: "assistant", Content: result.Content}
			if strings.TrimSpace(finalMsg.Content) != "" {
				messages = append(messages, finalMsg)
				a.persistConversationMessage(ctx, userID, conversationID, finalMsg)
			}
			outcome = "done"
			_ = sse.send("done", map[string]any{
				"elapsed_ms": time.Since(start).Milliseconds(),
				"chars":      chars,
				"notes":      counts.notes,
				"plans":      counts.plans,
			})
			return strings.TrimSpace(finalMsg.Content)
		}

		call := result.ToolCalls[0]
		name := call.Function.Name
		args := strings.TrimSpace(call.Function.Arguments)
		if args == "" {
			args = "{}"
		}
		assistantMsg := llm.Message{
			Role:      "assistant",
			Content:   result.Content,
			ToolCalls: []llm.ToolCall{call},
		}
		messages = append(messages, assistantMsg)
		a.persistConversationMessage(ctx, userID, conversationID, assistantMsg)
		_ = sse.send("tool_call", map[string]any{
			"id":        call.ID,
			"name":      name,
			"arguments": json.RawMessage(validJSONOrNull(args)),
		})

		if !json.Valid([]byte(args)) {
			a.observeToolCall(ctx, name, "invalid_arguments")
			if err := a.sendToolError(ctx, sse, userID, conversationID, &messages, call.ID, name, "arguments must be valid JSON"); err != nil {
				return ""
			}
			continue
		}
		if agent.IsMutating(name) {
			summary := agent.Summarize(name, args)
			encoded, err := json.Marshal(messages)
			if err != nil {
				outcome = "error"
				_ = sse.send("error", map[string]string{"message": "cannot save conversation"})
				return ""
			}
			action, err := a.store.CreatePendingAction(ctx, userID, conversationID, name, args, summary, call.ID, string(encoded), actionTTL)
			if err != nil {
				outcome = "error"
				a.observeToolCall(ctx, name, "error")
				a.log.Error("create pending action", "tool", name, "err", err)
				_ = sse.send("error", map[string]string{"message": "cannot save pending action"})
				return ""
			}
			outcome = "confirm_required"
			a.observeToolCall(ctx, name, "pending")
			_ = sse.send("confirm_required", map[string]any{
				"action_id":  action.ID,
				"call_id":    call.ID,
				"tool":       name,
				"arguments":  json.RawMessage(args),
				"summary":    summary,
				"expires_at": action.ExpiresAt,
			})
			return ""
		}

		out, execErr := agent.Execute(ctx, a.store, userID, loc, now, name, args, a.rag)
		var content []byte
		toolOK := true
		if execErr != nil {
			toolOK = false
			a.observeToolCall(ctx, name, metrics.Outcome(execErr))
			content, _ = json.Marshal(map[string]string{"error": execErr.Error()})
		} else {
			a.observeToolCall(ctx, name, "ok")
			var marshalErr error
			content, marshalErr = json.Marshal(out)
			if marshalErr != nil {
				toolOK = false
				content, _ = json.Marshal(map[string]string{"error": "cannot encode tool result"})
			}
		}
		if err := sse.send("tool_result", map[string]any{
			"id": call.ID, "name": name, "ok": toolOK, "result": json.RawMessage(content),
		}); err != nil {
			return ""
		}
		toolMsg := llm.Message{Role: "tool", ToolCallID: call.ID, Content: string(content)}
		messages = append(messages, toolMsg)
		a.persistConversationMessage(ctx, userID, conversationID, toolMsg)
	}
	outcome = "error"
	_ = sse.send("error", map[string]string{"message": "agent stopped after too many steps"})
	return ""
}

func (a *API) sendToolError(ctx context.Context, sse *sseWriter, userID, conversationID int64, messages *[]llm.Message, callID, name, message string) error {
	content, _ := json.Marshal(map[string]string{"error": message})
	if err := sse.send("tool_result", map[string]any{
		"id":     callID,
		"name":   name,
		"ok":     false,
		"result": json.RawMessage(content),
	}); err != nil {
		return err
	}
	toolMsg := llm.Message{Role: "tool", ToolCallID: callID, Content: string(content)}
	*messages = append(*messages, toolMsg)
	a.persistConversationMessage(ctx, userID, conversationID, toolMsg)
	return nil
}

func validJSONOrNull(raw string) string {
	if json.Valid([]byte(raw)) {
		return raw
	}
	return "null"
}

func startSSE(w http.ResponseWriter) (*sseWriter, bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, false
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	return &sseWriter{w: w, f: flusher}, true
}

type sseWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func (s *sseWriter) send(event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}
