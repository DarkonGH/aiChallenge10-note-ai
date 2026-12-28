package observer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/telemetry"
)

const maxAgentSteps = 6

// Agent is the monitoring observer LLM agent. Its tools call the internal
// Note AI monitoring API over HTTP and manage observer settings.
type Agent struct {
	LLM     *llm.Client
	Monitor *MonitorClient
	Store   *Store
	Config  Config
	Loc     *time.Location
	Log     *slog.Logger
}

func (a *Agent) systemPrompt(now time.Time) string {
	loc := a.Loc
	if loc == nil {
		loc = time.UTC
	}
	return fmt.Sprintf(`Ты — агент-наблюдатель сервиса Note AI. Ты следишь за состоянием сервиса и расходом на модели.
Текущее время: %s (часовой пояс %s).
Ты НЕ имеешь прямого доступа к базе метрик: чтобы получить метрики, вызывай инструменты, которые сами ходят в API мониторинга.
- Для общего состояния, расхода, токенов, доли ошибок, ретраев и списка инструментов используй get_overview.
- Для самых дорогих или медленных запросов используй get_top_requests.
- Для детальных вызовов инструментов используй get_tools.
- Для системных метрик (up, CPU, память, HTTP 5xx, задержки) используй query_metrics с PromQL.
- Доступность nginx проверяй через query_metrics: node_systemd_unit_state{job="node",name="nginx.service",state="active"}; для note-ai — node_systemd_unit_state{job="node",name="note-ai.service",state="active"} или up{job="note-ai"}.
- Для просмотра текущего расписания и настроек отчётов используй get_schedule.
- Для изменения расписания, интервала, адаптивного режима или включения/выключения отчётов используй set_schedule. «раз в день» — это 1440 минут, «раз в неделю» — 10080 минут. Если пользователь просит изменить расписание, обязательно вызови set_schedule и сообщи об изменении только после успешного ответа инструмента; не говори, что изменил настройки, если инструмент вернул ошибку.
- Результат query_metrics содержит series с samples, min, max, first, last, changes, min_at, max_at. Если min<max или changes>0, это обязательно упомяни с временем (например min=0 у state="active" или up означает простой); нельзя говорить «ровно/без просадок», если min!=max или changes!=0.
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
		toolSpec("get_schedule", "Текущее расписание отчётов наблюдателя: интервал, адаптивный режим, ближайший и последний отчёт, часовой пояс.", map[string]any{}),
		toolSpec("set_schedule", "Изменить расписание отчётов наблюдателя. Можно передать одно или несколько полей. Указание interval_minutes включает обычное расписание и выключает адаптивный режим; adaptive_enabled включает адаптивный режим (по умолчанию 360 минут без нагрузки и 120 минут при нагрузке).", map[string]any{
			"interval_minutes":      integer("Интервал между отчётами в минутах, от 1 до 10080"),
			"reports_enabled":       map[string]any{"type": "boolean", "description": "Включить или выключить отчёты по расписанию"},
			"adaptive_enabled":      map[string]any{"type": "boolean", "description": "Включить или выключить адаптивное расписание"},
			"idle_interval_minutes": integer("Интервал без нагрузки в минутах, от 1 до 10080"),
			"busy_interval_minutes": integer("Интервал при нагрузке в минутах, от 1 до 10080"),
		}),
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
		return summarizeMetrics(raw), nil
	case "get_schedule":
		if a.Store == nil {
			return nil, errors.New("schedule store is not configured")
		}
		settings, err := a.Store.LoadSettings(a.Config)
		if err != nil {
			return nil, err
		}
		return scheduleSnapshot(settings, a.Loc), nil
	case "set_schedule":
		if a.Store == nil {
			return nil, errors.New("schedule store is not configured")
		}
		var in struct {
			IntervalMinutes     *int  `json:"interval_minutes"`
			ReportsEnabled      *bool `json:"reports_enabled"`
			AdaptiveEnabled     *bool `json:"adaptive_enabled"`
			IdleIntervalMinutes *int  `json:"idle_interval_minutes"`
			BusyIntervalMinutes *int  `json:"busy_interval_minutes"`
		}
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %v", err)
		}
		if in.IntervalMinutes == nil && in.ReportsEnabled == nil && in.AdaptiveEnabled == nil &&
			in.IdleIntervalMinutes == nil && in.BusyIntervalMinutes == nil {
			return nil, errors.New("at least one schedule field is required")
		}
		if (in.IdleIntervalMinutes != nil || in.BusyIntervalMinutes != nil) && in.AdaptiveEnabled == nil {
			in.AdaptiveEnabled = boolPtr(true)
		}
		scheduleChanging := in.IntervalMinutes != nil || in.IdleIntervalMinutes != nil || in.BusyIntervalMinutes != nil ||
			(in.AdaptiveEnabled != nil && *in.AdaptiveEnabled)
		if scheduleChanging && in.ReportsEnabled == nil {
			in.ReportsEnabled = boolPtr(true)
		}
		settings, err := applyScheduleUpdate(ctx, a.Store, a.Config, a.Monitor, a.Loc, a.Log, time.Now().UTC(), scheduleUpdate{
			IntervalMinutes:     in.IntervalMinutes,
			ReportsEnabled:      in.ReportsEnabled,
			AdaptiveEnabled:     in.AdaptiveEnabled,
			IdleIntervalMinutes: in.IdleIntervalMinutes,
			BusyIntervalMinutes: in.BusyIntervalMinutes,
			Source:              "agent",
		})
		if err != nil {
			return nil, err
		}
		return scheduleSnapshot(settings, a.Loc), nil
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

type metricPoint struct {
	Time  string  `json:"time"`
	Value float64 `json:"value"`
}

type metricSeriesSummary struct {
	Metric  map[string]string `json:"metric,omitempty"`
	Samples int               `json:"samples"`
	Min     float64           `json:"min"`
	MinAt   string            `json:"min_at,omitempty"`
	Max     float64           `json:"max"`
	MaxAt   string            `json:"max_at,omitempty"`
	First   float64           `json:"first"`
	Last    float64           `json:"last"`
	Changes int               `json:"changes"`
	// Points are included for short series so the model can inspect details,
	// while min/max/changes make outages impossible to miss even for long ones.
	Points []metricPoint `json:"points,omitempty"`
}

type metricsSummary struct {
	ResultType string                `json:"result_type"`
	Series     []metricSeriesSummary `json:"series"`
	Note       string                `json:"note,omitempty"`
}

// summarizeMetrics turns VictoriaMetrics query_range output into a compact
// summary with explicit min/max and change timestamps. Raw JSON arrays are
// error-prone for small models: a single 0 among sixty 1s was previously
// overlooked, so the summary makes such dips explicit.
func summarizeMetrics(raw json.RawMessage) any {
	var resp struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][]any           `json:"values"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return raw
	}
	if resp.Status != "" && resp.Status != "success" {
		return map[string]any{"status": resp.Status, "error": resp.Error}
	}
	out := metricsSummary{ResultType: resp.Data.ResultType}
	for _, r := range resp.Data.Result {
		series := metricSeriesSummary{Metric: r.Metric}
		parsePoint := func(rawPoint []any) (metricPoint, bool) {
			if len(rawPoint) < 2 {
				return metricPoint{}, false
			}
			ts, ok := rawPoint[0].(float64)
			if !ok {
				return metricPoint{}, false
			}
			var val float64
			switch v := rawPoint[1].(type) {
			case string:
				if _, err := fmt.Sscanf(v, "%g", &val); err != nil {
					return metricPoint{}, false
				}
			case float64:
				val = v
			default:
				return metricPoint{}, false
			}
			return metricPoint{Time: time.Unix(int64(ts), 0).UTC().Format(time.RFC3339), Value: val}, true
		}
		var points []metricPoint
		if len(r.Values) > 0 {
			for _, rp := range r.Values {
				if p, ok := parsePoint(rp); ok {
					points = append(points, p)
				}
			}
		} else if p, ok := parsePoint(r.Value); ok {
			points = append(points, p)
		}
		if len(points) == 0 {
			continue
		}
		series.Samples = len(points)
		series.First = points[0].Value
		series.Last = points[len(points)-1].Value
		series.Min = points[0].Value
		series.Max = points[0].Value
		series.MinAt = points[0].Time
		series.MaxAt = points[0].Time
		for i, p := range points {
			if p.Value < series.Min {
				series.Min = p.Value
				series.MinAt = p.Time
			}
			if p.Value > series.Max {
				series.Max = p.Value
				series.MaxAt = p.Time
			}
			if i > 0 && p.Value != points[i-1].Value {
				series.Changes++
			}
		}
		if len(points) <= 120 {
			series.Points = points
		}
		out.Series = append(out.Series, series)
	}
	if len(out.Series) == 0 {
		out.Note = "no series returned for this query/period (metric may not exist or no samples)"
	}
	return out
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
