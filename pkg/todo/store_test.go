package todo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testStore(t *testing.T) (*Store, time.Time) {
	t.Helper()
	s, e := Open(Path(t.TempDir()))
	require.NoError(t, e)
	t.Cleanup(func() { s.Close() })
	require.NoError(t, s.InitSettings(t.Context(), DefaultSettings()))
	return s, time.Date(2026, 12, 16, 7, 30, 0, 0, time.UTC)
}

func TestDeliveryRecovery(t *testing.T) {
	s, now := testStore(t)
	ctx := t.Context()
	i, e := s.Create(ctx, Item{Title: "取快递", Zone: "UTC", Priority: 2, ReminderOnly: true, Remind: now.Unix()}, "m1", now)
	require.NoError(t, e)
	_, e = s.Create(ctx, i, "m1", now)
	require.Error(t, e)
	var w, f atomic.Int32
	svc := Service{Store: s, Targets: []string{"w", "f"}, Now: func() time.Time { return now }, Send: func(_ context.Context, k, chat, text string) error {
		if k == "w" {
			w.Add(1)
			return nil
		}
		if f.Add(1) == 1 {
			return errors.New("offline")
		}
		return nil
	}}
	for _, k := range svc.Targets {
		require.NoError(t, s.Observe(ctx, k, k+"chat"))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := svc.Tick(ctx); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	require.Equal(t, int32(1), w.Load())
	require.Equal(t, int32(1), f.Load())
	hits, e := s.Search(ctx, Filter{})
	require.NoError(t, e)
	require.Len(t, hits, 1)
	var path string
	require.NoError(t, s.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	require.NoError(t, s.Close())
	s, e = Open(path)
	require.NoError(t, e)
	defer s.Close()
	svc.Store = s
	now = now.Add(time.Minute)
	require.NoError(t, svc.Tick(ctx))
	require.NoError(t, svc.Tick(ctx))
	require.Equal(t, int32(1), w.Load())
	require.Equal(t, int32(2), f.Load())
	hits, e = s.Search(ctx, Filter{Status: "archived"})
	require.NoError(t, e)
	require.Len(t, hits, 1)
}

func TestTodoChangesAndRecurrence(t *testing.T) {
	s, now := testStore(t)
	ctx := t.Context()
	i, e := s.Create(ctx, Item{Title: "交报告", Zone: "UTC", Priority: 3, Remind: now.Add(-48 * time.Hour).Unix(), Due: now.Unix(), Repeat: "weekly"}, "", now)
	require.NoError(t, e)
	svc := Service{Store: s, Targets: []string{"w"}, Now: func() time.Time { return now }}
	require.NoError(t, svc.queue(ctx, now))
	updated, e := s.Change(ctx, i, "complete", now)
	require.NoError(t, e)
	require.Equal(t, now.AddDate(0, 0, 7).Unix(), updated.Due)
	require.Equal(t, now.AddDate(0, 0, 5).Unix(), updated.Remind)
	_, e = s.Change(ctx, i, "delete", now)
	require.ErrorIs(t, e, ErrStale)
	require.NoError(t, s.Observe(ctx, "w", "chat"))
	require.NoError(t, svc.Tick(ctx))
	var sends int
	svc.Send = func(context.Context, string, string, string) error { sends++; return nil }
	now = now.AddDate(0, 0, 5)
	require.NoError(t, svc.Tick(ctx))
	require.NoError(t, svc.Tick(ctx))
	hits, e := s.Search(ctx, Filter{})
	require.NoError(t, e)
	require.Len(t, hits, 1)
	require.Equal(t, 1, sends)
	_, e = s.Change(ctx, hits[0], "cancel", now)
	require.NoError(t, e)
	now = now.AddDate(0, 0, 30)
	i, e = s.Create(ctx, Item{Title: "吃药", Priority: 2, ReminderOnly: true, Zone: "UTC", Remind: now.AddDate(0, 0, -7).Unix(), Repeat: "daily"}, "", now)
	require.NoError(t, e)
	require.NoError(t, svc.Tick(ctx))
	require.Equal(t, 2, sends)
	hits, e = s.Search(ctx, Filter{ID: i.ID})
	require.NoError(t, e)
	require.Equal(t, now.AddDate(0, 0, 1).Unix(), hits[0].Remind)
	for rule, days := range map[string]int{"monthly": 31, "weekly": 7, "weekdays": 1, "every:86400": 1} {
		n, e := next(rule, now)
		require.NoError(t, e)
		require.Equal(t, now.AddDate(0, 0, days), n)
	}
}

func TestBriefingScheduleAndIsolation(t *testing.T) {
	s, now := testStore(t)
	ctx := t.Context()
	b, e := s.Settings(ctx)
	require.NoError(t, e)
	require.True(t, b.Enabled)
	require.Equal(t, "07:30", b.Time)
	var builds, sends atomic.Int32
	svc := Service{Store: s, Targets: []string{"w", "f"}, Now: func() time.Time { return now }, Build: func(context.Context, Settings, time.Time) string { builds.Add(1); return "早上好" }, Send: func(context.Context, string, string, string) error { sends.Add(1); return nil }}
	for _, k := range svc.Targets {
		require.NoError(t, s.Observe(ctx, k, k))
	}
	now = now.Add(-time.Second)
	require.NoError(t, svc.Generate(ctx))
	require.Zero(t, builds.Load())
	now = now.Add(time.Second)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := svc.Generate(ctx); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	require.NoError(t, svc.Tick(ctx))
	require.NoError(t, svc.Generate(ctx))
	require.NoError(t, svc.Tick(ctx))
	require.Equal(t, int32(1), builds.Load())
	require.Equal(t, int32(2), sends.Load())
	now = now.AddDate(0, 0, 1)
	b.Enabled = false
	require.NoError(t, s.UpdateSettings(ctx, b))
	require.NoError(t, svc.Generate(ctx))
	require.Equal(t, int32(1), builds.Load())
	require.ErrorIs(t, s.UpdateSettings(ctx, b), ErrStale)
	b, e = s.Settings(ctx)
	require.NoError(t, e)
	b.Enabled = true
	b.Frequency = "weekdays"
	require.NoError(t, s.UpdateSettings(ctx, b))
	now = now.Add(6 * time.Hour)
	require.NoError(t, svc.Generate(ctx))
	require.Equal(t, int32(1), builds.Load())
	require.False(t, b.due(time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)))
}

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) { return t(req) }
func TestBriefingContentAndFallback(t *testing.T) {
	s, now := testStore(t)
	ctx := t.Context()
	for n, offset := range []int{-1, 0, 3, 10} {
		_, e := s.Create(ctx, Item{Title: fmt.Sprintf("私事%d", n), Due: now.AddDate(0, 0, offset).Unix(), Priority: 3, Zone: "UTC"}, "", now)
		require.NoError(t, e)
	}
	cfg := DefaultSettings()
	cfg.City = "成都"
	b := Briefing{Store: s, Client: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		raw := `{"results":[{"name":"成都","admin1":"四川","country":"中国","latitude":30,"longitude":104}]}`
		if r.URL.Host == "api.open-meteo.com" {
			raw = `{"daily":{"time":["2026-12-16"],"weather_code":[0],"temperature_2m_max":[16],"temperature_2m_min":[9]}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})}, Search: func(context.Context, string) string {
		return "1. 今日新闻\n   https://example.org/1\n   摘要\n2. 假链接\n javascript:bad"
	},
		Summarize: func(_ context.Context, data string) string {
			if strings.Contains(data, "私事") {
				t.Error("private data leaked")
			}
			return "invalid"
		}}
	out := b.Build(ctx, cfg, now)
	for _, part := range []string{"今日新闻", "https://example.org/1", "私事0", "私事1", "私事2", "成都", "9～16°C"} {
		require.Contains(t, out, part)
	}
	require.Equal(t, 1, strings.Count(out, "今日新闻"))
	require.NotContains(t, out, "私事3")
	require.NotContains(t, out, "javascript")
	b.Client.Transport = transport(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })
	b.Search = nil
	out = b.Build(ctx, cfg, now)
	require.Contains(t, out, "私事1")
	require.Contains(t, out, "暂时")
}

func TestTodoHomeBoundaryAndExhaustedRetry(t *testing.T) {
	home := t.TempDir()
	s, e := Open(Path(home))
	require.NoError(t, e)
	defer s.Close()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	ctx := t.Context()
	i, e := s.Create(ctx, Item{Title: "A", Priority: 2, Remind: now.Unix(), Zone: "UTC", ReminderOnly: true}, "", now)
	require.NoError(t, e)
	other, e := Open(Path(t.TempDir()))
	require.NoError(t, e)
	defer other.Close()
	items, e := other.Search(ctx, Filter{})
	require.NoError(t, e)
	require.Empty(t, items)
	cli, e := Open(Path(home))
	require.NoError(t, e)
	defer cli.Close()
	for _, name := range []string{"work", "personal"} {
		require.NoError(t, s.Observe(ctx, name, "chat"))
	}
	var work, personal atomic.Int32
	svc := Service{Store: s, Targets: []string{"work", "personal"}, Now: func() time.Time { return now }, Send: func(_ context.Context, k, _, _ string) error {
		if k == "work" {
			work.Add(1)
			return nil
		}
		if personal.Add(1) <= 5 {
			return errors.New("offline")
		}
		return nil
	}}
	for _, delay := range []int{0, 1, 5, 15, 30, 100} {
		now = now.Add(time.Duration(delay) * time.Minute)
		require.NoError(t, svc.Tick(ctx))
	}
	require.Equal(t, int32(1), work.Load())
	require.Equal(t, int32(5), personal.Load())
	items, e = cli.Search(ctx, Filter{})
	require.NoError(t, e)
	require.Len(t, items, 1)
	require.Equal(t, 1, items[0].Failed)
	require.NoError(t, cli.Retry(ctx, i.ID, i.Revision))
	require.NoError(t, svc.Tick(ctx))
	require.Equal(t, int32(1), work.Load())
	require.Equal(t, int32(6), personal.Load())
	items, e = cli.Search(ctx, Filter{})
	require.NoError(t, e)
	require.Empty(t, items)
}

func TestBriefingPauseWhileGenerating(t *testing.T) {
	s, now := testStore(t)
	ctx := t.Context()
	svc := Service{Store: s, Targets: []string{"w"}, Now: func() time.Time { return now }, Build: func(ctx context.Context, b Settings, _ time.Time) string {
		b.Enabled = false
		require.NoError(t, s.UpdateSettings(ctx, b))
		return "late"
	}}
	require.NoError(t, s.Observe(ctx, "w", "chat"))
	require.NoError(t, svc.Generate(ctx))
	require.NoError(t, svc.Tick(ctx))
	var n int
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM deliveries").Scan(&n))
	require.Zero(t, n)
}
