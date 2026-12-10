package server

import "time"

// Proto — карточка прототипа: за одним slug/token может стоять несколько версий.
type Proto struct {
	ID         string
	Slug       string
	Project    string
	Title      string
	Platform   string // mobile|web
	Token      string
	ThemeColor string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	Archived   bool
}

// Version — неизменяемый снимок содержимого: файлы лежат в DATA_DIR/protos/{slug}/v{n}/.
type Version struct {
	ProtoID   string
	N         int
	Manifest  Manifest
	Note      string
	CreatedAt time.Time
	Branch    string
	Parent    int // 0 — первая версия прототипа
	// Кто опубликовал версию личным токеном. У версий владельца все три поля пусты.
	// Имя хранится на версии и переживает удаление учётной записи, логин берётся на чтении.
	UserID      string `json:"-"`
	Author      string `json:",omitempty"`
	AuthorLogin string `json:",omitempty"`
}

const mainBranch = "main"

// Branch — линия версий прототипа. Голова не хранится: это последняя версия с этим именем ветки.
type Branch struct {
	Name string `json:"name"`
	Base int    `json:"base"` // 0 у main
	Head int    `json:"head"` // 0 у пустой ветки
	// Логин пользователя, который завёл ветку своей публикацией: продолжать её может только он
	// и владелец. Пусто у main и у веток владельца.
	Owner     string    `json:"owner,omitempty"`
	UserID    string    `json:"-"`
	CreatedAt time.Time `json:"-"`
}

// Manifest — proto.json, приезжает вместе с бандлом при загрузке версии.
type Manifest struct {
	Slug       string           `json:"slug,omitempty"`
	Project    string           `json:"project"`
	Title      string           `json:"title"`
	Platform   string           `json:"platform"`
	Brand      string           `json:"brand,omitempty"`
	Start      string           `json:"start"`
	ThemeColor string           `json:"theme_color,omitempty"`
	Note       string           `json:"note,omitempty"`
	Screens    []ManifestScreen `json:"screens"`
	// Куда публикуется версия: ветка (пусто — main) и версия, от которой она отходит.
	Branch string `json:"branch,omitempty"`
	From   *int   `json:"from,omitempty"`
}

type ManifestScreen struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func (m Manifest) screenTitle(id string) string {
	for _, s := range m.Screens {
		if s.ID == id {
			return s.Title
		}
	}
	return id
}

const (
	CommentOpen     = "open"
	CommentResolved = "resolved"

	AnchorContent = "content"
	AnchorFixed   = "fixed"
)

// Comment — метка ревьюера на экране конкретной версии.
type Comment struct {
	ID      string  `json:"id"`
	ProtoID string  `json:"proto_id"`
	Version int     `json:"version"`
	Screen  string  `json:"screen"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Anchor  string  `json:"anchor"` // content|fixed, см. protocol.md
	Text    string  `json:"text"`
	Author  string  `json:"author"`
	Status  string  `json:"status"`
	Reply   string  `json:"reply,omitempty"`
	N       int     `json:"n"` // номер метки, порядок создания внутри прототипа, стабильный
	// Привязка к элементу (протокол v2). У комментариев старого формата nil:
	// их метка стоит по x/y/anchor.
	Target     *CommentTarget `json:"target,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
	ResolvedAt *time.Time     `json:"resolved_at,omitempty"`
	// Учётная запись автора. У анонимных комментариев пусто, и user_login в JSON нет.
	UserID    string         `json:"-"`
	UserLogin string         `json:"user_login,omitempty"`
	Replies   []CommentReply `json:"replies,omitempty"`
}

// CommentReply — сообщение в треде обсуждения под пин-комментарием.
type CommentReply struct {
	ID        string    `json:"id"`
	CommentID string    `json:"comment_id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
	UserID    string    `json:"-"`
	UserLogin string    `json:"user_login,omitempty"`
}

// CommentTarget — к какому элементу экрана оставлен комментарий. Собирает слой пинов
// (static/pinlayer.js), сервис только проверяет и хранит.
type CommentTarget struct {
	Locator  TargetLocator  `json:"locator"`
	FX       float64        `json:"fx"` // точка тапа в долях ширины и высоты элемента
	FY       float64        `json:"fy"`
	Element  TargetElement  `json:"element"`
	State    map[string]any `json:"state,omitempty"` // снимок window.proto.state
	Viewport *Viewport      `json:"viewport,omitempty"`
}

// TargetLocator — как найти элемент внутри экрана: стабильный атрибут, структурный путь
// и подпись для проверки, что найден тот же элемент.
type TargetLocator struct {
	V    int    `json:"v"`
	Sel  string `json:"sel,omitempty"`
	Path string `json:"path,omitempty"`
	Tag  string `json:"tag"`
	Text string `json:"text,omitempty"`
}

// TargetElement — описание элемента для человека и агента.
type TargetElement struct {
	Tag  string `json:"tag"`
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`
}

type Viewport struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Element — строка для админки: `button «Сменить пароль»`.
func (c Comment) Element() string {
	if c.Target == nil {
		return ""
	}
	e := c.Target.Element
	d := e.Tag
	if e.Role != "" {
		d += "[role=" + e.Role + "]"
	}
	if e.Text != "" {
		d += " «" + e.Text + "»"
	}
	return d
}

const (
	PlatformMobile = "mobile"
	PlatformWeb    = "web"
)

func validPlatform(p string) bool {
	return p == PlatformMobile || p == PlatformWeb
}

func validAnchor(a string) bool {
	return a == AnchorContent || a == AnchorFixed
}
