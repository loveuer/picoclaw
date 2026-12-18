package todo

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Target keys include the configured channel account and sender identity.
// A real chat address is learned only from an authenticated direct message.
func (s *Store) Observe(ctx context.Context, key, chat string) error {
	if key == "" || chat == "" {
		return errors.New("empty private destination")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO routes VALUES(?,?) ON CONFLICT(target) DO UPDATE SET chat=excluded.chat WHERE chat!=excluded.chat`, key, chat)
	return err
}
func (s *Store) Address(ctx context.Context, key string) (string, error) {
	var chat string
	err := s.db.QueryRowContext(ctx, "SELECT chat FROM routes WHERE target=?", key).Scan(&chat)
	return chat, err
}

type Service struct {
	Store   *Store
	Targets []string
	Send    func(context.Context, string, string, string) error
	Build   func(context.Context, Settings, time.Time) string
	Now     func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
func enqueue(tx *sql.Tx, targets []string, task, revision, occurrence int64, body string) error {
	for _, target := range targets {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO deliveries(task,revision,occurrence,target,body) VALUES(?,?,?,?,?)`, task, revision, occurrence, target, body); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) queue(ctx context.Context, now time.Time) error {
	rows, e := s.Store.db.QueryContext(ctx, `SELECT id FROM todos WHERE status='pending' AND remind>0 AND remind<=?
 AND (SELECT count(*) FROM deliveries WHERE task=todos.id AND revision=todos.revision) < ?`, now.Unix(), len(s.Targets))
	if e != nil {
		return e
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		ids = append(ids, id)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return e
	}
	if len(ids) == 0 {
		return nil
	}
	return s.Store.tx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			i, e := scan(tx.QueryRow(fields+" WHERE id=? AND status='pending' AND remind>0 AND remind<=?", id, now.Unix()))
			if errors.Is(e, sql.ErrNoRows) {
				continue
			}
			if e != nil {
				return e
			}
			body := fmt.Sprintf("提醒 #%d · %s", i.ID, i.Title)
			if e = enqueue(tx, s.Targets, i.ID, i.Revision, i.Remind, body); e != nil {
				return e
			}
		}
		return nil
	})
}

type delivery struct {
	id, task, revision, occurrence int64
	body, lease                    string
	attempts                       int
}

func (s *Service) claim(ctx context.Context, target string, now time.Time) (delivery, error) {
	d := delivery{lease: rand.Text()}
	err := s.Store.db.QueryRowContext(ctx, `UPDATE deliveries SET lease=?,available=? WHERE id=(
 SELECT id FROM deliveries WHERE target=? AND state='pending' AND available<=?
 AND (task=0 OR EXISTS(SELECT 1 FROM todos WHERE id=deliveries.task AND revision=deliveries.revision AND status='pending'))
 ORDER BY id LIMIT 1) RETURNING id,task,revision,occurrence,body,attempts`, d.lease, now.Add(2*time.Minute).Unix(), target, now.Unix()).Scan(&d.id, &d.task, &d.revision, &d.occurrence, &d.body, &d.attempts)
	return d, err
}

var backoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

func (s *Service) finish(ctx context.Context, d delivery, sent bool, now time.Time) error {
	state := "sent"
	var available int64
	if !sent {
		state = "failed"
		if d.attempts < len(backoff) {
			state = "pending"
			available = now.Add(backoff[d.attempts]).Unix()
		}
	}
	return s.Store.tx(ctx, func(tx *sql.Tx) error {
		r, e := tx.Exec(`UPDATE deliveries SET state=?,attempts=attempts+1,available=?,lease='' WHERE id=? AND lease=?`, state, available, d.id, d.lease)
		if e != nil {
			return e
		}
		if n, _ := r.RowsAffected(); n == 0 || !sent || d.task == 0 {
			return nil
		}
		var left int
		if e = tx.QueryRow("SELECT count(*) FROM deliveries WHERE task=? AND revision=? AND state!='sent'", d.task, d.revision).Scan(&left); e != nil || left != 0 {
			return e
		}
		i, e := scan(tx.QueryRow(fields+" WHERE id=? AND revision=?", d.task, d.revision))
		if e != nil || !i.ReminderOnly {
			return e
		}
		if i.Repeat != "" {
			if e = i.advance(now); e != nil {
				return e
			}
		} else {
			i.Status = "archived"
		}
		return save(tx, &i, now)
	})
}

// Retry reopens only failed destinations. Never resend a successful notification.
func (s *Store) Retry(ctx context.Context, id, revision int64) error {
	r, e := s.db.ExecContext(ctx, `UPDATE deliveries SET attempts=0,state='pending',available=0 WHERE task=? AND revision=? AND state='failed'`, id, revision)
	if e != nil {
		return e
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errors.New("没有可重试的失败通知")
	}
	return nil
}

// Tick is safe across overlapping workers and process restarts. Slow destinations
// run independently; the durable lease expires after a crash.
func (s *Service) Tick(ctx context.Context) error {
	if len(s.Targets) == 0 {
		return nil
	}
	now := s.now()
	if e := s.queue(ctx, now); e != nil {
		return e
	}
	errs := make(chan error, len(s.Targets))
	for _, key := range s.Targets {
		go func() { errs <- s.drain(ctx, key) }()
	}
	var result error
	for range s.Targets {
		result = errors.Join(result, <-errs)
	}
	return result
}
func (s *Service) drain(ctx context.Context, key string) error {
	chat, e := s.Store.Address(ctx, key)
	if errors.Is(e, sql.ErrNoRows) {
		return nil
	}
	if e != nil {
		return e
	}
	for n := 0; n < 32; n++ {
		now := s.now()
		d, e := s.claim(ctx, key, now)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		if d.task == 0 && (now.Hour() >= 12 || now.Format("20060102") != fmt.Sprint(d.occurrence)) {
			if _, e = s.Store.db.ExecContext(ctx, "DELETE FROM deliveries WHERE id=? AND lease=?", d.id, d.lease); e != nil {
				return e
			}
			continue
		}
		var valid int
		e = s.Store.db.QueryRowContext(ctx, "SELECT 1 FROM deliveries WHERE id=? AND lease=?", d.id, d.lease).Scan(&valid)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return e
		}
		call, cancel := context.WithTimeout(ctx, 25*time.Second)
		sendErr := s.Send(call, key, chat, d.body)
		cancel()
		if e = s.finish(ctx, d, sendErr == nil, s.now()); e != nil {
			return e
		}
	}
	return nil
}
