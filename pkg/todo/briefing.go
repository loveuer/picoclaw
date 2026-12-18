package todo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Briefing struct {
	Store     *Store
	Client    *http.Client
	Search    func(ctx context.Context, query string) string
	Summarize func(ctx context.Context, data string) string
}

func (b Briefing) get(ctx context.Context, endpoint string, v any) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return e
	}
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	r, e := client.Do(req)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return errors.New("weather service unavailable")
	}
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}
func (b Briefing) Locate(ctx context.Context, city string) (*Place, error) {
	var response struct {
		Results []struct {
			Name, Admin1, Country string
			Latitude, Longitude   float64
		}
	}
	city = strings.TrimSpace(city)
	var cached Place
	if b.Store != nil && b.Store.db.QueryRowContext(ctx, "SELECT name,lat,lon FROM locations WHERE city=?", city).Scan(&cached.Name, &cached.Latitude, &cached.Longitude) == nil {
		return &cached, nil
	}
	name := strings.TrimSuffix(city, "市")
	if name == "成都" {
		name = "Chengdu"
	}
	if e := b.get(ctx, "https://geocoding-api.open-meteo.com/v1/search?language=zh&count=10&name="+url.QueryEscape(name), &response); e != nil {
		return nil, e
	}
	for _, p := range response.Results {
		if name == "Chengdu" && !strings.Contains(p.Admin1, "四川") {
			continue
		}
		if !strings.EqualFold(strings.TrimSuffix(p.Name, "市"), strings.TrimSuffix(city, "市")) && !strings.EqualFold(p.Name, name) {
			continue
		}
		place := &Place{Name: strings.TrimSpace(p.Country + " " + p.Admin1 + " " + p.Name), Latitude: p.Latitude, Longitude: p.Longitude}
		if b.Store != nil {
			_, _ = b.Store.db.ExecContext(ctx, "INSERT OR IGNORE INTO locations VALUES(?,?,?,?)", city, place.Name, place.Latitude, place.Longitude)
		}
		return place, nil
	}
	return nil, errors.New("无法确认天气城市，请提供明确城市名")
}
func (b Briefing) weather(ctx context.Context, p *Place, now time.Time) string {
	var forecast struct {
		Daily struct {
			High []float64 `json:"temperature_2m_max"`
			Low  []float64 `json:"temperature_2m_min"`
			Code []int     `json:"weather_code"`
			Time []string  `json:"time"`
		}
	}
	endpoint := fmt.Sprintf("https://api.open-meteo.com/v1/forecast?latitude=%f&longitude=%f&timezone=auto&daily=weather_code,temperature_2m_min,temperature_2m_max&forecast_days=2", p.Latitude, p.Longitude)
	if b.get(ctx, endpoint, &forecast) != nil {
		return "天气暂时不可用"
	}
	d := forecast.Daily
	for j, date := range d.Time {
		if now.Format(time.DateOnly) != date || j >= len(d.High) || j >= len(d.Low) || j >= len(d.Code) {
			continue
		}
		code := d.Code[j]
		desc := ""
		switch {
		case code == 0:
			desc = "晴"
		case code <= 3:
			desc = "多云或阴"
		case code <= 48:
			desc = "雾"
		case code >= 95:
			desc = "雷雨"
		case code >= 71 && code <= 77 || code >= 85:
			desc = "雪"
		default:
			desc = "有雨"
		}
		return fmt.Sprintf("%s · %.0f～%.0f°C，%s", p.Name, d.Low[j], d.High[j], desc)
	}
	return "天气暂时不可用"
}

type article struct{ Title, Link, Snippet string }

var resultTitle = regexp.MustCompile(`^\d+\.\s+(.+)$`)

func articles(raw string) []article {
	var out []article
	lines := strings.Split(raw, "\n")
	for j, line := range lines {
		m := resultTitle.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || j+1 >= len(lines) {
			continue
		}
		link := strings.TrimSpace(lines[j+1])
		u, e := url.Parse(link)
		if e != nil || u.Hostname() == "" || u.User != nil || !(u.Scheme == "http" || u.Scheme == "https") || len(link) > 512 || strings.ContainsAny(link, " <>\t") {
			continue
		}
		a := article{Title: m[1], Link: link}
		if j+2 < len(lines) && !resultTitle.MatchString(strings.TrimSpace(lines[j+2])) {
			runes := []rune(strings.TrimSpace(lines[j+2]))
			a.Snippet = string(runes[:min(300, len(runes))])
		}
		if utf8.RuneCountInString(a.Title) <= 150 && !strings.Contains(a.Title, "://") {
			out = append(out, a)
		}
	}
	return out
}

type pick struct {
	Index   int
	Summary string
}

func (b Briefing) news(ctx context.Context, cfg Settings, now time.Time) string {
	if cfg.NewsLimit == 0 || len(cfg.NewsTopics) == 0 {
		return ""
	}
	if b.Search == nil {
		return "新闻暂时不可用"
	}
	results := make([][]article, len(cfg.NewsTopics))
	done := make(chan int, len(results))
	for j, topic := range cfg.NewsTopics {
		go func() {
			results[j] = articles(b.Search(ctx, topic+" 最近24小时 新闻 "+now.Format(time.DateOnly)))
			done <- j
		}()
	}
	for range results {
		<-done
	}
	seen := map[string]bool{}
	var pool []article
	for n := 0; n < 5; n++ {
		for _, r := range results {
			if n >= len(r) {
				continue
			}
			a := r[n]
			k := strings.Map(func(c rune) rune {
				if unicode.IsSpace(c) || unicode.IsPunct(c) {
					return -1
				}
				return unicode.ToLower(c)
			}, a.Title)
			if k == "" || seen[k] || seen[a.Link] {
				continue
			}
			seen[k], seen[a.Link] = true, true
			pool = append(pool, a)
		}
	}
	if len(pool) == 0 {
		return "暂无可核实的新闻链接"
	}
	var picks []pick
	if b.Summarize != nil {
		data, _ := json.Marshal(pool)
		raw := b.Summarize(ctx, string(data))
		if json.Unmarshal([]byte(raw), &picks) != nil {
			picks = nil
		}
	}
	if len(picks) == 0 {
		for j := range pool {
			picks = append(picks, pick{Index: j})
		}
	}
	var lines []string
	used := map[int]bool{}
	for _, p := range picks {
		if p.Index < 0 || p.Index >= len(pool) || used[p.Index] {
			continue
		}
		a := pool[p.Index]
		used[p.Index] = true
		title := strings.TrimSpace(p.Summary)
		if title == "" || strings.ContainsAny(title, "\r\n<>[]") || strings.Contains(title, "://") || utf8.RuneCountInString(title) > 80 {
			title = a.Title
		}
		lines = append(lines, fmt.Sprintf("%d. %s\n%s", len(lines)+1, title, a.Link))
		if len(lines) == cfg.NewsLimit {
			break
		}
	}
	if len(lines) == 0 {
		return "新闻暂时不可用"
	}
	return "今日要闻\n" + strings.Join(lines, "\n")
}

func (s *Store) agenda(ctx context.Context, now time.Time) string {
	items, e := s.Search(ctx, Filter{})
	if e != nil {
		return "待办暂时不可用"
	}
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	tomorrow := start.AddDate(0, 0, 1).Unix()
	end := start.AddDate(0, 0, 8).Unix()
	groups := [3][]string{}
	for _, i := range items {
		at := i.Due
		if at == 0 || i.Remind > 0 && i.Remind < at && i.Remind >= start.Unix() {
			at = i.Remind
		}
		group := 0
		switch {
		case at == 0:
			continue
		case at < start.Unix() || i.Due > 0 && i.Due < now.Unix():
			group = 1
		case at < tomorrow:
			group = 0
		case at < end && i.Priority == 3:
			group = 2
		default:
			continue
		}
		groups[group] = append(groups[group], fmt.Sprintf("· %s %s", time.Unix(at, 0).In(now.Location()).Format("01-02 15:04"), i.Title))
	}
	var sections []string
	for j, group := range groups {
		if len(group) == 0 {
			continue
		}
		sort.Strings(group)
		if len(group) > 8 {
			group = append(group[:8], fmt.Sprintf("另有 %d 项", len(group)-8))
		}
		sections = append(sections, []string{"今日待办", "已逾期", "近期重要事项"}[j]+"\n"+strings.Join(group, "\n"))
	}
	if len(sections) == 0 {
		return "今天没有到期或逾期的待办。"
	}
	return strings.Join(sections, "\n\n")
}
func (b Briefing) Build(ctx context.Context, cfg Settings, now time.Time) string {
	weather := make(chan string, 1)
	news := make(chan string, 1)
	go func() {
		if cfg.City == "" {
			if cfg.suggestCity {
				weather <- "想看天气，可以告诉我「晨报天气看成都」，换成你的城市即可。"
			} else {
				weather <- ""
			}
			return
		}
		place := cfg.Place
		if place == nil {
			var e error
			place, e = b.Locate(ctx, cfg.City)
			if e != nil {
				weather <- "天气城市暂时无法确认"
				return
			}
		}
		weather <- b.weather(ctx, place, now)
	}()
	go func() { news <- b.news(ctx, cfg, now) }()
	sections := []string{now.Format("1 月 2 日") + "，早上好。"}
	agenda := b.Store.agenda(ctx, now)
	for _, part := range []string{<-weather, agenda, <-news} {
		if part != "" {
			sections = append(sections, part)
		}
	}
	return strings.Join(sections, "\n\n")
}
