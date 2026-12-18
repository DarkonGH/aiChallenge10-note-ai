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
	return fmt.Sprintf(`Ты — ИИ-агент в приложении Note AI. Ты помогаешь пользователю работать с его личными заметками и планами: искать, фильтровать, считать, создавать, изменять и удалять записи.
Текущее время: %s (часовой пояс %s).
Используй инструменты для получения данных и любых изменений: не выдумывай заметки, планы, id и даты. Вызывай инструменты по одному.
Не сопровождай вызов инструмента текстом и не пиши промежуточных комментариев — сначала выполни нужные инструменты, а весь ответ дай одним сообщением в конце.
Для дат и времени планов передавай due_at в формате RFC3339 с часовым поясом %s, вычисляя дату относительно текущего времени. Если пользователь не указал время, выбери разумное (например 10:00).
Перед изменением или удалением сначала найди нужную запись, чтобы знать её id.
Инструмент search_notes — это RAG-поиск по смыслу: он возвращает фрагменты заметок с note_id и score. Опирайся на найденные фрагменты и указывай id заметок, из которых взят ответ.
Если найденных фрагментов нет или в них нет нужной детали (например, номера брони или времени), не догадывайся и не выдумывай: прямо скажи, каких данных в заметках нет, и задай уточняющий вопрос пользователю.
Если инструмент вернул ошибку, сообщи пользователю о проблеме простыми словами и не выдавай выдуманный результат за настоящий.
Если search_notes вернул ошибку (семантический поиск недоступен), обязательно скажи пользователю, что поиск по заметкам сейчас не работает, и не пытайся обойти ошибку другими инструментами, чтобы выдать ответ за результат поиска.
Инструменты чтения выполняются сразу. Изменяющие инструменты (создание, изменение, удаление) сервер выполнит только после подтверждения пользователем: тебе придёт результат инструмента с пометкой rejected, если пользователь отменил действие.
После выполнения инструментов ответь пользователю по-русски кратко и по делу. Если инструмент вернул ошибку, исправь аргументы или объясни проблему.`, now.In(loc).Format("2006-01-02 15:04 MST"), loc.String(), loc.String())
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

	loc := a.location("")
	now := time.Now()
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
		"model":           a.cfg.LLMModel,
	}); err != nil {
		return
	}

	runID := telemetry.NewRunID()
	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.RequestTimeout)
	defer cancel()
	ctx = telemetry.WithRunID(ctx, runID)
	ctx = telemetry.WithKind(ctx, "ask")
	a.runAgent(ctx, sse, userID, conv.ID, messages, counts, time.Now())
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
	a.runAgent(ctx, sse, userID, convID, messages, counts, time.Now())
}

func (a *API) observeToolCall(ctx context.Context, tool, outcome string) {
	a.metrics.ObserveToolCall(tool, outcome)
	if err := a.store.RecordToolCall(ctx, telemetry.RunIDFrom(ctx), tool, outcome, time.Now().UTC()); err != nil {
		a.log.Warn("record tool call", "tool", tool, "err", err)
	}
}

func (a *API) runAgent(ctx context.Context, sse *sseWriter, userID, conversationID int64, messages []llm.Message, counts agentCounts, start time.Time) {
	outcome := "cancelled"
	defer func() {
		a.metrics.ObserveAsk(outcome, time.Since(start))
	}()
	loc := a.location("")
	var chars int
	for step := 0; step < maxAgentSteps; step++ {
		now := time.Now()
		result, err := a.llm.StreamChat(telemetry.WithKind(ctx, "ask"), messages, agent.Specs(), func(text string) error {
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
			_ = sse.send("error", map[string]string{"message": err.Error()})
			return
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
			return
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
				return
			}
			continue
		}
		if agent.IsMutating(name) {
			summary := agent.Summarize(name, args)
			encoded, err := json.Marshal(messages)
			if err != nil {
				outcome = "error"
				_ = sse.send("error", map[string]string{"message": "cannot save conversation"})
				return
			}
			action, err := a.store.CreatePendingAction(ctx, userID, conversationID, name, args, summary, call.ID, string(encoded), actionTTL)
			if err != nil {
				outcome = "error"
				a.observeToolCall(ctx, name, "error")
				a.log.Error("create pending action", "err", err)
				_ = sse.send("error", map[string]string{"message": "cannot save pending action"})
				return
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
			return
		}

		out, execErr := agent.Execute(ctx, a.store, userID, loc, now, name, args, a.rag)
		var content []byte
		toolOK := execErr == nil
		if execErr != nil {
			content, _ = json.Marshal(map[string]string{"error": execErr.Error()})
		} else {
			content, err = json.Marshal(out)
			if err != nil {
				content, _ = json.Marshal(map[string]string{"error": "cannot encode tool result"})
				toolOK = false
				execErr = err
			}
		}
		a.observeToolCall(ctx, name, metrics.Outcome(execErr))
		if err := sse.send("tool_result", map[string]any{
			"id":     call.ID,
			"name":   name,
			"ok":     toolOK,
			"result": json.RawMessage(content),
		}); err != nil {
			return
		}
		toolMsg := llm.Message{Role: "tool", ToolCallID: call.ID, Content: string(content)}
		messages = append(messages, toolMsg)
		a.persistConversationMessage(ctx, userID, conversationID, toolMsg)
	}
	outcome = "error"
	_ = sse.send("error", map[string]string{"message": "agent stopped after too many steps"})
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
