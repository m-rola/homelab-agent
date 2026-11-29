// Package notify sends messages to Telegram with retries. Errors never contain the bot token.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Notifier sends a text message.
type Notifier interface {
	Send(ctx context.Context, text string) error
}

// Telegram is a Bot API client.
type Telegram struct {
	Token   string
	ChatID  string
	BaseURL string        // default https://api.telegram.org (tests use a local server)
	Retries int           // attempts after the first one; default 3
	Backoff time.Duration // first wait between attempts, doubled each time; default 2s
	Client  *http.Client
}

// Enabled reports whether a token and chat id are configured.
func (t *Telegram) Enabled() bool { return t != nil && t.Token != "" && t.ChatID != "" }

// Send posts the message; retries on network errors, HTTP 429 and 5xx.
func (t *Telegram) Send(ctx context.Context, text string) error {
	if !t.Enabled() {
		return errors.New("telegram is not configured")
	}
	base, retries, backoff, client := t.BaseURL, t.Retries, t.Backoff, t.Client
	if base == "" {
		base = "https://api.telegram.org"
	}
	if retries == 0 {
		retries = 3
	}
	if backoff == 0 {
		backoff = 2 * time.Second
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	endpoint := strings.TrimRight(base, "/") + "/bot" + t.Token + "/sendMessage"
	form := url.Values{"chat_id": {t.ChatID}, "text": {text}, "disable_web_page_preview": {"true"}}

	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			backoff *= 2
		}
		retry, err := t.post(ctx, client, endpoint, form)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return lastErr
}

func (t *Telegram) post(ctx context.Context, client *http.Client, endpoint string, form url.Values) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false, t.redact(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return true, fmt.Errorf("telegram: %w", t.redact(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var reply struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(body, &reply)
	if resp.StatusCode == http.StatusOK && reply.OK {
		return false, nil
	}
	err = fmt.Errorf("telegram: HTTP %d %s", resp.StatusCode, reply.Description)
	return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, err
}

// redact removes the token from errors (url.Error includes the full request URL).
func (t *Telegram) redact(err error) error {
	if err == nil || t.Token == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), t.Token, "<token>"))
}
