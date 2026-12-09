package server

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func randomBase32(nbytes int) string {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return strings.ToLower(strconv.FormatInt(time.Now().UnixNano(), 36))
	}
	return strings.ToLower(b32.EncodeToString(b))
}

// newID — внутренний id строки (proto, версии сюда не нужен: у них составной ключ).
func newID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b)
}

// newToken — capability-токен прототипа: 16 случайных байт, base32 в нижнем регистре без паддинга.
func newToken() string { return randomBase32(16) }

// newCommentID — короткий id метки в ссылках вида #c-{id}.
func newCommentID() string { return randomBase32(5) }
