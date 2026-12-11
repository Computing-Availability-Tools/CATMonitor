package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Webhook asynchronously POSTs console events to a configured URL. Delivery
// is best-effort — one retry, bounded timeout, failures only logged — the
// same posture as faultsub's webhook: notifications must never block the
// poll loop.
type Webhook struct {
	url    string
	client *http.Client
	logger *slog.Logger
}

// NewWebhook returns nil (disabled) for an empty URL.
func NewWebhook(url string, timeout time.Duration, logger *slog.Logger) *Webhook {
	if url == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Webhook{url: url, client: &http.Client{Timeout: timeout}, logger: logger}
}

// Notify delivers the event off the critical path.
func (w *Webhook) Notify(ev Event) {
	go w.deliver(ev, true)
}

func (w *Webhook) deliver(ev Event, retry bool) {
	body, err := json.Marshal(ev)
	if err != nil {
		w.logger.Error("webhook marshal failed", "error", err)
		return
	}
	resp, err := w.client.Post(w.url, "application/json", bytes.NewReader(body))
	if err != nil {
		w.logger.Warn("webhook delivery failed", "node", ev.Node, "type", ev.Type, "error", err)
	} else {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return
		}
		w.logger.Warn("webhook non-2xx", "node", ev.Node, "type", ev.Type, "status", resp.StatusCode)
	}
	if retry {
		w.deliver(ev, false)
	}
}
