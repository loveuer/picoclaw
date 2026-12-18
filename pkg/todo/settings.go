package todo

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

type Settings struct {
	suggestCity bool
	Enabled     bool     `json:"enabled"`
	Time        string   `json:"time"`
	Frequency   string   `json:"frequency"`
	City        string   `json:"city"`
	Place       *Place   `json:"place,omitempty"`
	NewsTopics  []string `json:"news_topics"`
	NewsLimit   int      `json:"news_limit"`
	PauseUntil  int64    `json:"pause_until,omitempty"`
	Revision    int64    `json:"-"`
}
type Place struct {
	Name      string  `json:"name"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

func DefaultSettings() Settings {
	return Settings{Enabled: true, Time: "07:30", Frequency: "daily", NewsTopics: []string{"国内要闻", "国际要闻", "科技"}, NewsLimit: 5}
}
func (b Settings) validate() error {
	t, e := time.Parse("15:04", b.Time)
	if e != nil || t.Hour() >= 12 || b.NewsLimit < 0 || b.NewsLimit > 5 || len(b.NewsTopics) > 5 {
		return errors.New("晨报需要上午时间和最多 5 条新闻")
	}
	switch b.Frequency {
	case "daily", "weekdays", "weekends", "mon", "tue", "wed", "thu", "fri", "sat", "sun":
		return nil
	}
	return errors.New("无效的晨报频率")
}
func (s *Store) InitSettings(ctx context.Context, b Settings) error {
	if _, e := s.Settings(ctx); !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	if e := b.validate(); e != nil {
		return e
	}
	data, e := json.Marshal(b)
	if e != nil {
		return e
	}
	_, e = s.db.ExecContext(ctx, "INSERT OR IGNORE INTO briefing_settings VALUES(1,1,?)", string(data))
	return e
}
func (s *Store) Settings(ctx context.Context) (Settings, error) {
	var b Settings
	var data string
	if e := s.db.QueryRowContext(ctx, "SELECT revision,data FROM briefing_settings WHERE id=1").Scan(&b.Revision, &data); e != nil {
		return b, e
	}
	err := json.Unmarshal([]byte(data), &b)
	return b, err
}
func (s *Store) UpdateSettings(ctx context.Context, b Settings) error {
	if e := b.validate(); e != nil {
		return e
	}
	data, e := json.Marshal(b)
	if e != nil {
		return e
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		r, e := tx.Exec("UPDATE briefing_settings SET data=?,revision=revision+1 WHERE revision=?", string(data), b.Revision)
		if e != nil {
			return e
		}
		if n, _ := r.RowsAffected(); n != 1 {
			return ErrStale
		}
		_, e = tx.Exec("DELETE FROM deliveries WHERE task=0 AND state!='sent'")
		return e
	})
}
func (b Settings) due(t time.Time) bool {
	if !b.Enabled || t.Unix() < b.PauseUntil || t.Hour() >= 12 {
		return false
	}
	clock, _ := time.Parse("15:04", b.Time)
	if t.Hour()*60+t.Minute() < clock.Hour()*60+clock.Minute() {
		return false
	}
	weekend := t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
	switch b.Frequency {
	case "daily":
		return true
	case "weekdays":
		return !weekend
	case "weekends":
		return weekend
	}
	return b.Frequency == [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}[t.Weekday()]
}

// Generate persists a single shared edition for both recipients. Never hold a
// transaction while consulting external services.
func (s *Service) Generate(ctx context.Context) error {
	if len(s.Targets) == 0 {
		return nil
	}
	now := s.now()
	b, e := s.Store.Settings(ctx)
	if e != nil || !b.due(now) {
		return e
	}
	day := now.Format("20060102")
	var cached int
	e = s.Store.db.QueryRowContext(ctx, "SELECT 1 FROM briefing_runs WHERE day=? AND (body!='' OR expires>?)", day, now.Unix()).Scan(&cached)
	if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	lease := rand.Text()
	r, e := s.Store.db.ExecContext(ctx, `INSERT INTO briefing_runs(day,revision,lease,expires) VALUES(?,?,?,?)
 ON CONFLICT(day) DO UPDATE SET revision=excluded.revision,lease=excluded.lease,expires=excluded.expires
 WHERE body='' AND expires<=?`, day, b.Revision, lease, now.Add(2*time.Minute).Unix(), now.Unix())
	if e != nil {
		return e
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if b.City == "" {
		var previous int
		if e := s.Store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM briefing_runs WHERE body!='')").Scan(&previous); e != nil {
			return e
		}
		b.suggestCity = previous == 0
	}
	body := s.Build(call, b, now)
	if body == "" {
		return errors.New("empty briefing")
	}
	return s.Store.tx(ctx, func(tx *sql.Tx) error {
		r, e := tx.Exec(`UPDATE briefing_runs SET body=? WHERE day=? AND lease=? AND revision=(SELECT revision FROM briefing_settings)`, body, day, lease)
		if e != nil {
			return e
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil
		}
		occurrence, _ := strconv.ParseInt(day, 10, 64)
		return enqueue(tx, s.Targets, 0, b.Revision, occurrence, body)
	})
}
