package agent

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reject obvious clock mismatches instead of trusting a generated timestamp.
var spokenClock = regexp.MustCompile(`([0-9一二三四五六七八九十两零]{1,3})(?:点|时|:|：)(半|[0-9一二三四五六七八九十零]{1,3})?`)

func clockNumber(s string) int {
	if n, e := strconv.Atoi(s); e == nil {
		return n
	}
	if s == "半" {
		return 30
	}
	s = strings.ReplaceAll(s, "两", "二")
	if before, after, ok := strings.Cut(s, "十"); ok {
		tens := 1
		if before != "" {
			tens = clockNumber(before)
		}
		return tens*10 + clockNumber(after)
	}
	n := 0
	for _, r := range s {
		for digit, v := range []rune("零一二三四五六七八九") {
			if r == v {
				n = 10*n + digit
				break
			}
		}
	}
	return n
}
func clockMatches(text, hhmm string) bool {
	match := spokenClock.FindStringSubmatch(text)
	if match == nil {
		return true
	}
	h, m := clockNumber(match[1]), clockNumber(match[2])
	if h < 12 && (strings.Contains(text, "下午") || strings.Contains(text, "晚上") || strings.Contains(text, "明晚") || strings.Contains(text, "今晚")) {
		h += 12
	}
	t, err := time.Parse("15:04", hhmm)
	return err == nil && t.Hour() == h && t.Minute() == m
}
func (p *personalTurn) matchesTime(stamp int64) bool {
	t := time.Unix(stamp, 0).In(p.now.Location())
	if !clockMatches(p.text, t.Format("15:04")) {
		return false
	}
	for days, words := range [][]string{{"今天", "今晚"}, {"明天", "明早", "明晚"}, {"后天"}} {
		for _, word := range words {
			if strings.Contains(p.text, word) {
				return t.Format(time.DateOnly) == p.now.AddDate(0, 0, days).Format(time.DateOnly)
			}
		}
	}
	return true
}
func frequencyMatches(text, rule string) bool {
	if strings.Contains(text, recurrenceLabel(rule)) {
		return true
	}
	switch rule {
	case "daily":
		return strings.Contains(text, "每日")
	case "weekdays":
		return strings.Contains(text, "周一到周五") || strings.Contains(text, "周一至周五")
	case "sun":
		return strings.Contains(text, "周天")
	}
	return false
}
