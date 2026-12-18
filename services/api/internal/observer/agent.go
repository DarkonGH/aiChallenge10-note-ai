package observer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/telemetry"
)

const maxAgentSteps = 6

// Agent is the monitoring observer LLM agent. Its tools call the internal
// Note AI monitoring API over HTTP.
type Agent struct {
	LLM     *llm.Client
	Monitor *MonitorClient
	Loc     *time.Location
}

func (a *Agent) systemPrompt(now time.Time) string {
	loc := a.Loc
	if loc == nil {
		loc = time.UTC
	}
	return fmt.Sprintf(`Ты — агент-наблюдатель сервиса Note AI. Ты следишь за состоянием сервиса и расходом на модели.
Текущее время: %s (часовой пояс %s).
Ты НЕ имеешь прямого доступа к базе: чтобы получить метрики, вызывай инструменты, которые сами ходят в API мониторинга.
- Для общего состояния, расхода, токенов, доли ошибок, ретраев и списка инструментов используй get_overview.
- Для самых дорогих или медленных запросов используй get_top_requests.
- Для детальных вызовов инструментов используй get_tools.
- Для системных метрик (up, CPU, память, HTTP 5xx, задержки) используй query_metrics с PromQL.
Всегда указывай период from/to в RFC3339, если он важен. Не выдумывай цифры: если инструмент вернул ошибку или данных нет, честно скажи об этом.
Отвечай по-русски кратко и по делу.`, now.In(loc).Format("2006-01-02 15:04 MST"), loc.String())
}

func toolSpec(name, description string, properties map[string]any, required ...string) llm.Tool {
	params := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		params["required"] = required
	}
	return llm.Tool{
		Type: "function",
		Function: llm.ToolFunction{
			Name:        name,
			Description: description,
			Parameters:  params,
		},
	}
}

func (a *Agent) specs() []llm.Tool {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	integer := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	return []llm.Tool{
		toolSpec("get_overview", "Сводка по запросам к моделям и инструментам за период: расход, токены, ошибки, доля ошибок, ретраи, среднее и p95 время, разбивка по моделям и инструментам.", map[string]any{
			"from": str("Начало периода RFC3339 (необязательно)"),
			"to":   str("Конец периода RFC3339 (необязательно)"),
		}),
		toolSpec("get_top_requests", "Самые дорогие или самые медленные запросы к моделям за период.", map[string]any{
			"from":  str("Начало периода RFC3339"),
			"to":    str("Конец периода RFC3339"),
			"sort":  map[string]any{"type": "string", "enum": []string{"cost", "duration"}, "description": "cost или duration"},
			"limit": integer("Сколько запросов вернуть, по умолчанию 5, максимум 20"),
		}),
		toolSpec("get_tools", "Какие инструменты ИИ-агента вызывались и сколько раз с исходом за период.", map[string]any{
			"from": str("Начало периода RFC3339"),
			"to":   str("Конец периода RFC3339"),
		}),
		toolSpec("query_metrics", "Запрос к VictoriaMetrics по PromQL для системных метрик и метрик приложения за период.", map[string]any{
			"query": str("PromQL запрос, например up{job=\"note-ai\"}"),
			"from":  str("Начало периода RFC3339"),
			"to":    str("Конец периода RFC3339"),
			"step":  str("Шаг, например 60s (необязательно)"),
		}, "query"),
	}
}

func parseOptionalTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q; use RFC3339", raw)
}

func (a *Agent) defaultWindow(rawFrom, rawTo string) (time.Time, time.Time, error) {
	now := time.Now().UTC()
	to, err := parseOptionalTime(rawTo)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	from, err := parseOptionalTime(rawFrom)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.Add(-3 * time.Hour)
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, errors.New("from must be before to")
	}
	return from, to, nil
}

func (a *Agent) executeTool(ctx context.Context, name, rawArgs string) (any, error) {
	raw := strings.TrimSpace(rawArgs)
	if raw == "" {
		raw = "{}"
	}
	switch name {
	case "get_overview":
		var in struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		from, to, err := a.defaultWindow(in.From, in.To)
		if err != nil {
			return nil, err
		}
		return a.Monitor.Overview(ctx, from, to)
	case "get_top_requests":
		var in struct {
			From  string `json:"from"`
			To    string `json:"to"`
			Sort  string `json:"sort"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		from, to, err := a.defaultWindow(in.From, in.To)
		if err != nil {
			return nil, err
		}
		if in.Limit <= 0 {
			in.Limit = 5
		}
		if in.Limit > 20 {
			in.Limit = 20
		}
		requests, err := a.Monitor.TopRequests(ctx, from, to, in.Sort, in.Limit)
		if err != nil {
			return nil, err
		}
		return map[string]any{"requests": requests}, nil
	case "get_tools":
		var in struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		from, to, err := a.defaultWindow(in.From, in.To)
		if err != nil {
			return nil, err
		}
		tools, err := a.Monitor.Tools(ctx, from, to)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tools": tools}, nil
	case "query_metrics":
		var in struct {
			Query string `json:"query"`
			From  string `json:"from"`
			To    string `json:"to"`
			Step  string `json:"step"`
		}
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if strings.TrimSpace(in.Query) == "" {
			return nil, errors.New("query is required")
		}
		from, to, err := a.defaultWindow(in.From, in.To)
		if err != nil {
			return nil, err
		}
		raw, err := a.Monitor.QueryMetrics(ctx, in.Query, from, to, in.Step)
		if err != nil {
			return nil, err
		}
		return raw, nil
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

// Run answers a user question or builds a report using the monitoring tools.
func (a *Agent) Run(ctx context.Context, userPrompt string) (string, error) {
	now := time.Now().UTC()
	messages := []llm.Message{
		{Role: "system", Content: a.systemPrompt(now)},
		{Role: "user", Content: userPrompt},
	}
	ctx = telemetry.WithKind(ctx, "observer")
	for step := 0; step < maxAgentSteps; step++ {
		result, err := a.LLM.StreamChat(ctx, messages, a.specs(), func(string) error { return nil })
		if err != nil {
			return "", err
		}
		if len(result.ToolCalls) == 0 {
			return strings.TrimSpace(result.Content), nil
		}
		messages = append(messages, llm.Message{
			Role:      "assistant",
			Content:   result.Content,
			ToolCalls: result.ToolCalls,
		})
		for _, call := range result.ToolCalls {
			name := call.Function.Name
			args := strings.TrimSpace(call.Function.Arguments)
			if args == "" {
				args = "{}"
			}
			out, err := a.executeTool(ctx, name, args)
			content := ""
			if err != nil {
				encoded, _ := json.Marshal(map[string]string{"error": err.Error()})
				content = string(encoded)
			} else {
				encoded, encErr := json.Marshal(out)
				if encErr != nil {
					encoded, _ = json.Marshal(map[string]string{"error": "cannot encode tool result"})
				}
				content = string(encoded)
			}
			messages = append(messages, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Content:    content,
			})
		}
	}
	return "", errors.New("observer agent stopped after too many steps")
}
