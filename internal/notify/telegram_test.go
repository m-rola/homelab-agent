package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSendSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botSECRET/sendMessage" {
			t.Errorf("path %s", r.URL.Path)
		}
		_ = r.ParseForm()
		if r.Form.Get("chat_id") != "42" || r.Form.Get("text") != "hello" {
			t.Errorf("form %v", r.Form)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	tg := &Telegram{Token: "SECRET", ChatID: "42", BaseURL: srv.URL}
	if err := tg.Send(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
}

func TestRetryOn5xxThenSuccess(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	tg := &Telegram{Token: "T", ChatID: "1", BaseURL: srv.URL, Backoff: time.Millisecond}
	if err := tg.Send(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
}

func TestNoRetryOnBadRequest(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: chat not found"}`))
	}))
	defer srv.Close()
	tg := &Telegram{Token: "T", ChatID: "1", BaseURL: srv.URL, Backoff: time.Millisecond}
	err := tg.Send(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1 (no retry on 400)", calls.Load())
	}
}

func TestErrorsDoNotLeakToken(t *testing.T) {
	tg := &Telegram{Token: "123:SUPERSECRET", ChatID: "1", BaseURL: "http://127.0.0.1:1", Retries: 1, Backoff: time.Millisecond}
	err := tg.Send(context.Background(), "x")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("token leaked: %v", err)
	}
}

func TestDisabled(t *testing.T) {
	if (&Telegram{Token: "x"}).Enabled() {
		t.Fatal("enabled without chat id")
	}
	var tg *Telegram
	if tg.Enabled() {
		t.Fatal("nil telegram enabled")
	}
}
