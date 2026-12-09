package server

import (
	"database/sql"
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := openStore(t.TempDir() + "/proto.db")
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newTestProto(t *testing.T, st *Store, slug string) Proto {
	t.Helper()
	now := time.Now().UTC()
	p := Proto{
		ID: newID(), Slug: slug, Project: "p", Title: "t", Platform: PlatformWeb,
		Token: newToken(), CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateProto(&p); err != nil {
		t.Fatalf("CreateProto: %v", err)
	}
	return p
}

// TestCreateCommentConcurrentDistinctN бьёт в CreateComment из многих горутин
// одновременно — до перехода на атомарный INSERT…SELECT…RETURNING два
// комментария, отправленные одновременно, могли получить одинаковый n.
func TestCreateCommentConcurrentDistinctN(t *testing.T) {
	st := newTestStore(t)
	proto := newTestProto(t, st, "concurrent-comments")

	const workers = 25
	var wg sync.WaitGroup
	ns := make([]int, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := Comment{
				ID: newCommentID(), ProtoID: proto.ID, Version: 1, Screen: "home",
				X: 0.1, Y: 1, Anchor: AnchorContent, Text: "t", Author: "a",
				Status: CommentOpen, CreatedAt: time.Now().UTC(),
			}
			errs[i] = st.CreateComment(&c)
			ns[i] = c.N
		}(i)
	}
	wg.Wait()

	assertDistinct1ToN(t, "n", workers, ns, errs)
}

// TestCreateVersionConcurrentDistinctN — тот же сценарий для версий: гонка
// перед фиксом могла отдать два аплоада с одинаковым n и один из них терял
// файлы второго при os.Rename в один и тот же versionDir.
func TestCreateVersionConcurrentDistinctN(t *testing.T) {
	st := newTestStore(t)
	proto := newTestProto(t, st, "concurrent-versions")

	const workers = 25
	var wg sync.WaitGroup
	ns := make([]int, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := Version{
				ProtoID: proto.ID,
				Manifest: Manifest{
					Project: "p", Title: "t", Platform: PlatformWeb, Start: "home",
					Screens: []ManifestScreen{{ID: "home", Title: "Home"}},
				},
				CreatedAt: time.Now().UTC(),
			}
			errs[i] = st.CreateVersion(&v, 0)
			ns[i] = v.N
		}(i)
	}
	wg.Wait()

	assertDistinct1ToN(t, "n", workers, ns, errs)
}

func assertDistinct1ToN(t *testing.T, label string, workers int, ns []int, errs []error) {
	t.Helper()
	seen := make(map[int]bool, workers)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		if seen[ns[i]] {
			t.Fatalf("duplicate %s=%d across concurrent inserts: %v", label, ns[i], ns)
		}
		seen[ns[i]] = true
	}
	for n := 1; n <= workers; n++ {
		if !seen[n] {
			t.Fatalf("missing %s=%d, got %v", label, n, ns)
		}
	}
}

// Схема до привязки к элементу: с такой базой сервис работает на проде.
const oldCommentsSchema = `
CREATE TABLE protos (
  id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, project TEXT NOT NULL DEFAULT '',
  title TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT 'web', token TEXT NOT NULL UNIQUE,
  theme_color TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  archived INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE comments (
  id TEXT PRIMARY KEY, proto_id TEXT NOT NULL REFERENCES protos(id) ON DELETE CASCADE,
  version INTEGER NOT NULL, screen TEXT NOT NULL, x REAL NOT NULL, y REAL NOT NULL,
  anchor TEXT NOT NULL DEFAULT 'content', text TEXT NOT NULL, author TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open', reply TEXT NOT NULL DEFAULT '', n INTEGER NOT NULL,
  created_at TEXT NOT NULL, resolved_at TEXT
);
INSERT INTO protos VALUES ('p1','old','demo','Old','web','tok','','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',0);
INSERT INTO comments VALUES ('c1','p1',1,'profile',0.62,410,'fixed','пин уехал','Илья','open','',1,'2026-01-02T00:00:00Z',NULL);
`

func TestOpenStoreMigratesOldCommentsSchema(t *testing.T) {
	path := t.TempDir() + "/proto.db"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldCommentsSchema); err != nil {
		t.Fatalf("old schema: %v", err)
	}
	db.Close()

	for round := 1; round <= 2; round++ {
		st, err := openStore(path)
		if err != nil {
			t.Fatalf("open %d: %v", round, err)
		}
		var cols int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('comments') WHERE name = 'target'`).Scan(&cols); err != nil || cols != 1 {
			t.Fatalf("open %d: target column count=%d err=%v", round, cols, err)
		}
		got, err := st.Comments("p1", CommentFilter{})
		if err != nil || len(got) != round {
			t.Fatalf("open %d: comments=%d err=%v", round, len(got), err)
		}
		old := got[0]
		if old.Text != "пин уехал" || old.X != 0.62 || old.Y != 410 || old.Anchor != AnchorFixed || old.Author != "Илья" || old.Target != nil {
			t.Fatalf("open %d: old comment changed: %+v", round, old)
		}
		if round == 1 {
			c := Comment{
				ID: "c2", ProtoID: "p1", Version: 1, Screen: "profile", X: 0.5, Y: 1, Anchor: AnchorFixed,
				Text: "t", Author: "a", Status: CommentOpen,
				Target: &CommentTarget{
					Locator: TargetLocator{V: 1, Path: "div:nth-of-type(1)", Tag: "button", Text: "Сменить пароль"},
					FX:      0.5, FY: 0.5, Element: TargetElement{Tag: "button", Text: "Сменить пароль"},
				},
			}
			if err := st.CreateComment(&c); err != nil {
				t.Fatalf("create on migrated db: %v", err)
			}
		} else if got[1].Target == nil || got[1].Target.Locator.Path != "div:nth-of-type(1)" || got[1].Target.Element.Text != "Сменить пароль" {
			t.Fatalf("target lost after reopen: %+v", got[1])
		}
		st.Close()
	}
}

// База до появления пользователей: comments уже с target, но без user_id, таблиц users,
// user_access и sessions нет. Индекс по user_id в общей схеме уронил бы запуск на такой базе.
func TestOpenStoreMigratesUsersSchema(t *testing.T) {
	path := t.TempDir() + "/proto.db"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldCommentsSchema + `ALTER TABLE comments ADD COLUMN target TEXT NOT NULL DEFAULT '';
		CREATE TABLE versions (
		  proto_id TEXT NOT NULL REFERENCES protos(id) ON DELETE CASCADE, n INTEGER NOT NULL,
		  manifest TEXT NOT NULL, note TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
		  PRIMARY KEY (proto_id, n)
		);
		INSERT INTO versions VALUES ('p1', 1, '{}', '', '2026-07-01T10:00:00Z');`); err != nil {
		t.Fatalf("old schema: %v", err)
	}
	db.Close()

	for round := 1; round <= 2; round++ {
		st, err := openStore(path)
		if err != nil {
			t.Fatalf("open %d: %v", round, err)
		}
		var tables, cols, versions int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('users', 'user_access', 'sessions')`).Scan(&tables); err != nil || tables != 3 {
			t.Fatalf("open %d: user tables=%d err=%v", round, tables, err)
		}
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('comments') WHERE name = 'user_id'`).Scan(&cols); err != nil || cols != 1 {
			t.Fatalf("open %d: user_id column count=%d err=%v", round, cols, err)
		}
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM versions`).Scan(&versions); err != nil || versions != 1 {
			t.Fatalf("open %d: versions=%d err=%v", round, versions, err)
		}
		if p, err := st.ProtoBySlug("old"); err != nil || p.ID != "p1" {
			t.Fatalf("open %d: proto %+v err=%v", round, p, err)
		}
		got, err := st.Comments("p1", CommentFilter{})
		if err != nil || len(got) != round {
			t.Fatalf("open %d: comments=%d err=%v", round, len(got), err)
		}
		old := got[0]
		if old.Text != "пин уехал" || old.Author != "Илья" || old.X != 0.62 || old.Y != 410 || old.UserID != "" || old.UserLogin != "" {
			t.Fatalf("open %d: old comment changed: %+v", round, old)
		}
		if round == 1 {
			now := time.Now().UTC()
			u := User{ID: "u1", Login: "anna", Name: "Анна", PasswordHash: "h", CreatedAt: now}
			if err := st.CreateUser(&u, []string{"p1"}, nil); err != nil {
				t.Fatalf("create user on migrated db: %v", err)
			}
			c := Comment{
				ID: "c2", ProtoID: "p1", Version: 1, Screen: "profile", X: 0.5, Y: 1, Anchor: AnchorContent,
				Text: "t", Author: "Анна", Status: CommentOpen, CreatedAt: now, UserID: "u1",
			}
			if err := st.CreateComment(&c); err != nil {
				t.Fatalf("create comment on migrated db: %v", err)
			}
		} else if got[1].UserLogin != "anna" {
			t.Fatalf("user reference lost after reopen: %+v", got[1])
		}
		st.Close()
	}
}
