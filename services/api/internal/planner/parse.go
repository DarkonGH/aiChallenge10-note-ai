// Package planner turns a free-form phrase into a plan with a due date. The
// LLM does the main parsing; Heuristic is a safe fallback when the model is
// unavailable or answers with invalid JSON.
package planner

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Go's \b only knows ASCII word characters, so Cyrillic words are matched
// without \b: the separators are written explicitly where needed.
var (
	reDays     = regexp.MustCompile(`(?i)через\s+(\d{1,3})\s+(день|дня|дней)`)
	reDaysWord = regexp.MustCompile(`(?i)через\s+(неделю|две\s+недели|два\s+дня|три\s+дня|пару\s+дней|месяц)`)
	reWeekday  = regexp.MustCompile(`(?i)(?:^|\s)(?:в|во|на)?\s*(понедельник|вторник|среду|четверг|пятницу|субботу|воскресенье)(?:[^\p{L}]|$)`)
	reRelDay   = regexp.MustCompile(`(?i)(послезавтра|завтра|сегодня)(?:[^\p{L}]|$)`)
	reTime     = regexp.MustCompile(`(?i)(?:в\s+)?(\d{1,2})[:.](\d{2})(?:[^\d]|$)`)
	reTimeHour = regexp.MustCompile(`(?i)(?:^|\s)в\s+(\d{1,2})(?:\s*(?:час(?:а|ов)?|ч\.))?(?:\s|$|[,.!?])`)
	reSpaces   = regexp.MustCompile(`\s+`)
	reEdge     = regexp.MustCompile(`^[\s,.;:!\-—]+|[\s,.;:!\-—]+$`)
)

var weekdayIndex = map[string]time.Weekday{
	"понедельник": time.Monday,
	"вторник":     time.Tuesday,
	"среду":       time.Wednesday,
	"четверг":     time.Thursday,
	"пятницу":     time.Friday,
	"субботу":     time.Saturday,
	"воскресенье": time.Sunday,
}

// Heuristic extracts a date/time from common Russian phrases and strips them
// from the title. It returns due == nil when the phrase has no date/time.
func Heuristic(text string, loc *time.Location, now time.Time) (string, *time.Time) {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	original := strings.TrimSpace(text)
	work := original

	var (
		date       = local
		hasDate    bool
		weekday    *time.Weekday
		hour       = 10
		minute     = 0
		hasTime    bool
		matchedAny bool
	)

	// Relative days: "через 3 дня", "через неделю".
	if m := reDays.FindStringSubmatch(work); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 && n <= 365 {
			date = local.AddDate(0, 0, n)
			hasDate = true
			matchedAny = true
			work = reDays.ReplaceAllString(work, " ")
		}
	}
	if !hasDate {
		if m := reDaysWord.FindStringSubmatch(work); m != nil {
			days := 0
			switch normalizeSpaces(strings.ToLower(m[1])) {
			case "неделю":
				days = 7
			case "две недели":
				days = 14
			case "два дня", "пару дней":
				days = 2
			case "три дня":
				days = 3
			case "месяц":
				days = 30
			}
			date = local.AddDate(0, 0, days)
			hasDate = true
			matchedAny = true
			work = reDaysWord.ReplaceAllString(work, " ")
		}
	}
	// "сегодня", "завтра", "послезавтра".
	if !hasDate {
		if m := reRelDay.FindStringSubmatch(work); m != nil {
			switch strings.ToLower(m[1]) {
			case "сегодня":
				date = local
			case "завтра":
				date = local.AddDate(0, 0, 1)
			case "послезавтра":
				date = local.AddDate(0, 0, 2)
			}
			hasDate = true
			matchedAny = true
			work = reRelDay.ReplaceAllString(work, " ")
		}
	}
	// Weekdays: "в среду".
	if !hasDate {
		if m := reWeekday.FindStringSubmatch(work); m != nil {
			if target, ok := weekdayIndex[strings.ToLower(m[1])]; ok {
				delta := (int(target) - int(local.Weekday()) + 7) % 7
				date = local.AddDate(0, 0, delta)
				hasDate = true
				matchedAny = true
				weekday = &target
				work = reWeekday.ReplaceAllString(work, " ")
			}
		}
	}

	// Time: "14:00", "9.30" or "в 14".
	if m := reTime.FindStringSubmatch(work); m != nil {
		if h, err1 := strconv.Atoi(m[1]); err1 == nil {
			if mi, err2 := strconv.Atoi(m[2]); err2 == nil && h >= 0 && h <= 23 && mi >= 0 && mi <= 59 {
				hour, minute = h, mi
				hasTime = true
				matchedAny = true
				work = reTime.ReplaceAllString(work, " ")
			}
		}
	}
	if !hasTime {
		if m := reTimeHour.FindStringSubmatch(work); m != nil {
			if h, err := strconv.Atoi(m[1]); err == nil && h >= 0 && h <= 23 {
				hour, minute = h, 0
				hasTime = true
				matchedAny = true
				work = reTimeHour.ReplaceAllString(work, " ")
			}
		}
	}

	if !matchedAny {
		return original, nil
	}

	due := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, loc)
	switch {
	case weekday != nil:
		// If that weekday + time has already passed, take the next week.
		if !due.After(local) {
			due = due.AddDate(0, 0, 7)
		}
	case !hasDate && hasTime:
		if !due.After(local) {
			due = due.AddDate(0, 0, 1)
		}
	}

	title := cleanTitle(work)
	if title == "" {
		title = original
	}
	return title, &due
}

func cleanTitle(s string) string {
	s = reSpaces.ReplaceAllString(s, " ")
	s = reEdge.ReplaceAllString(s, "")
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}

func normalizeSpaces(s string) string {
	return reSpaces.ReplaceAllString(strings.TrimSpace(s), " ")
}

// ExtractLLM extracts {"title": "...", "due_at": "..."} from a model answer.
// Models sometimes wrap JSON into code fences or add prose around it, so the
// first balanced object is used.
func ExtractLLM(raw string, loc *time.Location, now time.Time) (string, *time.Time, bool) {
	candidate := extractObject(raw)
	if candidate == "" {
		return "", nil, false
	}
	var body struct {
		Title string `json:"title"`
		DueAt string `json:"due_at"`
	}
	if err := json.Unmarshal([]byte(candidate), &body); err != nil {
		return "", nil, false
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		return "", nil, false
	}
	dueAt := strings.TrimSpace(body.DueAt)
	if dueAt == "" {
		return title, nil, true
	}
	due, ok := ParseDueAt(dueAt, loc, now)
	if !ok {
		return "", nil, false
	}
	return title, &due, true
}

// ParseDueAt parses RFC3339 or a naive local datetime into an instant.
func ParseDueAt(raw string, loc *time.Location, now time.Time) (time.Time, bool) {
	if loc == nil {
		loc = time.UTC
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			if layout == "2006-01-02" {
				t = time.Date(t.Year(), t.Month(), t.Day(), 10, 0, 0, 0, loc)
			}
			return t, true
		}
	}
	return time.Time{}, false
}

func extractObject(raw string) string {
	start := strings.IndexByte(raw, '{')
	if start < 0 {
		return ""
	}
	depth := 0
	for i := start; i < len(raw); i++ {
		switch raw[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return raw[start : i+1]
			}
		}
	}
	return ""
}

// Prompt builds the system and user prompts for the LLM planner.
func Prompt(text string, loc *time.Location, now time.Time) (system, user string) {
	local := now.In(loc)
	weekday := ruWeekday(local.Weekday())
	zone := "UTC"
	if loc != nil {
		zone = loc.String()
	}
	system = `Ты разбираешь фразу пользователя в план (задачу) с датой и временем.
Верни строго один JSON-объект без пояснений и без markdown:
{"title": "краткое название дела", "due_at": "RFC3339 со смещением часового пояса"}
Правила:
- относительные даты ("завтра", "в среду", "через неделю") считай от текущего момента;
- если время не указано, ставь 10:00;
- если дата уже прошла, бери следующий подходящий день;
- название — короткая суть дела без даты и времени, на русском;
- если даты и времени во фразе нет вообще, верни due_at пустой строкой.`
	var days strings.Builder
	for i := 0; i < 7; i++ {
		d := local.AddDate(0, 0, i)
		if i > 0 {
			days.WriteString(", ")
		}
		days.WriteString(ruWeekday(d.Weekday()) + " " + d.Format("2006-01-02"))
	}
	user = "Сейчас: " + local.Format(time.RFC3339) + " (" + weekday + "), часовой пояс: " + zone + ".\n" +
		"Ближайшие дни: " + days.String() + ".\nФраза: " + text
	return system, user
}

func ruWeekday(d time.Weekday) string {
	return [...]string{"воскресенье", "понедельник", "вторник", "среда", "четверг", "пятница", "суббота"}[d]
}
