package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/store"
)

type createConversationRequest struct {
	Title string `json:"title"`
}

type conversationMessageView struct {
	ID        int64     `json:"id"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

func (a *API) createConversation(w http.ResponseWriter, r *http.Request) {
	var req createConversationRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid json")
			return
		}
	}
	title := truncateRunes(strings.Join(strings.Fields(req.Title), " "), 80)
	if title == "" {
		title = "Новый диалог"
	}
	conv, err := a.store.CreateConversation(r.Context(), userIDFrom(r.Context()), title)
	if err != nil {
		a.log.Error("create conversation", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create conversation")
		return
	}
	writeJSON(w, http.StatusCreated, conv)
}

func (a *API) listConversations(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListConversations(r.Context(), userIDFrom(r.Context()), 50)
	if err != nil {
		a.log.Error("list conversations", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot list conversations")
		return
	}
	if items == nil {
		items = []store.Conversation{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": items})
}

func (a *API) getConversation(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	userID := userIDFrom(r.Context())
	conv, err := a.store.GetConversation(r.Context(), userID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return
	}
	if err != nil {
		a.log.Error("get conversation", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot get conversation")
		return
	}
	rows, err := a.store.LastConversationMessages(r.Context(), userID, id, 500)
	if err != nil {
		a.log.Error("list conversation messages", "conversation_id", id, "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot get conversation")
		return
	}
	views := make([]conversationMessageView, 0, len(rows))
	for _, row := range rows {
		if row.Role == "user" || (row.Role == "assistant" && row.ToolCalls == "" && strings.TrimSpace(row.Content) != "") {
			views = append(views, conversationMessageView{
				ID:        row.ID,
				Role:      row.Role,
				Content:   row.Content,
				CreatedAt: row.CreatedAt,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation": conv,
		"messages":     views,
	})
}

func (a *API) deleteConversation(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	err = a.store.DeleteConversation(r.Context(), userIDFrom(r.Context()), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return
	}
	if err != nil {
		a.log.Error("delete conversation", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot delete conversation")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) conversationHistory(ctx context.Context, userID, conversationID int64) []llm.Message {
	limit := a.cfg.HistoryMessages
	if limit <= 0 {
		limit = 20
	}
	maxChars := a.cfg.HistoryChars
	if maxChars <= 0 {
		maxChars = 12000
	}
	rows, err := a.store.LastConversationMessages(ctx, userID, conversationID, limit)
	if err != nil {
		a.log.Warn("load conversation history", "conversation_id", conversationID, "err", err)
		return nil
	}
	msgs := make([]llm.Message, 0, len(rows))
	for _, row := range rows {
		msg := llm.Message{Role: row.Role, Content: row.Content, ToolCallID: row.ToolCallID}
		if row.ToolCalls != "" {
			_ = json.Unmarshal([]byte(row.ToolCalls), &msg.ToolCalls)
		}
		msgs = append(msgs, msg)
	}
	msgs = dropOrphanTools(msgs)
	for len(msgs) > 0 && historyChars(msgs) > maxChars {
		msgs = dropOrphanTools(msgs[1:])
	}
	return msgs
}

func dropOrphanTools(msgs []llm.Message) []llm.Message {
	for len(msgs) > 0 && msgs[0].Role == "tool" {
		msgs = msgs[1:]
	}
	return msgs
}

func historyChars(msgs []llm.Message) int {
	total := 0
	for _, msg := range msgs {
		total += len([]rune(msg.Content))
		for _, call := range msg.ToolCalls {
			total += len([]rune(call.Function.Name)) + len([]rune(call.Function.Arguments))
		}
	}
	return total
}

func (a *API) persistConversationMessage(ctx context.Context, userID, conversationID int64, msg llm.Message) {
	if conversationID <= 0 {
		return
	}
	toolCalls := ""
	if len(msg.ToolCalls) > 0 {
		encoded, err := json.Marshal(msg.ToolCalls)
		if err != nil {
			a.log.Error("encode tool calls", "err", err)
			return
		}
		toolCalls = string(encoded)
	}
	if _, err := a.store.AppendConversationMessage(context.WithoutCancel(ctx), userID, conversationID,
		msg.Role, msg.Content, toolCalls, msg.ToolCallID); err != nil {
		a.log.Error("persist conversation message", "conversation_id", conversationID, "role", msg.Role, "err", err)
	}
}

func conversationTitle(question string) string {
	title := strings.Join(strings.Fields(question), " ")
	title = truncateRunes(title, 80)
	if title == "" {
		return "Новый диалог"
	}
	return title
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit])) + "…"
}
