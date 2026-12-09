package server

import (
	"strings"
	"sync"
	"time"
)

// rateLimiter — простое окно фиксированного размера в памяти на процесс.
// Для одного маленького сервиса без реплик достаточно, к внешнему стору
// не ходим. Используется и для IP, и для токена прототипа — с разными
// лимитами и окнами.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string][]time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	l := &rateLimiter{limit: limit, window: window, hits: map[string][]time.Time{}}
	go l.sweepLoop()
	return l
}

// Allow регистрирует попытку для ключа и возвращает false, если лимит
// за последнее окно исчерпан.
func (l *rateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	cut := now.Add(-l.window)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	return true
}

// sweepLoop чистит ключи без попаданий в окне — иначе карта растёт вечно,
// по записи на каждый когда-либо заходивший IP или токен.
func (l *rateLimiter) sweepLoop() {
	t := time.NewTicker(l.window)
	defer t.Stop()
	for range t.C {
		l.sweep()
	}
}

func (l *rateLimiter) sweep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := time.Now().Add(-l.window)
	for k, hits := range l.hits {
		kept := hits[:0]
		for _, t := range hits {
			if t.After(cut) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(l.hits, k)
		} else {
			l.hits[k] = kept
		}
	}
}

// clientIP — Traefik всегда дописывает реальный адрес клиента последним
// хопом X-Forwarded-For; более ранние значения мог подставить сам клиент,
// им не доверяем. Откат на RemoteAddr, если заголовка нет вовсе.
func clientIP(remoteAddr, xff string) string {
	if xff != "" {
		parts := strings.Split(xff, ",")
		if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
			return last
		}
	}
	if i := strings.LastIndexByte(remoteAddr, ':'); i >= 0 {
		return remoteAddr[:i]
	}
	return remoteAddr
}
