package server

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

var errLoginTaken = errors.New("login taken")

type UserStat struct {
	User
	AccessCount  int // только живые прототипы
	CommentCount int
}

const userCols = `id, login, name, password_hash, disabled, created_at, last_login_at`

func scanUser(sc interface{ Scan(...any) error }, extra ...any) (User, error) {
	var u User
	var disabled int
	var created string
	var lastLogin sql.NullString
	dest := append([]any{&u.ID, &u.Login, &u.Name, &u.PasswordHash, &disabled, &created, &lastLogin}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return u, err
	}
	u.Disabled = disabled != 0
	u.CreatedAt, _ = time.Parse(time.RFC3339, created)
	if lastLogin.Valid && lastLogin.String != "" {
		if t, err := time.Parse(time.RFC3339, lastLogin.String); err == nil {
			u.LastLoginAt = &t
		}
	}
	return u, nil
}

// insertAccess открывает пользователю прототипы protoIDs; publishIDs — те из них, куда он
// ещё и публикует версии.
func insertAccess(tx *sql.Tx, userID string, protoIDs, publishIDs []string) error {
	for _, pid := range protoIDs {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO user_access (user_id, proto_id, can_publish) VALUES (?, ?, ?)`,
			userID, pid, boolInt(slices.Contains(publishIDs, pid))); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateUser(u *User, protoIDs, publishIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO users (id, login, name, password_hash, disabled, created_at) VALUES (?,?,?,?,?,?)`,
		u.ID, u.Login, u.Name, u.PasswordHash, boolInt(u.Disabled), u.CreatedAt.UTC().Format(time.RFC3339))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: users.login") {
			return errLoginTaken
		}
		return err
	}
	if err := insertAccess(tx, u.ID, protoIDs, publishIDs); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) User(id string) (User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return u, errNotFound
	}
	return u, err
}

func (s *Store) UserByLogin(login string) (User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE login = ?`, login))
	if errors.Is(err, sql.ErrNoRows) {
		return u, errNotFound
	}
	return u, err
}

func (s *Store) Users() ([]UserStat, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + `,
		(SELECT COUNT(*) FROM user_access a JOIN protos p ON p.id = a.proto_id
		   WHERE a.user_id = users.id AND p.archived = 0),
		(SELECT COUNT(*) FROM comments c WHERE c.user_id = users.id)
		FROM users ORDER BY created_at, login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserStat
	for rows.Next() {
		var st UserStat
		u, err := scanUser(rows, &st.AccessCount, &st.CommentCount)
		if err != nil {
			return nil, err
		}
		st.User = u
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) UserAccess(userID string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT proto_id FROM user_access WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// AllUserAccess — доступы всех пользователей одним запросом: user_id → множество proto_id.
// view — открытые прототипы, publish — те из них, куда пользователь публикует версии.
func (s *Store) AllUserAccess() (view, publish map[string]map[string]bool, err error) {
	rows, err := s.db.Query(`SELECT user_id, proto_id, can_publish FROM user_access`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	view, publish = map[string]map[string]bool{}, map[string]map[string]bool{}
	for rows.Next() {
		var userID, protoID string
		var canPublish int
		if err := rows.Scan(&userID, &protoID, &canPublish); err != nil {
			return nil, nil, err
		}
		if view[userID] == nil {
			view[userID], publish[userID] = map[string]bool{}, map[string]bool{}
		}
		view[userID][protoID] = true
		if canPublish != 0 {
			publish[userID][protoID] = true
		}
	}
	return view, publish, rows.Err()
}

// UpdateUser меняет имя и заменяет доступы среди живых прототипов. Доступ к архивному
// прототипу в форме не показан, поэтому и не снимается: вернётся из архива — вернётся и доступ.
func (s *Store) UpdateUser(id, name string, protoIDs, publishIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	if _, err := tx.Exec(`DELETE FROM user_access WHERE user_id = ?
		AND proto_id NOT IN (SELECT id FROM protos WHERE archived = 1)`, id); err != nil {
		return err
	}
	if err := insertAccess(tx, id, protoIDs, publishIDs); err != nil {
		return err
	}
	// Снятое право гасит и выданные токены: возвращённое позже, оно не должно оживить
	// промпт, скопированный до этого.
	if _, err := tx.Exec(`DELETE FROM api_tokens WHERE user_id = ? AND proto_id NOT IN
		(SELECT proto_id FROM user_access WHERE user_id = ? AND can_publish = 1)`, id, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetUserPassword заодно гасит сессии и токены API: сброс пароля нужен как раз тогда, когда
// прежний мог попасть не в те руки.
func (s *Store) SetUserPassword(id, hash string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	if err := revokeUser(tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// revokeUser гасит всё, чем пользователь подтверждает себя без пароля: сессии браузера
// и личные токены API.
func revokeUser(tx *sql.Tx, id string) error {
	for _, q := range []string{
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM api_tokens WHERE user_id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SetUserDisabled(id string, disabled bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET disabled = ? WHERE id = ?`, boolInt(disabled), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	if disabled {
		if err := revokeUser(tx, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteUser оставляет комментарии и версии с именем автора, но отвязывает их от учётной
// записи: освободившийся логин, выданный другому человеку, не должен приписать ему чужое.
// Ветки пользователя после этого продолжает только владелец.
func (s *Store) DeleteUser(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM api_tokens WHERE user_id = ?`,
		`DELETE FROM user_access WHERE user_id = ?`,
		`UPDATE comments SET user_id = NULL WHERE user_id = ?`,
		`UPDATE versions SET user_id = NULL WHERE user_id = ?`,
		`UPDATE branches SET user_id = NULL WHERE user_id = ?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return tx.Commit()
}

func (s *Store) CreateSession(tokenHash, userID string, now, expires time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?,?,?,?)`,
		tokenHash, userID, now.UTC().Format(time.RFC3339), expires.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// SessionUser сравнивает срок строками RFC 3339, поэтому обе стороны обязаны быть в UTC.
func (s *Store) SessionUser(tokenHash string, now time.Time) (User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT u.id, u.login, u.name, u.password_hash, u.disabled, u.created_at, u.last_login_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND u.disabled = 0`,
		tokenHash, now.UTC().Format(time.RFC3339)))
	if errors.Is(err, sql.ErrNoRows) {
		return u, errNotFound
	}
	return u, err
}

func (s *Store) DeleteSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *Store) CanPublish(userID, protoID string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM user_access WHERE user_id = ? AND proto_id = ? AND can_publish = 1`,
		userID, protoID).Scan(&n)
	return n > 0, err
}

func (s *Store) CreateAPIToken(tokenHash, userID, protoID string, now, expires time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM api_tokens WHERE expires_at <= ?`, now.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO api_tokens (token_hash, user_id, proto_id, created_at, expires_at) VALUES (?,?,?,?,?)`,
		tokenHash, userID, protoID, now.UTC().Format(time.RFC3339), expires.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// APITokenUser — чей это токен и на какой прототип он выдан. Право публикации сверяется на
// каждом запросе, поэтому снятое право и отключённая учётная запись действуют сразу.
func (s *Store) APITokenUser(tokenHash string, now time.Time) (User, string, error) {
	var protoID string
	u, err := scanUser(s.db.QueryRow(`SELECT u.id, u.login, u.name, u.password_hash, u.disabled, u.created_at, u.last_login_at, t.proto_id
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		JOIN user_access a ON a.user_id = t.user_id AND a.proto_id = t.proto_id
		WHERE t.token_hash = ? AND t.expires_at > ? AND u.disabled = 0 AND a.can_publish = 1`,
		tokenHash, now.UTC().Format(time.RFC3339)), &protoID)
	if errors.Is(err, sql.ErrNoRows) {
		return u, "", errNotFound
	}
	return u, protoID, err
}

func (s *Store) TouchLogin(id string, at time.Time) error {
	_, err := s.db.Exec(`UPDATE users SET last_login_at = ? WHERE id = ?`, at.UTC().Format(time.RFC3339), id)
	return err
}

// UserProto — прототип в списке ревьюера вместе с тем, что показывает строка списка.
type UserProto struct {
	Proto
	Latest       int // 0, если версий нет
	OpenComments int
}

func (s *Store) UserProtos(userID string) ([]UserProto, error) {
	rows, err := s.db.Query(`SELECT p.id, p.slug, p.project, p.title, p.platform, p.token, p.theme_color,
		p.created_at, p.updated_at, p.archived,
		(SELECT COALESCE(MAX(v.n), 0) FROM versions v WHERE v.proto_id = p.id AND v.branch = 'main'),
		(SELECT COUNT(*) FROM comments c WHERE c.proto_id = p.id AND c.status = 'open')
		FROM protos p JOIN user_access a ON a.proto_id = p.id
		WHERE a.user_id = ? AND p.archived = 0 ORDER BY p.updated_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserProto
	for rows.Next() {
		var up UserProto
		p, err := scanProto(rows, &up.Latest, &up.OpenComments)
		if err != nil {
			return nil, err
		}
		up.Proto = p
		out = append(out, up)
	}
	return out, rows.Err()
}
