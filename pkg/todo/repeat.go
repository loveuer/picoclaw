package todo

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

func next(rule string, t time.Time) (time.Time, error) {
	switch rule {
	case "daily":
		return t.AddDate(0, 0, 1), nil
	case "weekdays":
		for {
			t = t.AddDate(0, 0, 1)
			if t.Weekday() != time.Saturday && t.Weekday() != time.Sunday {
				return t, nil
			}
		}
	case "weekly":
		return t.AddDate(0, 0, 7), nil
	case "monthly":
		for m := 1; m <= 12; m++ {
			if d := t.AddDate(0, m, 0); d.Day() == t.Day() {
				return d, nil
			}
		}
	default:
		if seconds, ok := strings.CutPrefix(rule, "every:"); ok {
			n, e := strconv.Atoi(seconds)
			if e == nil && n >= 60 && n <= 31536000 {
				return t.Add(time.Duration(n) * time.Second), nil
			}
		}
	}
	return t, errors.New("无效的重复规则")
}

// Move the anchor past now, preserving the original reminder lead time.
func (i *Item) advance(now time.Time) error {
	loc, e := time.LoadLocation(i.Zone)
	if e != nil {
		return e
	}
	anchor := i.Due
	if anchor == 0 {
		anchor = i.Remind
	}
	t := time.Unix(anchor, 0).In(loc)
	n, e := next(i.Repeat, t)
	if e != nil {
		return e
	}
	if strings.HasPrefix(i.Repeat, "every:") && !n.After(now) {
		step := n.Sub(t)
		n = n.Add((now.Sub(n)/step + 1) * step)
	}
	for !n.After(now) {
		n, e = next(i.Repeat, n)
		if e != nil {
			return e
		}
	}
	if i.Remind != 0 {
		i.Remind += n.Unix() - anchor
	}
	if i.Due != 0 {
		i.Due = n.Unix()
	}
	return nil
}
