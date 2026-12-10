package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS protos (
  id          TEXT PRIMARY KEY,
  slug        TEXT NOT NULL UNIQUE,
  project     TEXT NOT NULL DEFAULT '',
  title       TEXT NOT NULL DEFAULT '',
  platform    TEXT NOT NULL DEFAULT 'web',
  token       TEXT NOT NULL UNIQUE,
  theme_color TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  archived    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS protos_token ON protos(token);

CREATE TABLE IF NOT EXISTS versions (
  proto_id   TEXT NOT NULL REFERENCES protos(id) ON DELETE CASCADE,
  n          INTEGER NOT NULL,
  manifest   TEXT NOT NULL,
  note       TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  PRIMARY KEY (proto_id, n)
);
-- PRIMARY KEY уже уникален, но фиксируем инвариант отдельным индексом —
-- так он виден в схеме независимо от того, что выбрано ключом.
CREATE UNIQUE INDEX IF NOT EXISTS versions_proto_n ON versions(proto_id, n);

CREATE TABLE IF NOT EXISTS branches (
  proto_id   TEXT NOT NULL REFERENCES protos(id) ON DELETE CASCADE,
  name       TEXT NOT NULL,
  base       INTEGER,
  created_at TEXT NOT NULL,
  PRIMARY KEY (proto_id, name)
);

CREATE TABLE IF NOT EXISTS comments (
  id          TEXT PRIMARY KEY,
  proto_id    TEXT NOT NULL REFERENCES protos(id) ON DELETE CASCADE,
  version     INTEGER NOT NULL,
  screen      TEXT NOT NULL,
  x           REAL NOT NULL,
  y           REAL NOT NULL,
  anchor      TEXT NOT NULL DEFAULT 'content',
  text        TEXT NOT NULL,
  author      TEXT NOT NULL,
  status      TEXT NOT NULL DEFAULT 'open',
  reply       TEXT NOT NULL DEFAULT '',
  n           INTEGER NOT NULL,
  created_at  TEXT NOT NULL,
  resolved_at TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS comments_proto_n ON comments(proto_id, n);

CREATE TABLE IF NOT EXISTS comment_replies (
  id         TEXT PRIMARY KEY,
  comment_id TEXT NOT NULL REFERENCES comments(id) ON DELETE CASCADE,
  author     TEXT NOT NULL,
  text       TEXT NOT NULL,
  user_id    TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS comment_replies_comment ON comment_replies(comment_id, created_at);

CREATE TABLE IF NOT EXISTS users (
  id            TEXT PRIMARY KEY,
  login         TEXT NOT NULL UNIQUE,
  name          TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  disabled      INTEGER NOT NULL DEFAULT 0,
  created_at    TEXT NOT NULL,
  last_login_at TEXT
);
CREATE TABLE IF NOT EXISTS user_access (
  user_id  TEXT NOT NULL,
  proto_id TEXT NOT NULL,
  PRIMARY KEY (user_id, proto_id)
);
CREATE TABLE IF NOT EXISTS sessions (
  token_hash TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(user_id);
CREATE TABLE IF NOT EXISTS api_tokens (
  token_hash TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL,
  proto_id   TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS api_tokens_user ON api_tokens(user_id);
`

// ensureCommentColumns добавляет колонки, появившиеся после первой выкладки: CREATE TABLE
// IF NOT EXISTS существующую таблицу не меняет. Привязка к элементу лежит одним JSON —
// по её полям в SQL ничего не ищется.
func ensureCommentColumns(db *sql.DB) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('comments')`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !have["target"] {
		if _, err := db.Exec(`ALTER TABLE comments ADD COLUMN target TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add column target: %w", err)
		}
	}
	if !have["user_id"] {
		if _, err := db.Exec(`ALTER TABLE comments ADD COLUMN user_id TEXT`); err != nil {
			return fmt.Errorf("add column user_id: %w", err)
		}
	}
	// Индекс не в schema: на базе до этой колонки schema выполняется раньше ALTER.
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS comments_user ON comments(user_id)`); err != nil {
		return fmt.Errorf("index comments_user: %w", err)
	}
	return nil
}

// ensureBranches добавляет версиям ветку и родителя и заводит каждому прототипу ветку main.
// Родители «предыдущая по номеру» проставляются только в тот запуск, когда колонки parent ещё
// не было: позже у версий побочных веток родители настоящие, и повторное заполнение их бы затёрло.
func ensureBranches(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	has := func(col string) (bool, error) {
		var n int
		err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('versions') WHERE name = ?`, col).Scan(&n)
		return n > 0, err
	}
	if ok, err := has("branch"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE versions ADD COLUMN branch TEXT NOT NULL DEFAULT 'main'`); err != nil {
			return fmt.Errorf("add column branch: %w", err)
		}
	}
	if ok, err := has("parent"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec(`ALTER TABLE versions ADD COLUMN parent INTEGER`); err != nil {
			return fmt.Errorf("add column parent: %w", err)
		}
		if _, err := tx.Exec(`UPDATE versions SET parent = (SELECT MAX(p.n) FROM versions p
			WHERE p.proto_id = versions.proto_id AND p.n < versions.n)`); err != nil {
			return fmt.Errorf("fill parent: %w", err)
		}
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO branches (proto_id, name, base, created_at)
		SELECT id, 'main', NULL, created_at FROM protos`); err != nil {
		return fmt.Errorf("main branches: %w", err)
	}
	return tx.Commit()
}

// ensurePublishers добавляет то, на чём держится публикация версий пользователями: автора
// версии, владельца ветки и само право в строке доступа.
func ensurePublishers(db *sql.DB) error {
	for _, c := range []struct{ table, name, ddl string }{
		{"versions", "user_id", "TEXT"},
		{"versions", "author", "TEXT NOT NULL DEFAULT ''"},
		{"branches", "user_id", "TEXT"},
		{"user_access", "can_publish", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.name).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.name + ` ` + c.ddl); err != nil {
			return fmt.Errorf("add column %s.%s: %w", c.table, c.name, err)
		}
	}
	return nil
}

type Store struct{ db *sql.DB }

// inputError — отказ из-за входных данных запроса: 400, при conflict — 409, при forbidden — 403.
type inputError struct {
	conflict  bool
	forbidden bool
	msg       string
}

func (e *inputError) Error() string { return e.msg }

var errNotFound = errors.New("not found")

func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// Один писатель разом снимает вопрос конкуренции SQLite.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	if err := ensureCommentColumns(db); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	if err := ensureBranches(db); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	if err := ensurePublishers(db); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

const protoCols = `id, slug, project, title, platform, token, theme_color, created_at, updated_at, archived`

func scanProto(sc interface{ Scan(...any) error }, extra ...any) (Proto, error) {
	var p Proto
	var created, updated string
	var archived int
	err := sc.Scan(append([]any{&p.ID, &p.Slug, &p.Project, &p.Title, &p.Platform, &p.Token,
		&p.ThemeColor, &created, &updated, &archived}, extra...)...)
	if err != nil {
		return p, err
	}
	p.CreatedAt, _ = time.Parse(time.RFC3339, created)
	p.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	p.Archived = archived != 0
	return p, nil
}

func (s *Store) CreateProto(p *Proto) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	created := p.CreatedAt.Format(time.RFC3339)
	if _, err := tx.Exec(`INSERT INTO protos (`+protoCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.Slug, p.Project, p.Title, p.Platform, p.Token, p.ThemeColor,
		created, p.UpdatedAt.Format(time.RFC3339), boolInt(p.Archived)); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO branches (proto_id, name, base, created_at) VALUES (?, ?, NULL, ?)`,
		p.ID, mainBranch, created); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateProtoMeta обновляет карточку последними значениями из загруженной версии.
func (s *Store) UpdateProtoMeta(id, project, title, platform, themeColor string, updatedAt time.Time) error {
	_, err := s.db.Exec(`UPDATE protos SET project=?, title=?, platform=?, theme_color=?, updated_at=? WHERE id=?`,
		project, title, platform, themeColor, updatedAt.Format(time.RFC3339), id)
	return err
}

func (s *Store) TouchProto(id string, updatedAt time.Time) error {
	_, err := s.db.Exec(`UPDATE protos SET updated_at=? WHERE id=?`, updatedAt.Format(time.RFC3339), id)
	return err
}

func (s *Store) ProtoBySlug(slug string) (Proto, error) {
	row := s.db.QueryRow(`SELECT `+protoCols+` FROM protos WHERE slug = ?`, slug)
	p, err := scanProto(row)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errNotFound
	}
	return p, err
}

func (s *Store) ProtoByToken(token string) (Proto, error) {
	row := s.db.QueryRow(`SELECT `+protoCols+` FROM protos WHERE token = ?`, token)
	p, err := scanProto(row)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errNotFound
	}
	return p, err
}

func (s *Store) Protos(withArchived bool) ([]Proto, error) {
	q := `SELECT ` + protoCols + ` FROM protos`
	if !withArchived {
		q += ` WHERE archived = 0`
	}
	rows, err := s.db.Query(q + ` ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proto
	for rows.Next() {
		p, err := scanProto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) RotateToken(id, newToken string) error {
	res, err := s.db.Exec(`UPDATE protos SET token = ? WHERE id = ?`, newToken, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// ArchiveProto заодно гасит личные токены прототипа: из архива он не возвращается.
func (s *Store) ArchiveProto(id string) error {
	res, err := s.db.Exec(`UPDATE protos SET archived = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	_, err = s.db.Exec(`DELETE FROM api_tokens WHERE proto_id = ?`, id)
	return err
}

// DeleteProto — откат создания прототипа, если загрузка первой версии не
// удалась после того, как строка прототипа уже была записана.
func (s *Store) DeleteProto(id string) error {
	if _, err := s.db.Exec(`DELETE FROM user_access WHERE proto_id = ?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM api_tokens WHERE proto_id = ?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM branches WHERE proto_id = ?`, id); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM protos WHERE id = ?`, id)
	return err
}

// PurgeProto стирает прототип вместе с версиями и комментариями. Каскад по
// внешним ключам не используется: PRAGMA foreign_keys действует на соединение,
// и после его пересоздания пулом каскад молча перестал бы работать.
func (s *Store) PurgeProto(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM comment_replies WHERE comment_id IN (SELECT id FROM comments WHERE proto_id = ?)`,
		`DELETE FROM comments WHERE proto_id = ?`,
		`DELETE FROM versions WHERE proto_id = ?`,
		`DELETE FROM branches WHERE proto_id = ?`,
		`DELETE FROM user_access WHERE proto_id = ?`,
		`DELETE FROM api_tokens WHERE proto_id = ?`,
		`DELETE FROM protos WHERE id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ── versions ─────────────────────────────────────────────────

type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

type publishTarget struct {
	Parent    int
	NewBranch bool
}

// resolvePublish решает, от какой версии отойдёт публикация в ветку branch. from == 0 —
// «не указан». Зовётся дважды: до распаковки бандла, чтобы отказать без побочных эффектов,
// и внутри транзакции CreateVersion, где решение окончательное.
//
// userID — пользователь с личным токеном, пусто у владельца. Пользователю открыты только его
// ветки: новая, которую заведёт эта публикация, или заведённая им раньше.
func resolvePublish(q rowQuerier, protoID, branch string, from int, userID string) (publishTarget, error) {
	var n int
	if userID != "" {
		// Право сверяется и здесь, внутри транзакции публикации: между проверкой токена и
		// этим местом принимается и распаковывается бандл, право за это время могли снять.
		if err := q.QueryRow(`SELECT COUNT(*) FROM user_access a JOIN users u ON u.id = a.user_id
			WHERE a.user_id = ? AND a.proto_id = ? AND a.can_publish = 1 AND u.disabled = 0`, userID, protoID).Scan(&n); err != nil {
			return publishTarget{}, err
		}
		if n == 0 {
			return publishTarget{}, &inputError{forbidden: true, msg: "права публиковать версии этого прототипа больше нет"}
		}
		if branch == mainBranch {
			return publishTarget{}, &inputError{forbidden: true, msg: "manifest: ветка main принадлежит владельцу прототипа: " +
				"укажи в branch свою ветку, а для новой ветки ещё и from"}
		}
	}
	if from != 0 {
		if err := q.QueryRow(`SELECT COUNT(*) FROM versions WHERE proto_id = ? AND n = ?`, protoID, from).Scan(&n); err != nil {
			return publishTarget{}, err
		}
		if n == 0 {
			return publishTarget{}, &inputError{msg: fmt.Sprintf("manifest: from: версии v%d нет", from)}
		}
	}
	var base sql.NullInt64
	var owner sql.NullString
	err := q.QueryRow(`SELECT base, user_id FROM branches WHERE proto_id = ? AND name = ?`, protoID, branch).Scan(&base, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		if from == 0 {
			return publishTarget{}, &inputError{msg: fmt.Sprintf(
				"manifest: ветки «%s» нет: для новой ветки укажи from — версию, от которой она отходит", branch)}
		}
		return publishTarget{Parent: from, NewBranch: true}, nil
	}
	if err != nil {
		return publishTarget{}, err
	}
	if userID != "" && owner.String != userID {
		return publishTarget{}, &inputError{forbidden: true, msg: fmt.Sprintf(
			"manifest: ветка «%s» не твоя: начни свою — другое имя в branch и from с версией, от которой она отходит", branch)}
	}
	var parent int
	if err := q.QueryRow(`SELECT COALESCE(MAX(n), 0) FROM versions WHERE proto_id = ? AND branch = ?`,
		protoID, branch).Scan(&parent); err != nil {
		return publishTarget{}, err
	}
	if parent == 0 {
		parent = int(base.Int64)
	}
	if from != 0 && from != parent && userID != "" {
		// Пользователь правит скачанные файлы: совет владельцу «убери from» положил бы их
		// поверх головы, которой у него нет.
		return publishTarget{}, &inputError{conflict: true, msg: fmt.Sprintf(
			"manifest: from=v%d, но в ветке «%s» уже есть v%d: скачай v%d, перенеси правки в неё и укажи from=%d, "+
				"либо возьми для своей линии другое имя ветки", from, branch, parent, parent, parent)}
	}
	if from != 0 && from != parent {
		return publishTarget{}, &inputError{conflict: true, msg: fmt.Sprintf(
			"manifest: from=v%d, но версия в ветке «%s» отойдёт от v%d: убери from или укажи %d", from, branch, parent, parent)}
	}
	return publishTarget{Parent: parent}, nil
}

func (s *Store) ResolvePublish(protoID, branch string, from int, userID string) (publishTarget, error) {
	return resolvePublish(s.db, protoID, branch, from, userID)
}

// CreateVersion резервирует сквозной номер версии, решает, от чего она отходит, и при
// необходимости заводит ветку — одной транзакцией; заполняет v.N и v.Parent. У стора одно
// соединение, поэтому транзакция сериализует публикации: два запроса не получат один номер и
// не отойдут от одной головы. Внутри все запросы идут через tx — вызов через s.db встал бы
// навсегда. UNIQUE(proto_id, n) — вторая линия защиты.
func (s *Store) CreateVersion(v *Version, from int) error {
	manifestJSON, err := json.Marshal(v.Manifest)
	if err != nil {
		return err
	}
	if v.Branch == "" {
		v.Branch = mainBranch
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	target, err := resolvePublish(tx, v.ProtoID, v.Branch, from, v.UserID)
	if err != nil {
		return err
	}
	created := v.CreatedAt.Format(time.RFC3339)
	if target.NewBranch {
		if _, err := tx.Exec(`INSERT INTO branches (proto_id, name, base, created_at, user_id) VALUES (?,?,?,?,?)`,
			v.ProtoID, v.Branch, target.Parent, created, nullString(v.UserID)); err != nil {
			return err
		}
	}
	var n int
	if err := tx.QueryRow(`
		INSERT INTO versions (proto_id, n, manifest, note, created_at, branch, parent, user_id, author)
		SELECT ?, COALESCE(MAX(n), 0) + 1, ?, ?, ?, ?, ?, ?, ?
		FROM versions WHERE proto_id = ?
		RETURNING n`,
		v.ProtoID, string(manifestJSON), v.Note, created, v.Branch, nullInt(target.Parent),
		nullString(v.UserID), v.Author, v.ProtoID).Scan(&n); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	v.N, v.Parent = n, target.Parent
	return nil
}

var errBranchTaken = errors.New("branch taken")

// CreateBranch заводит пустую ветку от версии base.
func (s *Store) CreateBranch(protoID, name string, base int, at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM versions WHERE proto_id = ? AND n = ?`, protoID, base).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errNotFound
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM branches WHERE proto_id = ? AND name = ?`, protoID, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return errBranchTaken
	}
	if _, err := tx.Exec(`INSERT INTO branches (proto_id, name, base, created_at) VALUES (?,?,?,?)`,
		protoID, name, base, at.Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// Branches — ветки прототипа: main первой, остальные по дате создания, затем по имени.
func (s *Store) Branches(protoID string) ([]Branch, error) {
	rows, err := s.db.Query(`SELECT b.name, COALESCE(b.base, 0), b.created_at,
		(SELECT COALESCE(MAX(v.n), 0) FROM versions v WHERE v.proto_id = b.proto_id AND v.branch = b.name),
		COALESCE(b.user_id, ''), COALESCE(u.login, '')
		FROM branches b LEFT JOIN users u ON u.id = b.user_id WHERE b.proto_id = ?
		ORDER BY b.name != 'main', b.created_at, b.name`, protoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Branch{}
	for rows.Next() {
		var b Branch
		var created string
		if err := rows.Scan(&b.Name, &b.Base, &created, &b.Head, &b.UserID, &b.Owner); err != nil {
			return nil, err
		}
		b.CreatedAt, _ = time.Parse(time.RFC3339, created)
		out = append(out, b)
	}
	return out, rows.Err()
}

// DeleteVersion — откат резервации версии, если распаковка бандла или
// последующая запись прото не удались.
func (s *Store) DeleteVersion(protoID string, n int) error {
	_, err := s.db.Exec(`DELETE FROM versions WHERE proto_id = ? AND n = ?`, protoID, n)
	return err
}

const versionCols = `proto_id, n, manifest, note, created_at, branch, COALESCE(parent, 0),
	COALESCE(user_id, ''), author, COALESCE((SELECT login FROM users WHERE users.id = versions.user_id), '')`

func scanVersion(sc interface{ Scan(...any) error }) (Version, error) {
	var v Version
	var manifest, created string
	if err := sc.Scan(&v.ProtoID, &v.N, &manifest, &v.Note, &created, &v.Branch, &v.Parent,
		&v.UserID, &v.Author, &v.AuthorLogin); err != nil {
		return v, err
	}
	_ = json.Unmarshal([]byte(manifest), &v.Manifest)
	v.CreatedAt, _ = time.Parse(time.RFC3339, created)
	return v, nil
}

func (s *Store) Versions(protoID string) ([]Version, error) {
	rows, err := s.db.Query(`SELECT `+versionCols+` FROM versions
		WHERE proto_id = ? ORDER BY n`, protoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) Version(protoID string, n int) (Version, error) {
	row := s.db.QueryRow(`SELECT `+versionCols+` FROM versions
		WHERE proto_id = ? AND n = ?`, protoID, n)
	v, err := scanVersion(row)
	if errors.Is(err, sql.ErrNoRows) {
		return v, errNotFound
	}
	return v, err
}

// HeadVersion — последняя версия ветки; errNotFound у пустой и у неизвестной ветки.
func (s *Store) HeadVersion(protoID, branch string) (Version, error) {
	row := s.db.QueryRow(`SELECT `+versionCols+` FROM versions
		WHERE proto_id = ? AND branch = ? ORDER BY n DESC LIMIT 1`, protoID, branch)
	v, err := scanVersion(row)
	if errors.Is(err, sql.ErrNoRows) {
		return v, errNotFound
	}
	return v, err
}

// ── comments ─────────────────────────────────────────────────

// Логин берётся из users на чтении, а не хранится на комментарии: после удаления
// пользователя комментарий остаётся с именем автора, но уже без учётной записи.
const commentCols = `c.id, c.proto_id, c.version, c.screen, c.x, c.y, c.anchor, c.text, c.author, c.status, c.reply, c.n, c.created_at, c.resolved_at, c.target, COALESCE(c.user_id, ''), COALESCE(u.login, '')`

const commentFrom = ` FROM comments c LEFT JOIN users u ON u.id = c.user_id`

func scanComment(sc interface{ Scan(...any) error }) (Comment, error) {
	var c Comment
	var created string
	var resolved sql.NullString
	var target string
	err := sc.Scan(&c.ID, &c.ProtoID, &c.Version, &c.Screen, &c.X, &c.Y, &c.Anchor,
		&c.Text, &c.Author, &c.Status, &c.Reply, &c.N, &created, &resolved, &target, &c.UserID, &c.UserLogin)
	if err != nil {
		return c, err
	}
	if target != "" {
		var t CommentTarget
		if json.Unmarshal([]byte(target), &t) == nil {
			c.Target = &t
		}
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339, created)
	if resolved.Valid && resolved.String != "" {
		if t, err := time.Parse(time.RFC3339, resolved.String); err == nil {
			c.ResolvedAt = &t
		}
	}
	return c, nil
}

// CreateComment нумерует метку одним атомарным запросом (INSERT … SELECT
// COALESCE(MAX(n),0)+1 … RETURNING n), а не отдельными SELECT+INSERT —
// иначе два комментария, отправленные одновременно, могли получить один и
// тот же номер. UNIQUE(proto_id, n) — вторая линия защиты.
func (s *Store) CreateComment(c *Comment) error {
	var target string
	if c.Target != nil {
		raw, err := json.Marshal(c.Target)
		if err != nil {
			return err
		}
		target = string(raw)
	}
	row := s.db.QueryRow(`
		INSERT INTO comments (id, proto_id, version, screen, x, y, anchor, text, author, status, reply, n, created_at, resolved_at, target, user_id)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(MAX(n), 0) + 1, ?, ?, ?, ?
		FROM comments WHERE proto_id = ?
		RETURNING n`,
		c.ID, c.ProtoID, c.Version, c.Screen, c.X, c.Y, c.Anchor, c.Text, c.Author,
		c.Status, c.Reply, c.CreatedAt.Format(time.RFC3339), nullTime(c.ResolvedAt),
		target, nullString(c.UserID), c.ProtoID)
	return row.Scan(&c.N)
}

func (s *Store) Comment(id string) (Comment, error) {
	row := s.db.QueryRow(`SELECT `+commentCols+commentFrom+` WHERE c.id = ?`, id)
	c, err := scanComment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errNotFound
	}
	if err != nil {
		return c, err
	}
	replies, err := s.repliesForComments([]string{c.ID})
	if err != nil {
		return c, err
	}
	c.Replies = replies[c.ID]
	return c, nil
}

func (s *Store) CreateCommentReply(r *CommentReply) error {
	_, err := s.db.Exec(
		`INSERT INTO comment_replies (id, comment_id, author, text, user_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.ID, r.CommentID, r.Author, r.Text, nullString(r.UserID), r.CreatedAt.Format(time.RFC3339),
	)
	return err
}

func (s *Store) repliesForComments(ids []string) (map[string][]CommentReply, error) {
	out := map[string][]CommentReply{}
	if len(ids) == 0 {
		return out, nil
	}
	marks := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		marks[i] = "?"
		args[i] = id
	}
	q := `SELECT cr.id, cr.comment_id, cr.author, cr.text, cr.created_at,
		COALESCE(cr.user_id, ''), COALESCE(u.login, '')
		FROM comment_replies cr LEFT JOIN users u ON u.id = cr.user_id
		WHERE cr.comment_id IN (` + strings.Join(marks, ",") + `)
		ORDER BY cr.created_at, cr.rowid`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r CommentReply
		var created string
		if err := rows.Scan(&r.ID, &r.CommentID, &r.Author, &r.Text, &created, &r.UserID, &r.UserLogin); err != nil {
			return nil, err
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339, created)
		out[r.CommentID] = append(out[r.CommentID], r)
	}
	return out, rows.Err()
}

type CommentFilter struct {
	Status  string // open|resolved|all|""(=all)
	Version int    // 0 = все версии
}

func (s *Store) Comments(protoID string, f CommentFilter) ([]Comment, error) {
	q := `SELECT ` + commentCols + commentFrom + ` WHERE c.proto_id = ?`
	args := []any{protoID}
	if f.Status != "" && f.Status != "all" {
		q += " AND c.status = ?"
		args = append(args, f.Status)
	}
	if f.Version > 0 {
		q += " AND c.version = ?"
		args = append(args, f.Version)
	}
	q += " ORDER BY c.n"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Comment
	var ids []string
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
		ids = append(ids, c.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	replies, err := s.repliesForComments(ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Replies = replies[out[i].ID]
	}
	return out, nil
}

func (s *Store) OpenCommentCount(protoID string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM comments WHERE proto_id = ? AND status = 'open'`, protoID).Scan(&n)
	return n, err
}

func (s *Store) OpenCommentsByVersion(protoID string) (map[int]int, error) {
	rows, err := s.db.Query(`SELECT version, COUNT(*) FROM comments
		WHERE proto_id = ? AND status = 'open' GROUP BY version`, protoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var v, n int
		if err := rows.Scan(&v, &n); err != nil {
			return nil, err
		}
		out[v] = n
	}
	return out, rows.Err()
}

func (s *Store) OpenCommentTotal() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM comments WHERE status = 'open'`).Scan(&n)
	return n, err
}

func (s *Store) ResolveComment(id, reply string, resolvedAt time.Time) error {
	res, err := s.db.Exec(`UPDATE comments SET status = 'resolved', reply = ?, resolved_at = ? WHERE id = ?`,
		reply, resolvedAt.Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Format(time.RFC3339)
}

func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
