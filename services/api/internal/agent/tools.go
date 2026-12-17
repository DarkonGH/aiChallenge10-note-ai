// Package agent defines the tools the AI agent may call over the user's
// notes and plans. Read-only tools execute immediately; mutating tools are
// marked so the HTTP layer can ask the user for confirmation first.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/store"
)

// Tool names.
const (
	SearchNotes = "search_notes"
	GetNote     = "get_note"
	ListPlans   = "list_plans"
	Count       = "count"
	CreateNote  = "create_note"
	UpdateNote  = "update_note"
	DeleteNote  = "delete_note"
	CreatePlan  = "create_plan"
	UpdatePlan  = "update_plan"
	DeletePlan  = "delete_plan"
)

var mutating = map[string]bool{
	CreateNote: true,
	UpdateNote: true,
	DeleteNote: true,
	CreatePlan: true,
	UpdatePlan: true,
	DeletePlan: true,
}

// IsMutating reports whether the tool changes user data and therefore needs
// explicit confirmation before execution.
func IsMutating(name string) bool { return mutating[name] }

func obj(properties map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func prop(typ, description string) map[string]any {
	return map[string]any{"type": typ, "description": description}
}

func enumProp(values []string, description string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": description}
}

func tool(name, description string, parameters map[string]any) llm.Tool {
	return llm.Tool{
		Type: "function",
		Function: llm.ToolFunction{
			Name:        name,
			Description: description,
			Parameters:  parameters,
		},
	}
}

// Specs returns the OpenAI function schemas for all agent tools.
func Specs() []llm.Tool {
	return []llm.Tool{
		tool(SearchNotes, "RAG-поиск по заметкам пользователя: семантические фрагменты по смыслу запроса плюс фильтр по тегу. Возвращает сниппеты с note_id, score и chunk_index.", obj(map[string]any{
			"query": prop("string", "Поисковый запрос по смыслу"),
			"tag":   prop("string", "Тег для фильтра, например поездка (необязательно)"),
			"limit": prop("integer", "Сколько фрагментов вернуть, по умолчанию 5, максимум 20"),
		}, "query")),
		tool(GetNote, "Получить одну заметку пользователя по id.", obj(map[string]any{
			"id": prop("integer", "id заметки"),
		}, "id")),
		tool(ListPlans, "Список планов пользователя. Время from/to — RFC3339. status: all (по умолчанию), upcoming (не выполненные с due_at >= сейчас) или done.", obj(map[string]any{
			"from":   prop("string", "Начало окна due_at (RFC3339), включительно"),
			"to":     prop("string", "Конец окна due_at (RFC3339), не включительно"),
			"status": enumProp([]string{"all", "upcoming", "done"}, "Фильтр по статусу"),
		})),
		tool(Count, "Посчитать количество заметок или планов с фильтрами.", obj(map[string]any{
			"entity": enumProp([]string{"notes", "plans"}, "Что считать"),
			"query":  prop("string", "Для заметок: подстрока в заголовке/тексте/тегах"),
			"tag":    prop("string", "Для заметок: тег"),
			"from":   prop("string", "Для планов: начало окна due_at (RFC3339)"),
			"to":     prop("string", "Для планов: конец окна due_at (RFC3339)"),
			"status": enumProp([]string{"all", "upcoming", "done"}, "Для планов: статус"),
		}, "entity")),
		tool(CreateNote, "Создать новую заметку пользователя.", obj(map[string]any{
			"title": prop("string", "Заголовок"),
			"body":  prop("string", "Текст заметки"),
			"tags":  prop("string", "Теги через запятую"),
		}, "title")),
		tool(UpdateNote, "Изменить существующую заметку пользователя. Передавай только изменяемые поля.", obj(map[string]any{
			"id":    prop("integer", "id заметки"),
			"title": prop("string", "Новый заголовок"),
			"body":  prop("string", "Новый текст"),
			"tags":  prop("string", "Новые теги через запятую"),
		}, "id")),
		tool(DeleteNote, "Удалить заметку пользователя.", obj(map[string]any{
			"id": prop("integer", "id заметки"),
		}, "id")),
		tool(CreatePlan, "Создать план пользователя с датой и временем в RFC3339.", obj(map[string]any{
			"title":  prop("string", "Название плана"),
			"due_at": prop("string", "Дата и время в RFC3339 с часовым поясом"),
		}, "title", "due_at")),
		tool(UpdatePlan, "Изменить план пользователя. Передавай только изменяемые поля.", obj(map[string]any{
			"id":     prop("integer", "id плана"),
			"title":  prop("string", "Новое название"),
			"due_at": prop("string", "Новая дата и время в RFC3339"),
			"done":   prop("boolean", "Отметить выполненным или вернуть в работу"),
		}, "id")),
		tool(DeletePlan, "Удалить план пользователя.", obj(map[string]any{
			"id": prop("integer", "id плана"),
		}, "id")),
	}
}

// Summarize renders a short Russian description of a mutating call for the
// confirmation card.
func Summarize(name, rawArgs string) string {
	var args map[string]any
	_ = json.Unmarshal([]byte(rawArgs), &args)
	get := func(key string) string {
		v, ok := args[key]
		if !ok || v == nil {
			return ""
		}
		if f, ok := v.(float64); ok && f == float64(int64(f)) {
			return fmt.Sprintf("%d", int64(f))
		}
		return strings.TrimSpace(fmt.Sprint(v))
	}
	switch name {
	case CreateNote:
		return fmt.Sprintf("Создать заметку «%s»", get("title"))
	case UpdateNote:
		return fmt.Sprintf("Изменить заметку #%s", get("id"))
	case DeleteNote:
		return fmt.Sprintf("Удалить заметку #%s", get("id"))
	case CreatePlan:
		return fmt.Sprintf("Создать план «%s» на %s", get("title"), get("due_at"))
	case UpdatePlan:
		return fmt.Sprintf("Изменить план #%s", get("id"))
	case DeletePlan:
		return fmt.Sprintf("Удалить план #%s", get("id"))
	default:
		return "Выполнить действие " + name
	}
}

// Execute parses the tool arguments, runs the tool against the store and
// returns a JSON-serialisable result. When a Searcher is given, search_notes
// performs semantic RAG retrieval over embedded note fragments.
func Execute(ctx context.Context, st *store.Store, userID int64, loc *time.Location, now time.Time, name, rawArgs string, searchers ...Searcher) (any, error) {
	if loc == nil {
		loc = time.UTC
	}
	raw := strings.TrimSpace(rawArgs)
	if raw == "" {
		raw = "{}"
	}
	decode := func(dst any) error {
		if err := json.Unmarshal([]byte(raw), dst); err != nil {
			return fmt.Errorf("invalid arguments: %v", err)
		}
		return nil
	}

	switch name {
	case SearchNotes:
		var in struct {
			Query string `json:"query"`
			Tag   string `json:"tag"`
			Limit int    `json:"limit"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if in.Limit <= 0 {
			in.Limit = 5
		}
		if in.Limit > 20 {
			in.Limit = 20
		}
		if len(searchers) > 0 && searchers[0] != nil {
			matches, err := searchers[0].SearchNotes(ctx, userID, in.Query, in.Tag, in.Limit)
			if err != nil {
				return nil, fmt.Errorf("semantic search failed: %w", err)
			}
			if matches == nil {
				matches = []NoteMatch{}
			}
			return map[string]any{"notes": matches, "count": len(matches)}, nil
		}
		notes, err := st.All(ctx, userID)
		if err != nil {
			return nil, err
		}
		out := filterNotes(notes, in.Query, in.Tag)
		if len(out) > in.Limit {
			out = out[:in.Limit]
		}
		if out == nil {
			out = []store.Note{}
		}
		return map[string]any{"notes": out, "count": len(out)}, nil

	case GetNote:
		var in struct {
			ID int64 `json:"id"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("id must be positive")
		}
		note, err := st.Get(ctx, userID, in.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("note #%d not found", in.ID)
		}
		return note, err

	case ListPlans:
		var in struct {
			From   string `json:"from"`
			To     string `json:"to"`
			Status string `json:"status"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		plans, err := listPlans(ctx, st, userID, loc, now, in.From, in.To, in.Status)
		if err != nil {
			return nil, err
		}
		if plans == nil {
			plans = []store.Plan{}
		}
		return map[string]any{"plans": plans, "count": len(plans)}, nil

	case Count:
		var in struct {
			Entity string `json:"entity"`
			Query  string `json:"query"`
			Tag    string `json:"tag"`
			From   string `json:"from"`
			To     string `json:"to"`
			Status string `json:"status"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		switch in.Entity {
		case "notes":
			notes, err := st.All(ctx, userID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"count": len(filterNotes(notes, in.Query, in.Tag))}, nil
		case "plans":
			plans, err := listPlans(ctx, st, userID, loc, now, in.From, in.To, in.Status)
			if err != nil {
				return nil, err
			}
			return map[string]any{"count": len(plans)}, nil
		default:
			return nil, errors.New("entity must be notes or plans")
		}

	case CreateNote:
		var in struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			Tags  string `json:"tags"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		title := strings.TrimSpace(in.Title)
		body := strings.TrimSpace(in.Body)
		tags := strings.TrimSpace(in.Tags)
		if title == "" && body == "" {
			return nil, errors.New("title or body is required")
		}
		return st.Create(ctx, userID, title, body, tags)

	case UpdateNote:
		var in struct {
			ID    int64   `json:"id"`
			Title *string `json:"title"`
			Body  *string `json:"body"`
			Tags  *string `json:"tags"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("id must be positive")
		}
		if in.Title == nil && in.Body == nil && in.Tags == nil {
			return nil, errors.New("nothing to update")
		}
		note, err := st.Update(ctx, userID, in.ID, in.Title, in.Body, in.Tags)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("note #%d not found", in.ID)
		}
		return note, err

	case DeleteNote:
		var in struct {
			ID int64 `json:"id"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("id must be positive")
		}
		if err := st.Delete(ctx, userID, in.ID); errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("note #%d not found", in.ID)
		} else if err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": in.ID}, nil

	case CreatePlan:
		var in struct {
			Title string `json:"title"`
			DueAt string `json:"due_at"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		title := strings.TrimSpace(in.Title)
		if title == "" {
			return nil, errors.New("title is required")
		}
		due, err := parseWhen(in.DueAt, loc)
		if err != nil {
			return nil, fmt.Errorf("due_at: %v", err)
		}
		return st.CreatePlan(ctx, userID, title, due)

	case UpdatePlan:
		var in struct {
			ID    int64   `json:"id"`
			Title *string `json:"title"`
			DueAt *string `json:"due_at"`
			Done  *bool   `json:"done"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("id must be positive")
		}
		if in.Title == nil && in.DueAt == nil && in.Done == nil {
			return nil, errors.New("nothing to update")
		}
		if in.Title != nil {
			trimmed := strings.TrimSpace(*in.Title)
			if trimmed == "" {
				return nil, errors.New("title cannot be empty")
			}
			in.Title = &trimmed
		}
		var due *time.Time
		if in.DueAt != nil {
			t, err := parseWhen(*in.DueAt, loc)
			if err != nil {
				return nil, fmt.Errorf("due_at: %v", err)
			}
			due = &t
		}
		plan, err := st.UpdatePlan(ctx, userID, in.ID, in.Title, due, in.Done)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("plan #%d not found", in.ID)
		}
		return plan, err

	case DeletePlan:
		var in struct {
			ID int64 `json:"id"`
		}
		if err := decode(&in); err != nil {
			return nil, err
		}
		if in.ID <= 0 {
			return nil, errors.New("id must be positive")
		}
		if err := st.DeletePlan(ctx, userID, in.ID); errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("plan #%d not found", in.ID)
		} else if err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "id": in.ID}, nil

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func listPlans(ctx context.Context, st *store.Store, userID int64, loc *time.Location, now time.Time, fromRaw, toRaw, status string) ([]store.Plan, error) {
	var from, to *time.Time
	if strings.TrimSpace(fromRaw) != "" {
		t, err := parseWhen(fromRaw, loc)
		if err != nil {
			return nil, fmt.Errorf("from: %v", err)
		}
		from = &t
	}
	if strings.TrimSpace(toRaw) != "" {
		t, err := parseWhen(toRaw, loc)
		if err != nil {
			return nil, fmt.Errorf("to: %v", err)
		}
		to = &t
	}
	plans, err := st.ListPlans(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		status = "all"
	}
	out := make([]store.Plan, 0, len(plans))
	for _, p := range plans {
		switch status {
		case "all":
			out = append(out, p)
		case "upcoming":
			if !p.Done && !p.DueAt.Before(now) {
				out = append(out, p)
			}
		case "done":
			if p.Done {
				out = append(out, p)
			}
		default:
			return nil, errors.New("status must be all, upcoming or done")
		}
	}
	return out, nil
}

func filterNotes(notes []store.Note, query, tag string) []store.Note {
	q := strings.ToLower(strings.TrimSpace(query))
	t := strings.ToLower(strings.TrimSpace(tag))
	out := make([]store.Note, 0, len(notes))
	for _, n := range notes {
		if q != "" {
			haystack := strings.ToLower(n.Title + "\n" + n.Body + "\n" + n.Tags)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		if t != "" && !hasTag(n.Tags, t) {
			continue
		}
		out = append(out, n)
	}
	return out
}

func hasTag(raw, want string) bool {
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' }) {
		if strings.EqualFold(strings.TrimSpace(part), want) {
			return true
		}
	}
	return false
}

func parseWhen(raw string, loc *time.Location) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, errors.New("empty date")
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse %q; use RFC3339", raw)
}
