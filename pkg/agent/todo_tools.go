package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/todo"
	"github.com/sipeed/picoclaw/pkg/tools"
)

type personalTool struct {
	name  string
	agent *AgentInstance
}

func (t *personalTool) Name() string { return t.name }
func (t *personalTool) Description() string {
	switch t.name {
	case "todo_search":
		return "Search private tasks and reminders; default pending. Returns count and matching items. Search before changing one."
	case "todo_write":
		return "Create personal tasks or reminders, propose incidental obligations for confirmation, or change a searched task. Use only current user's words."
	default:
		return "Preview or manage the shared morning briefing. Never change recipients."
	}
}
func (t *personalTool) Parameters() map[string]any {
	props := map[string]any{}
	add := func(k, kind, d string) { props[k] = map[string]any{"type": kind, "description": d} }
	result := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	if t.name != "briefing" {
		add("id", "integer", "Task ID")
		add("priority", "integer", "1 low, 2 normal, 3 high")
	}
	if t.name != "todo_search" {
		result["required"] = []string{"action"}
	}
	switch t.name {
	case "todo_search":
		add("query", "string", "Short distinctive keyword from the user's request, ignore filler")
		add("status", "string", "pending, completed, archived, cancelled or all")
		add("from", "string", "YYYY-MM-DD inclusive")
		add("to", "string", "YYYY-MM-DD inclusive")
	case "todo_write":
		add("action", "string", "create, propose, update, postpone, complete, cancel, delete, retry")
		add("title", "string", "Verbatim short task text, only for creation or explicit rename")
		add("due", "string", "Deadline YYYY-MM-DD or YYYY-MM-DD HH:MM local, empty to clear")
		add("remind", "string", "Notification YYYY-MM-DD HH:MM local, empty to clear")
		add("repeat", "string", "daily, weekdays, weekly, monthly or every:<seconds>. Use first occurrence time for weekday/month day. Empty to clear")
		add("reminder_only", "boolean", "True for simple reminders without an explicit task")
	case "briefing":
		add("action", "string", "get, preview, pause, resume or update")
		add("time", "string", "Local HH:MM in the morning")
		add("frequency", "string", "daily, weekdays, weekends, mon, tue, wed, thu, fri, sat, sun")
		add("city", "string", "Exact city from current request")
		add("pause_until", "string", "YYYY-MM-DD or YYYY-MM-DD HH:MM local, only for timed pause")
		add("news_limit", "integer", "0 disables news, otherwise 1-5")
		props["news_topics"] = map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "maxItems": 5}
	}
	return result
}

type personalArgs struct {
	ID                                     int64
	Action, Query, Title, Status, From, To string
	Priority                               int
	Due, Remind, Repeat                    *string
	ReminderOnly                           bool `json:"reminder_only"`
	Time, Frequency, City                  string
	PauseUntil                             string   `json:"pause_until"`
	NewsLimit                              *int     `json:"news_limit"`
	NewsTopics                             []string `json:"news_topics"`
}

func (t *personalTool) Execute(ctx context.Context, args map[string]any) *tools.ToolResult {
	p, _ := ctx.Value(personalKey{}).(*personalTurn)
	if p == nil || p.result != "" || p.text == "" || t.agent.todos == nil {
		return tools.ErrorResult("No private operation authorized.")
	}
	fields := t.Parameters()["properties"].(map[string]any)
	for k := range args {
		if _, ok := fields[k]; !ok {
			return tools.ErrorResult("Invalid parameter.")
		}
	}
	var a personalArgs
	if json.Unmarshal([]byte(jsonText(args)), &a) != nil || a.ID < 0 || a.Priority < 0 || a.Priority > 3 {
		return tools.ErrorResult("Invalid task parameters.")
	}
	if t.name == "todo_search" {
		return p.search(ctx, t.agent.todos, a)
	}
	var msg string
	if t.name == "briefing" {
		msg = p.brief(ctx, t.agent, a)
	} else {
		msg = p.write(ctx, t.agent.todos, a)
	}
	if msg == "" {
		return tools.ErrorResult("Unauthorized or ambiguous request. Do not claim success. Ask for clarification.")
	}
	p.result = msg
	return tools.SilentResult(msg)
}

func parseLocal(s string, now time.Time, endDay bool) (int64, error) {
	if s == "" {
		return 0, nil
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", time.RFC3339, time.DateOnly} {
		if t, e := time.ParseInLocation(layout, s, now.Location()); e == nil {
			if layout == time.DateOnly && endDay {
				t = t.AddDate(0, 0, 1).Add(-time.Second)
			}
			return t.Unix(), nil
		}
	}
	return 0, errors.New("invalid local time")
}

func (p *personalTurn) search(ctx context.Context, s *todo.Store, a personalArgs) *tools.ToolResult {
	from, e1 := parseLocal(a.From, p.now, false)
	to, e2 := parseLocal(a.To, p.now, true)
	if e1 != nil || e2 != nil {
		return tools.ErrorResult("Invalid task dates.")
	}
	if to != 0 {
		to++
	}
	hits, e := s.Search(ctx, todo.Filter{ID: a.ID, Status: a.Status, Query: a.Query, From: from, To: to, Priority: a.Priority})
	if e != nil {
		return tools.ErrorResult("Search failed; do not report an empty list.")
	}
	count := len(hits)
	hits = hits[:min(30, count)]
	// An ID or narrower second search from the model must not turn ambiguous
	// evidence into authority to delete an arbitrary match.
	if len(p.candidates) == 0 || len(hits) > len(p.candidates) {
		p.candidates = hits
	}
	var records []map[string]any
	for _, i := range hits {
		records = append(records, map[string]any{"id": i.ID, "item": describeItem(i, p.now.Location()), "priority": i.Priority, "status": i.Status, "reminder_only": i.ReminderOnly, "failed_deliveries": i.Failed})
	}
	return tools.SilentResult(jsonText(map[string]any{"count": count, "items": records}))
}

var (
	briefingEdit = regexp.MustCompile(`暂停|关闭|停发|开启|恢复|打开|改|调到|设置|设为|以后|每天|工作日|关注|天气看|只在|不要新闻`)
	timeCue      = regexp.MustCompile(`[0-9一二三四五六七八九十两半]+[点时分秒:：]|早上|上午|晚上|下午|中午|明早|今晚|明晚`)
	dueCue       = regexp.MustCompile(`今天|明天|后天|下周|本周|这周|星期|周[一二三四五六日天]|截止|之前|月底|月初|\d+[号日月-]`)
	repeatCue    = regexp.MustCompile(`每|工作日|重复|定期|(?i)every`)
	mutators     = map[string]*regexp.Regexp{
		"delete":   regexp.MustCompile(`删除|删掉|移除|删了|^删|(?i)delete`),
		"cancel":   regexp.MustCompile(`取消|(?i)cancel`),
		"complete": regexp.MustCompile(`完成|已.{0,8}了|拿了|搞定|办完|买了|做好了|(?i)done`),
		"postpone": regexp.MustCompile(`改到|改成|改为|推迟|延后|延期|挪到|提前|(?i)postpone`),
		"update":   regexp.MustCompile(`改|修改|设置|调整|推迟|延期|提前|(?i)update`),
		"retry":    regexp.MustCompile(`重发|重试|(?i)retry`),
	}
)

func (p *personalTurn) patch(i *todo.Item, a personalArgs) error {
	if a.Title != "" {
		if !memoryTextGrounded(p.text, a.Title) {
			return errors.New("请直接说明待办名称。")
		}
		i.Title = a.Title
	}
	if a.Priority != 0 {
		i.Priority = a.Priority
	}
	if a.Repeat != nil {
		if *a.Repeat != "" && !repeatCue.MatchString(p.text) {
			return errors.New("请明确重复频率。")
		}
		i.Repeat = *a.Repeat
	}
	if a.Due != nil {
		stamp, e := parseLocal(*a.Due, p.now, true)
		if e != nil {
			return errors.New("请明确截止日期。")
		}
		i.Due = stamp
	}
	if a.Remind != nil {
		stamp, e := parseLocal(*a.Remind, p.now, false)
		if e != nil || stamp != 0 && (stamp <= p.now.Unix() || len(*a.Remind) == 10) {
			return errors.New("请提供未来的具体提醒时间。")
		}
		i.Remind = stamp
	}
	if i.ReminderOnly && i.Remind == 0 {
		return errors.New("请指定提醒时间。")
	}
	return nil
}
func (p *personalTurn) write(ctx context.Context, s *todo.Store, a personalArgs) string {
	text := p.text
	if p.intent == "briefing" || todoNegation.MatchString(text) || strings.HasPrefix(text, "别") {
		return "未修改待办。"
	}
	if a.Action == "create" || a.Action == "propose" {
		if repeatCue.MatchString(text) && (a.Repeat == nil || *a.Repeat == "") {
			return "还没有保存，请明确重复频率和首次时间。"
		}
		if a.ID != 0 || a.Title == "" || p.intent == "change" {
			return ""
		}
		explicitTask := strings.Contains(text, "待办") || strings.Contains(text, "代办") || strings.Contains(strings.ToLower(text), "todo")
		simple := !explicitTask && (strings.Contains(text, "提醒") || strings.Contains(text, "叫我") || strings.Contains(strings.ToLower(text), "remind me"))
		if simple && a.Due != nil {
			a.Due = nil
		}
		i := todo.Item{Zone: p.now.Location().String(), Priority: 2, ReminderOnly: simple, Source: p.source}
		if e := p.patch(&i, a); e != nil {
			return e.Error()
		}
		if (strings.Contains(text, "提醒") || a.ReminderOnly) && i.Remind == 0 {
			return "还没有保存。你希望什么时候提醒？"
		}
		uncertainTime := i.Remind != 0 && (!timeCue.MatchString(text) || !strings.Contains(text, "提醒") && !simple || !p.matchesTime(i.Remind))
		if a.Action == "propose" || p.intent != "create" || uncertainTime || i.Due != 0 && !dueCue.MatchString(text) {
			return p.confirm([]todo.Item{i}, "create")
		}
		return p.commit(ctx, s, i, "create")
	}
	pattern := mutators[a.Action]
	if pattern == nil || !pattern.MatchString(text) || p.intent == "create" || len(p.candidates) == 0 {
		return ""
	}
	id := int64(0)
	if m := todoID.FindStringSubmatch(text); m != nil {
		id, _ = strconv.ParseInt(m[1], 10, 64)
		if id == 0 {
			return ""
		}
	}
	var choices []todo.Item
	for _, i := range p.candidates {
		if id != 0 && i.ID != id {
			continue
		}
		if a.Action == "update" || a.Action == "postpone" {
			if a.Due == nil && a.Remind == nil && a.Repeat == nil && a.Priority == 0 && a.Title == "" {
				return ""
			}
			if e := p.patch(&i, a); e != nil {
				return e.Error()
			}
		}
		choices = append(choices, i)
	}
	if len(choices) == 0 {
		return "没有找到指定的待办。"
	}
	if len(choices) > 1 {
		return p.confirm(choices, a.Action)
	}
	i := choices[0]
	if i.ID != a.ID {
		return "待办编号与查询结果不一致，未修改。"
	}
	// For implicit references and renames show the actual change first.
	if id == 0 && !memoryTextGrounded(text, p.candidates[0].Title) || a.Title != "" || a.Action == "delete" && id == 0 ||
		(a.Remind != nil || a.Due != nil || a.Priority != 0 || a.Repeat != nil) && id == 0 || a.Remind != nil && i.Remind != 0 && !p.matchesTime(i.Remind) {
		return p.confirm(choices, a.Action)
	}
	return p.commit(ctx, s, i, a.Action)
}

func (p *personalTurn) brief(ctx context.Context, agent *AgentInstance, a personalArgs) string {
	s := agent.todos
	cfg, e := s.Settings(ctx)
	if e != nil {
		return "晨报设置读取失败。"
	}
	if a.Action == "get" {
		return briefingReceipt(cfg, p)
	}
	if a.Action == "preview" {
		if !strings.Contains(p.text, "晨报") {
			return ""
		}
		call, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		return agent.briefing().Build(call, cfg, p.now)
	}
	text := p.text
	if p.intent != "briefing" || !briefingEdit.MatchString(text) || todoNegation.MatchString(strings.ReplaceAll(text, "不要新闻", "")) {
		return "未修改晨报设置。"
	}
	switch a.Action {
	case "pause":
		if !strings.Contains(text, "暂停") && !strings.Contains(text, "关闭") && !strings.Contains(text, "停发") {
			return ""
		}
		cfg.Enabled = false
		cfg.PauseUntil = 0
		if a.PauseUntil != "" {
			stamp, e := parseLocal(a.PauseUntil, p.now, false)
			if e != nil || stamp <= p.now.Unix() {
				return "请明确恢复晨报的时间。"
			}
			cfg.Enabled = true
			cfg.PauseUntil = stamp
		}
	case "resume":
		if !strings.Contains(text, "恢复") && !strings.Contains(text, "开启") && !strings.Contains(text, "打开") {
			return ""
		}
		cfg.Enabled = true
		cfg.PauseUntil = 0
	case "update":
		if a.Time == "" && a.Frequency == "" && a.City == "" && a.NewsTopics == nil && a.NewsLimit == nil {
			return ""
		}
		if a.Time != "" {
			if !timeCue.MatchString(text) || !clockMatches(text, a.Time) {
				return ""
			}
			cfg.Time = a.Time
		}
		if a.Frequency != "" {
			if !frequencyMatches(text, a.Frequency) {
				return ""
			}
			cfg.Frequency = a.Frequency
		}
		if a.City != "" {
			if !memoryTextGrounded(text, a.City) {
				return ""
			}
			place, e := agent.briefing().Locate(ctx, a.City)
			if e != nil {
				return "暂时无法核实城市，未修改晨报。"
			}
			cfg.City = a.City
			cfg.Place = place
		}
		if a.NewsTopics != nil {
			if !strings.Contains(text, "新闻") && !strings.Contains(text, "关注") {
				return ""
			}
			for _, topic := range a.NewsTopics {
				if !memoryTextGrounded(text, topic) {
					return ""
				}
			}
			cfg.NewsTopics = a.NewsTopics
		}
		if a.NewsLimit != nil {
			if !strings.Contains(text, "新闻") {
				return ""
			}
			cfg.NewsLimit = *a.NewsLimit
		}
	default:
		return ""
	}
	if e = s.UpdateSettings(ctx, cfg); e != nil {
		return "晨报修改失败，请核对时间和频率。"
	}
	return briefingReceipt(cfg, p)
}
func briefingReceipt(cfg todo.Settings, p *personalTurn) string {
	status := "已开启"
	if !cfg.Enabled {
		status = "已暂停"
	} else if cfg.PauseUntil > p.now.Unix() {
		status = "暂停至 " + time.Unix(cfg.PauseUntil, 0).In(p.now.Location()).Format("2006-01-02 15:04")
	}
	weather := "未设置天气城市"
	if cfg.City != "" {
		weather = "天气：" + cfg.City
	}
	news := "新闻已关闭"
	if cfg.NewsLimit > 0 && len(cfg.NewsTopics) > 0 {
		news = fmt.Sprintf("新闻最多 %d 条（%s）", cfg.NewsLimit, strings.Join(cfg.NewsTopics, "、"))
	}
	return fmt.Sprintf("晨报%s，%s %s，%s，%s。", status, recurrenceLabel(cfg.Frequency), cfg.Time, weather, news) + p.warning
}
