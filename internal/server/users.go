package server

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// User — учётная запись ревьюера. Заводит её владелец в админке; именем подписываются
// комментарии, логином и паролем ревьюер входит на /login.
type User struct {
	ID, Login, Name, PasswordHash string
	Disabled                      bool
	CreatedAt                     time.Time
	LastLoginAt                   *time.Time
}

const (
	// Без похожих знаков (0/O, 1/l/I): пароль диктуют и перепечатывают с экрана.
	passwordAlphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	passwordLength   = 16
	sessionCookie    = "proto_session"
	sessionTTL       = 30 * 24 * time.Hour

	// Личный токен API: выдаётся вместе с промптом для агента и действует на один прототип.
	// Префикс нужен, чтобы строку узнали сканеры секретов и глаз, если она попадёт в лог.
	apiTokenPrefix = "proto_"
	apiTokenTTL    = 30 * 24 * time.Hour

	passwordHashPrefix = "pbkdf2-sha256"
	passwordSaltBytes  = 16
	passwordKeyBytes   = 32
)

// passwordIterations — переменная, а не константа: тесты опускают её, иначе каждый вход
// в тесте стоил бы сотни миллисекунд. Число итераций записано в самой строке хеша,
// так что старые хеши проверяются со своим значением.
var passwordIterations = 600_000

var loginRe = regexp.MustCompile(`^[a-z0-9._-]{3,32}$`)

func generatePassword() string {
	// Байты выше кратной алфавиту границы отбрасываются: остаток от деления сместил бы
	// распределение в пользу первых знаков алфавита.
	limit := byte(256 - 256%len(passwordAlphabet))
	out := make([]byte, 0, passwordLength)
	buf := make([]byte, passwordLength*2)
	for len(out) < passwordLength {
		if _, err := rand.Read(buf); err != nil {
			panic("crypto/rand: " + err.Error())
		}
		for _, b := range buf {
			if b < limit && len(out) < passwordLength {
				out = append(out, passwordAlphabet[int(b)%len(passwordAlphabet)])
			}
		}
	}
	return string(out)
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, passwordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordIterations, passwordKeyBytes)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s$%d$%s$%s", passwordHashPrefix, passwordIterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != passwordHashPrefix {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 || iter > 10_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func validUserName(s string) bool {
	n := utf8.RuneCountInString(s)
	if n < 1 || n > 80 {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func newSessionToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, sessionHash(token)
}

func newAPIToken() (token, hash string) {
	raw, _ := newSessionToken()
	token = apiTokenPrefix + raw
	return token, sessionHash(token)
}

// sessionHash — в базе лежит только хеш токена: утёкший файл базы не даёт войти.
func sessionHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// safeNext пропускает только локальный путь этого сервиса: иначе ссылка на вход
// с чужим next уводила бы ревьюера на посторонний сайт сразу после ввода пароля.
func safeNext(raw string) string {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, `\`) {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return raw
}

// cookieSecure смотрит на схему BASE_URL: за Traefik приложение видит http.
func (a *App) cookieSecure() bool {
	return strings.HasPrefix(a.cfg.BaseURL, "https://")
}

func (a *App) currentUser(r *http.Request) (User, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return User{}, false
	}
	u, err := a.st.SessionUser(sessionHash(c.Value), time.Now().UTC())
	if err != nil {
		return User{}, false
	}
	return u, true
}

func (a *App) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: int(sessionTTL / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.cookieSecure(),
	})
}

func (a *App) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.cookieSecure(),
	})
}
