// Package todo owns the private, home-scoped task and notification database.
package todo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE todos (
 id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, priority INTEGER NOT NULL,
 status TEXT NOT NULL, due INTEGER NOT NULL, remind INTEGER NOT NULL, repeat_rule TEXT NOT NULL,
 zone TEXT NOT NULL, reminder_only INTEGER NOT NULL, source TEXT NOT NULL, request TEXT UNIQUE,
 revision INTEGER NOT NULL DEFAULT 1, created INTEGER NOT NULL, updated INTEGER NOT NULL);
CREATE INDEX next_reminder ON todos(status,remind);
CREATE TABLE locations (city TEXT PRIMARY KEY, name TEXT NOT NULL, lat REAL NOT NULL, lon REAL NOT NULL);
CREATE TABLE routes (target TEXT PRIMARY KEY, chat TEXT NOT NULL);
CREATE TABLE deliveries (
 id INTEGER PRIMARY KEY AUTOINCREMENT, task INTEGER NOT NULL, revision INTEGER NOT NULL,
 occurrence INTEGER NOT NULL, target TEXT NOT NULL, body TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
 attempts INTEGER NOT NULL DEFAULT 0, available INTEGER NOT NULL DEFAULT 0, lease TEXT NOT NULL DEFAULT '',
 UNIQUE(task,revision,occurrence,target));
CREATE INDEX ready ON deliveries(state,available);
CREATE TABLE briefing_settings (id INTEGER PRIMARY KEY, revision INTEGER NOT NULL, data TEXT NOT NULL);
CREATE TABLE briefing_runs (day TEXT PRIMARY KEY, revision INTEGER NOT NULL, lease TEXT NOT NULL, expires INTEGER NOT NULL, body TEXT NOT NULL DEFAULT '');
PRAGMA user_version=1;`

type Store struct{ db *sql.DB }

func Path(home string) string { return filepath.Join(home, "state", "todo", "todo.sqlite3") }
func Open(path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "_pragma=busy_timeout(5000)&_txlock=immediate"}).String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db}
	err = s.tx(context.Background(), func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			_, err := tx.Exec(schema)
			return err
		case 1:
			return nil
		}
		return fmt.Errorf("unsupported todo schema %d", version)
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type Item struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	Priority     int    `json:"priority"`
	Status       string `json:"status"`
	Due          int64  `json:"due"`
	Remind       int64  `json:"remind"`
	Repeat       string `json:"repeat"`
	Zone         string `json:"zone"`
	ReminderOnly bool   `json:"reminder_only"`
	Source       string `json:"source"`
	Revision     int64  `json:"revision"`
	Failed       int    `json:"failed_deliveries"`
}
type Filter struct {
	ID, From, To  int64
	Query, Status string
	Priority      int
}

const fields = `SELECT id,title,priority,status,due,remind,repeat_rule,zone,reminder_only,source,revision,
 (SELECT count(*) FROM deliveries d WHERE d.task=todos.id AND d.state='failed') FROM todos`

func scan(row interface{ Scan(...any) error }) (Item, error) {
	var i Item
	err := row.Scan(&i.ID, &i.Title, &i.Priority, &i.Status, &i.Due, &i.Remind, &i.Repeat, &i.Zone, &i.ReminderOnly, &i.Source, &i.Revision, &i.Failed)
	return i, err
}
func (s *Store) Search(ctx context.Context, q Filter) ([]Item, error) {
	if q.Status == "" {
		q.Status = "pending"
	}
	rows, e := s.db.QueryContext(ctx, fields+` WHERE (?=0 OR id=?) AND (?='all' OR status=?)
 AND instr(lower(title),lower(?))>0 AND (?=0 OR priority=?)
 AND ((?=0 AND ?=0) OR (due>0 AND due>=? AND (?=0 OR due<?)) OR (remind>0 AND remind>=? AND (?=0 OR remind<?)))
 ORDER BY priority DESC, COALESCE(NULLIF(due,0),NULLIF(remind,0),9223372036854775807),id`, q.ID, q.ID, q.Status, q.Status, q.Query, q.Priority, q.Priority, q.From, q.To, q.From, q.To, q.To, q.From, q.To, q.To)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var items []Item
	for rows.Next() {
		i, e := scan(rows)
		if e != nil {
			return nil, e
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

var ErrStale = errors.New("待办已改变，请重新查询")

func (i Item) validate() error {
	if strings.TrimSpace(i.Title) == "" || utf8.RuneCountInString(i.Title) > 240 || strings.ContainsAny(i.Title, "\r\n") || i.Priority < 1 || i.Priority > 3 {
		return errors.New("无效的标题或优先级")
	}
	if _, e := time.LoadLocation(i.Zone); e != nil {
		return e
	}
	if i.ReminderOnly && i.Due != 0 {
		return errors.New("纯提醒不需要截止时间")
	}
	if i.ReminderOnly && i.Remind == 0 {
		return errors.New("请指定提醒时间")
	}
	if i.Repeat == "weekdays" {
		loc, _ := time.LoadLocation(i.Zone)
		day := time.Unix(max(i.Due, i.Remind), 0).In(loc).Weekday()
		if day == time.Saturday || day == time.Sunday {
			return errors.New("首次提醒应在工作日")
		}
	}
	if i.Repeat != "" {
		if i.Due == 0 && i.Remind == 0 {
			return errors.New("重复事项需要时间")
		}
		if _, e := next(i.Repeat, time.Now()); e != nil {
			return e
		}
	}
	return nil
}

func (s *Store) Create(ctx context.Context, i Item, request string, now time.Time) (Item, error) {
	if e := i.validate(); e != nil {
		return Item{}, e
	}
	i.Status = "pending"
	i.Revision = 1
	err := s.tx(ctx, func(tx *sql.Tx) error {
		r, e := tx.Exec(`INSERT INTO todos(title,priority,status,due,remind,repeat_rule,zone,reminder_only,source,request,created,updated)
 VALUES(?,?,?,?,?,?,?,?,?,NULLIF(?,''),?,?) ON CONFLICT(request) DO NOTHING`, i.Title, i.Priority, i.Status, i.Due, i.Remind, i.Repeat, i.Zone, i.ReminderOnly, i.Source, request, now.Unix(), now.Unix())
		if e != nil {
			return e
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return errors.New("该消息已处理，请查询待办")
		}
		i.ID, e = r.LastInsertId()
		return e
	})
	return i, err
}

func (s *Store) Change(ctx context.Context, i Item, action string, now time.Time) (Item, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		old, e := scan(tx.QueryRow(fields+" WHERE id=?", i.ID))
		if e != nil || old.Revision != i.Revision {
			return ErrStale
		}
		if action == "delete" {
			if _, e = tx.Exec("DELETE FROM deliveries WHERE task=?", i.ID); e != nil {
				return e
			}
			_, e = tx.Exec("DELETE FROM todos WHERE id=?", i.ID)
			return e
		}
		if old.Status != "pending" {
			return ErrStale
		}
		switch action {
		case "update", "postpone":
			i.Status = old.Status
			i.ReminderOnly = old.ReminderOnly
			if e = i.validate(); e != nil {
				return e
			}
			// A title/priority edit must not repeat a reminder already sent.
			if i.Remind == old.Remind && i.Remind != 0 {
				if _, e = tx.Exec("UPDATE deliveries SET revision=revision+1,body=? WHERE task=? AND revision=? AND state='sent'", fmt.Sprintf("提醒 #%d · %s", i.ID, i.Title), i.ID, old.Revision); e != nil {
					return e
				}
			}
		case "cancel":
			i = old
			i.Status = "cancelled"
		case "complete":
			i = old
			if i.Repeat != "" {
				if e = i.advance(now); e != nil {
					return e
				}
			} else {
				i.Status = "completed"
			}
		default:
			return errors.New("无效的待办操作")
		}
		return save(tx, &i, now)
	})
	return i, err
}
func save(tx *sql.Tx, i *Item, now time.Time) error {
	if _, e := tx.Exec("DELETE FROM deliveries WHERE task=? AND state!='sent'", i.ID); e != nil {
		return e
	}
	i.Revision++
	_, e := tx.Exec(`UPDATE todos SET title=?,priority=?,status=?,due=?,remind=?,repeat_rule=?,revision=?,updated=? WHERE id=?`, i.Title, i.Priority, i.Status, i.Due, i.Remind, i.Repeat, i.Revision, now.Unix(), i.ID)
	return e
}
