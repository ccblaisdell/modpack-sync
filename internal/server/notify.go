package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

// Notifier is told about each successful publish and each unshare.
type Notifier interface {
	Published(ctx context.Context, p PackSummary) error
	Unshared(ctx context.Context, p UnsharedPack) error
}

const (
	supervisorURL = "http://supervisor"
	notifyTimeout = 10 * time.Second
)

// HANotifier calls Home Assistant through the Supervisor API. It does nothing
// unless SUPERVISOR_TOKEN is set, which Home Assistant provides to add-ons that
// request homeassistant_api access.
type HANotifier struct {
	BaseURL string       // defaults to the Supervisor address
	Token   string       // Supervisor token; empty disables notifications
	Target  string       // notify service name, e.g. "notify"
	Client  *http.Client // defaults to a 10s timeout
}

// NewHANotifier returns a notifier that sends to the given notify target.
func NewHANotifier(target string) *HANotifier {
	return &HANotifier{
		BaseURL: supervisorURL,
		Token:   os.Getenv("SUPERVISOR_TOKEN"),
		Target:  target,
		Client:  &http.Client{Timeout: notifyTimeout},
	}
}

// Published sends a notification and a packshare_published event. It tries both
// even if the first fails, and returns any errors joined together.
func (n *HANotifier) Published(ctx context.Context, p PackSummary) error {
	if n.Token == "" {
		return nil
	}
	var errs []error
	if n.Target != "" {
		msg := fmt.Sprintf("%s v%d: %s", p.Name, p.LatestVersion, p.Note)
		errs = append(errs, n.notifyService(ctx, "New modpack version", msg))
	}
	errs = append(errs, n.post(ctx, "/core/api/events/packshare_published", p))
	return errors.Join(errs...)
}

// Unshared sends a notification (if a target is set) and a packshare_unshared event.
func (n *HANotifier) Unshared(ctx context.Context, p UnsharedPack) error {
	if n.Token == "" {
		return nil
	}
	var errs []error
	if n.Target != "" {
		errs = append(errs, n.notifyService(ctx, "Modpack no longer shared", p.Name+" is no longer shared"))
	}
	errs = append(errs, n.post(ctx, "/core/api/events/packshare_unshared", p))
	return errors.Join(errs...)
}

// notifyService calls the configured notify service with a title and message.
func (n *HANotifier) notifyService(ctx context.Context, title, msg string) error {
	return n.post(ctx, "/core/api/services/notify/"+url.PathEscape(n.Target), map[string]string{
		"title":   title,
		"message": msg,
	})
}

func (n *HANotifier) post(ctx context.Context, path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.BaseURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+n.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.Client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s: HTTP %d", path, resp.StatusCode)
	}
	return nil
}
