package server

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// notifyComment шлёт пуш ревью-команде о новом комментарии.
func (a *App) notifyComment(p Proto, c Comment) {
	a.push(p, fmt.Sprintf("%s · %s: %s", c.Author, c.Screen, truncateRunes(c.Text, 200)),
		fmt.Sprintf("/p/%s?v=%d#/%s", p.Token, c.Version, c.Screen))
}

// notifyReply шлёт пуш ревью-команде о новом ответе в треде комментария.
func (a *App) notifyReply(p Proto, c Comment, r CommentReply) {
	a.push(p, fmt.Sprintf("%s ответил в #%d · %s: %s", r.Author, c.N, c.Screen, truncateRunes(r.Text, 200)),
		fmt.Sprintf("/p/%s?v=%d#/%s", p.Token, c.Version, c.Screen))
}

// notifyVersion шлёт пуш о версии, опубликованной пользователем: владелец узнаёт о ней сам,
// а не из списка версий.
func (a *App) notifyVersion(p Proto, v Version, u User) {
	body := fmt.Sprintf("%s · новая версия v%d в ветке %s", u.Name, v.N, v.Branch)
	if v.Note != "" {
		body += ": " + truncateRunes(v.Note, 200)
	}
	a.push(p, body, fmt.Sprintf("/p/%s?v=%d", p.Token, v.N))
}

// push молчит, если ntfy не настроен — это не критично для основного пути.
func (a *App) push(p Proto, body, clickPath string) {
	if a.cfg.NtfyURL == "" || a.cfg.NtfyTopic == "" {
		return
	}
	title := p.Title
	if title == "" {
		title = p.Slug
	}

	req, err := http.NewRequest(http.MethodPost, a.cfg.NtfyURL+"/"+a.cfg.NtfyTopic, strings.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Title", "proto: "+title)
	if a.cfg.BaseURL != "" {
		req.Header.Set("Click", a.cfg.BaseURL+clickPath)
	}
	if a.cfg.NtfyToken != "" {
		req.Header.Set("Authorization", "Bearer "+a.cfg.NtfyToken)
	}

	go func() {
		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("ntfy: %v", err)
			return
		}
		defer resp.Body.Close()
		// Status и Reason — не тело и не заголовки, токен туда не попадает.
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			log.Printf("ntfy: неожиданный статус %s", resp.Status)
		}
	}()
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}
