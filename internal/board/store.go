/*
 * JuiceFS, Copyright 2026 Juicedata, Inc.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// Package board provides a durable, project-scoped message board. Its live
// SQLite database belongs on the trusted worker's local disk, never JuiceFS.
package board

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const MaxBodyBytes = 16384
const MaxRequestBytes = 128 << 10

var name = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
var requestID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

var ErrConflict = errors.New("request ID already belongs to a different message")

// Config is trusted controller configuration, not a caller-selected database.
type Config struct {
	Directory string
	Namespace string
}

func (c Config) Validate() error {
	if !filepath.IsAbs(c.Directory) || filepath.Clean(c.Directory) != c.Directory || c.Directory == "/" || !name.MatchString(c.Namespace) {
		return fmt.Errorf("board needs a clean absolute local directory and a filesystem namespace")
	}
	return nil
}

type Actor struct {
	Name string
	Kind string // "identity" comes from SSH authentication; "admin" from the local controller.
}

type Request struct {
	Action      string
	Channel     string
	Description string
	Body        string
	RequestID   string
	ParentID    int64
	Thread      int64
	After       int64
	Limit       int
	RootsOnly   bool
}

type Channel struct {
	Name        string
	Description string
	CreatedBy   string
	CreatedAt   string
}

type Message struct {
	ID         int64
	Channel    string
	ParentID   int64
	Author     string
	AuthorKind string
	Body       string
	RequestID  string
	CreatedAt  string
	Replies    int64
}

type Response struct {
	Channels   []Channel `json:",omitempty"`
	Messages   []Message `json:",omitempty"`
	Message    *Message  `json:",omitempty"`
	Root       *Message  `json:",omitempty"`
	NextCursor int64
	Replayed   bool
	Error      string `json:",omitempty"`
}

type AdminRequest struct {
	Project string
	Request Request
}

type Store struct {
	db        *sql.DB
	namespace string
}

func Open(ctx context.Context, cfg Config) (*Store, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	parent := cfg.Directory
	for {
		if _, err := os.Stat(parent); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		next := filepath.Dir(parent)
		if next == parent {
			return nil, fmt.Errorf("cannot locate board directory parent")
		}
		parent = next
	}
	if err := requireLocalDisk(parent); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Directory, 0700); err != nil {
		return nil, err
	}
	if err := requireLocalDisk(cfg.Directory); err != nil {
		return nil, err
	}
	file := filepath.Join(cfg.Directory, cfg.Namespace+".sqlite")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else if !os.IsExist(err) {
		return nil, err
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("board database must be a private regular file")
	}
	u := url.URL{Scheme: "file", Path: file}
	q := u.Query()
	q.Set("_txlock", "immediate")
	for _, pragma := range []string{"busy_timeout(5000)", "foreign_keys(1)", "synchronous(FULL)"} {
		q.Add("_pragma", pragma)
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db, namespace: cfg.Namespace}
	if err := s.initialize(ctx); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) initialize(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != 0 && version != 1 {
		return fmt.Errorf("unsupported board schema version; no migration performed")
	}
	if version == 0 {
		var tables int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
			return err
		}
		if tables != 0 {
			return fmt.Errorf("refusing to initialize an unrelated SQLite database")
		}
	} else {
		var application string
		if err := s.db.QueryRowContext(ctx, "SELECT value FROM board_metadata WHERE key='application'").Scan(&application); err != nil || application != "swarm-board-v1" {
			return fmt.Errorf("unrecognized board database")
		}
	}
	var journal string
	if err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil || journal != "wal" {
		return fmt.Errorf("board requires SQLite WAL on local storage")
	}
	if version == 1 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS board_metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT OR IGNORE INTO board_metadata VALUES ('application','swarm-board-v1');
CREATE TABLE IF NOT EXISTS channels (
 namespace TEXT NOT NULL, project TEXT NOT NULL, name TEXT NOT NULL,
 description TEXT NOT NULL, created_by TEXT NOT NULL, created_at TEXT NOT NULL,
 PRIMARY KEY(namespace,project,name)
);
CREATE TABLE IF NOT EXISTS messages (
 namespace TEXT NOT NULL, project TEXT NOT NULL, id INTEGER NOT NULL,
 channel TEXT NOT NULL, parent_id INTEGER, author TEXT NOT NULL,
 author_kind TEXT NOT NULL CHECK(author_kind IN ('identity','admin')),
 body TEXT NOT NULL, request_id TEXT NOT NULL, created_at TEXT NOT NULL,
 PRIMARY KEY(namespace,project,id),
 UNIQUE(namespace,project,author_kind,author,request_id),
 FOREIGN KEY(namespace,project,channel) REFERENCES channels(namespace,project,name),
 FOREIGN KEY(namespace,project,parent_id) REFERENCES messages(namespace,project,id)
);
CREATE INDEX IF NOT EXISTS messages_channel ON messages(namespace,project,channel,id);
CREATE INDEX IF NOT EXISTS messages_thread ON messages(namespace,project,parent_id,id);
PRAGMA user_version=1;`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Handle requires an already authenticated actor and authorized project.
// Callers must derive both from trusted policy, never from request fields.
func (s *Store) Handle(ctx context.Context, project string, actor Actor, r Request) (Response, error) {
	if !name.MatchString(project) || !name.MatchString(actor.Name) || (actor.Kind != "identity" && actor.Kind != "admin") {
		return Response{}, fmt.Errorf("invalid board identity or project")
	}
	if r.Action != "channels" && r.Action != "create-channel" && r.Action != "messages" && r.Action != "post" && r.Action != "state" {
		return Response{}, fmt.Errorf("unknown board action")
	}
	if r.Limit == 0 {
		r.Limit = 50
	}
	if r.Limit < 1 || r.Limit > 100 || r.After < 0 || r.ParentID < 0 || r.Thread < 0 {
		return Response{}, fmt.Errorf("invalid cursor, thread, or limit (1..100)")
	}
	if r.Channel == "" {
		r.Channel = "general"
	}
	if !name.MatchString(r.Channel) {
		return Response{}, fmt.Errorf("channel names use letters, digits, hyphens, and underscores")
	}
	if len(r.Description) > 512 || !utf8.ValidString(r.Description) {
		return Response{}, fmt.Errorf("channel description exceeds 512 bytes")
	}
	if r.Action == "post" && (strings.TrimSpace(r.Body) == "" || len(r.Body) > MaxBodyBytes || !utf8.ValidString(r.Body) || !requestID.MatchString(r.RequestID)) {
		return Response{}, fmt.Errorf("posts need a body of 1..16384 bytes and a stable request ID (1..128 characters)")
	}
	if err := s.ensureGeneral(ctx, project); err != nil {
		return Response{}, err
	}
	switch r.Action {
	case "create-channel":
		_, err := s.db.ExecContext(ctx, "INSERT INTO channels VALUES(?,?,?,?,?,?) ON CONFLICT(namespace,project,name) DO NOTHING", s.namespace, project, r.Channel, r.Description, actor.Name, time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			return Response{}, err
		}
		channels, err := s.channels(ctx, project)
		return Response{Channels: channels}, err
	case "channels":
		channels, err := s.channels(ctx, project)
		return Response{Channels: channels}, err
	case "post":
		return s.post(ctx, project, actor, r)
	default:
		messages, err := s.messages(ctx, project, r)
		if err != nil {
			return Response{}, err
		}
		response := Response{Messages: messages, NextCursor: r.After}
		if len(messages) > 0 {
			response.NextCursor = messages[len(messages)-1].ID
		}
		if r.Action == "state" {
			response.Channels, err = s.channels(ctx, project)
		}
		if err == nil && r.Thread > 0 {
			root, lookupErr := scanMessage(s.db.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM messages m WHERE namespace=? AND project=? AND channel=? AND id=? AND parent_id IS NULL", s.namespace, project, r.Channel, r.Thread))
			if lookupErr != nil {
				return Response{}, fmt.Errorf("thread not found")
			}
			response.Root = &root
		}
		return response, err
	}
}

func (s *Store) ensureGeneral(ctx context.Context, project string) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO channels VALUES(?,?, 'general','Shared updates for this project.','system',?) ON CONFLICT(namespace,project,name) DO NOTHING", s.namespace, project, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) channels(ctx context.Context, project string) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name,description,created_by,created_at FROM channels WHERE namespace=? AND project=? ORDER BY name LIMIT 100", s.namespace, project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := []Channel{}
	for rows.Next() {
		var c Channel
		if err := rows.Scan(&c.Name, &c.Description, &c.CreatedBy, &c.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

const messageColumns = "m.id,m.channel,coalesce(m.parent_id,0),m.author,m.author_kind,m.body,m.request_id,m.created_at,(SELECT count(*) FROM messages r WHERE r.namespace=m.namespace AND r.project=m.project AND r.parent_id=m.id)"

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	err := row.Scan(&m.ID, &m.Channel, &m.ParentID, &m.Author, &m.AuthorKind, &m.Body, &m.RequestID, &m.CreatedAt, &m.Replies)
	return m, err
}

func (s *Store) messages(ctx context.Context, project string, r Request) ([]Message, error) {
	var exists int
	if err := s.db.QueryRowContext(ctx, "SELECT 1 FROM channels WHERE namespace=? AND project=? AND name=?", s.namespace, project, r.Channel).Scan(&exists); err != nil {
		return nil, fmt.Errorf("channel not found")
	}
	query := "SELECT " + messageColumns + " FROM messages m WHERE m.namespace=? AND m.project=? AND m.channel=?"
	args := []any{s.namespace, project, r.Channel}
	if r.RootsOnly {
		query += " AND m.parent_id IS NULL"
	}
	if r.Thread > 0 {
		if err := s.db.QueryRowContext(ctx, "SELECT 1 FROM messages WHERE namespace=? AND project=? AND channel=? AND id=? AND parent_id IS NULL", s.namespace, project, r.Channel, r.Thread).Scan(&exists); err != nil {
			return nil, fmt.Errorf("thread not found")
		}
		query += " AND (m.id=? OR m.parent_id=?)"
		args = append(args, r.Thread, r.Thread)
	}
	if r.After > 0 {
		query += " AND m.id>?"
		args = append(args, r.After)
	}
	order := " ASC"
	if r.After == 0 {
		order = " DESC"
	}
	query += " ORDER BY m.id" + order + " LIMIT ?"
	args = append(args, r.Limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	if order == " DESC" {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}
	return items, rows.Err()
}

func (s *Store) post(ctx context.Context, project string, actor Actor, r Request) (Response, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM messages m WHERE namespace=? AND project=? AND author_kind=? AND author=? AND request_id=?", s.namespace, project, actor.Kind, actor.Name, r.RequestID))
	if err == nil {
		if existing.Body != r.Body || existing.Channel != r.Channel || existing.ParentID != r.ParentID {
			return Response{}, ErrConflict
		}
		return Response{Message: &existing, NextCursor: existing.ID, Replayed: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Response{}, err
	}
	var parent any
	if r.ParentID > 0 {
		var found int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM messages WHERE namespace=? AND project=? AND channel=? AND id=? AND parent_id IS NULL", s.namespace, project, r.Channel, r.ParentID).Scan(&found); err != nil {
			return Response{}, fmt.Errorf("reply must reference a top-level message in this channel")
		}
		parent = r.ParentID
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO messages(namespace,project,id,channel,parent_id,author,author_kind,body,request_id,created_at)
SELECT ?,?,coalesce(max(id),0)+1,?,?,?,?,?,?,? FROM messages WHERE namespace=? AND project=?`, s.namespace, project, r.Channel, parent, actor.Name, actor.Kind, r.Body, r.RequestID, stamp, s.namespace, project)
	if err != nil {
		return Response{}, fmt.Errorf("message could not be committed; check the channel and retry with the same request ID")
	}
	m, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM messages m WHERE namespace=? AND project=? AND author_kind=? AND author=? AND request_id=?", s.namespace, project, actor.Kind, actor.Name, r.RequestID))
	if err != nil {
		return Response{}, err
	}
	if err := tx.Commit(); err != nil {
		return Response{}, err
	}
	return Response{Message: &m, NextCursor: m.ID}, nil
}

func Decode(reader io.Reader, value any) error {
	data, err := io.ReadAll(io.LimitReader(reader, MaxRequestBytes+1))
	if err != nil || len(data) > MaxRequestBytes {
		return fmt.Errorf("expected one bounded board request")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return fmt.Errorf("invalid board request")
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one bounded board request")
	}
	return nil
}
