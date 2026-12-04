package llgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newAuditTestBot(t *testing.T, cfg Config, handler Handler) *Bot {
	t.Helper()
	if cfg.Token == "" {
		cfg.Token = "audit-test-token"
	}
	if handler == nil {
		handler = func(context.Context, Update, *Bot) error { return nil }
	}
	bot, err := New(cfg, handler)
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	t.Cleanup(func() { _ = bot.Close() })
	return bot
}

func webhookRequest(bot *Bot, body, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
	}
	recorder := httptest.NewRecorder()
	bot.webhook(recorder, req)
	return recorder
}

func TestMetricsExposeRuntimeCountersAndDurability(t *testing.T) {
	bot := newAuditTestBot(t, Config{SpoolPath: filepath.Join(t.TempDir(), "updates.spool")}, nil)
	bot.accepted.Add(2)
	bot.webhookAccepted.Add(1)
	bot.webhookRejected.Add(3)
	bot.pollingRequests.Add(4)
	bot.policyRejected.Add(5)
	bot.telegramRequests.Add(6)
	bot.started = time.Now().Add(-time.Minute)
	recorder := httptest.NewRecorder()
	bot.metrics(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if got := recorder.Header().Get("Content-Type"); got != "text/plain; version=0.0.4" {
		t.Fatalf("metrics Content-Type = %q", got)
	}
	for _, metric := range []string{
		"llgo_queue_durable 1", "llgo_queue_enqueued_total 2", "llgo_webhook_accepted_total 1",
		"llgo_webhook_rejected_total 3", "llgo_polling_requests_total 4", "llgo_policy_rejected_total 5",
		"llgo_telegram_requests_total 6", "llgo_uptime_seconds ",
	} {
		if !strings.Contains(recorder.Body.String(), metric) {
			t.Errorf("metrics output missing %q:\n%s", metric, recorder.Body.String())
		}
	}
}

func TestWebhookRequiresSecretAndPositiveImmutableUpdateID(t *testing.T) {
	missingSecret := newAuditTestBot(t, Config{}, nil)
	if got := webhookRequest(missingSecret, `{"update_id":1,"message":{"text":"hello"}}`, "").Code; got != http.StatusInternalServerError {
		t.Fatalf("missing-secret webhook status=%d; want %d", got, http.StatusInternalServerError)
	}

	bot := newAuditTestBot(t, Config{WebhookSecret: "shared-secret"}, nil)
	if got := webhookRequest(bot, `{"update_id":1,"message":{"text":"hello"}}`, "wrong").Code; got != http.StatusForbidden {
		t.Fatalf("wrong-secret webhook status=%d; want %d", got, http.StatusForbidden)
	}
	if got := webhookRequest(bot, `{"update_id":0,"message":{"text":"hello"}}`, "shared-secret").Code; got != http.StatusBadRequest {
		t.Fatalf("zero update_id status=%d; want %d", got, http.StatusBadRequest)
	}

	bot.cfg.Hooks.Transform = func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"update_id":99,"message":{"text":"rewritten"}}`), nil
	}
	if got := webhookRequest(bot, `{"update_id":7,"message":{"text":"hello"}}`, "shared-secret").Code; got != http.StatusBadRequest {
		t.Fatalf("changed update_id status=%d; want %d", got, http.StatusBadRequest)
	}
	if got := len(bot.queue); got != 0 {
		t.Fatalf("policy-transformed update was enqueued; depth=%d", got)
	}

	bot.cfg.Hooks.Transform = nil
	if got := webhookRequest(bot, `{"update_id":8,"message":{"text":"hello"}}`, "shared-secret").Code; got != http.StatusAccepted {
		t.Fatalf("valid webhook status=%d; want %d", got, http.StatusAccepted)
	}
}

func TestPollingReadinessTracksSuccessfulAndFailedPolls(t *testing.T) {
	var calls atomic.Int32
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":false,"error_code":500,"description":"temporary failure"}`))
	}))
	defer apiServer.Close()

	bot := newAuditTestBot(t, Config{Mode: "polling"}, nil)
	bot.telegramAPIURL = apiServer.URL
	bot.http = apiServer.Client()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		bot.poll(ctx)
		close(done)
	}()
	waitForAuditTest(t, time.Second, func() bool { return bot.ready.Load() }, "poller did not become ready after a successful API response")
	waitForAuditTest(t, time.Second, func() bool { return calls.Load() >= 2 && !bot.ready.Load() }, "poller remained ready after the Telegram API failed")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("poller did not stop after cancellation")
	}
}

func TestReloadRejectsLiveModeTransition(t *testing.T) {
	bot := newAuditTestBot(t, Config{Mode: "polling"}, nil)
	bot.lifecycleMu.Lock()
	bot.running = true
	bot.lifecycleMu.Unlock()
	if err := bot.Reload(Config{Token: "replacement", Mode: "webhook"}); err == nil {
		t.Fatal("Reload() accepted a polling-to-webhook transition while running")
	}
	if got := bot.config().Mode; got != "polling" {
		t.Fatalf("mode changed after rejected reload: %q", got)
	}
	if err := bot.Reload(Config{Token: "replacement"}); err != nil {
		t.Fatalf("Reload() of runtime-safe values = %v", err)
	}
	if got := bot.config().Mode; got != "polling" {
		t.Fatalf("mode changed by reload that omitted Mode: %q", got)
	}
	if got := bot.config().Token; got != "replacement" {
		t.Fatalf("safe token reload was not applied: %q", got)
	}
}

func TestNewRejectsUnknownTransportMode(t *testing.T) {
	_, err := New(Config{Token: "test-token", Mode: "pollling"}, func(context.Context, Update, *Bot) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "Mode must be webhook or polling") {
		t.Fatalf("New() error for invalid mode = %v", err)
	}
}

func TestServeCancelsHandlerAfterGracefulDrainWindow(t *testing.T) {
	oldGrace := gracefulWorkerDrain
	gracefulWorkerDrain = 25 * time.Millisecond
	defer func() { gracefulWorkerDrain = oldGrace }()

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	bot := newAuditTestBot(t, Config{Listen: addr}, func(ctx context.Context, _ Update, _ *Bot) error {
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	serveDone := make(chan error, 1)
	go func() { serveDone <- bot.Serve(context.Background()) }()
	waitForAuditTest(t, time.Second, func() bool { return bot.ready.Load() }, "bot did not become ready")
	if err := bot.enqueue(Update{UpdateID: 42}); err != nil {
		t.Fatalf("enqueue test update: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}
	if err := bot.Stop(); err != nil {
		t.Fatalf("Stop() = %v", err)
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve() = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve() remained blocked after handler cancellation")
	}
}

func waitForAuditTest(t *testing.T, timeout time.Duration, predicate func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if predicate() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(message)
}

func TestWebhookPolicyErrorDoesNotSilentlyAcceptUpdate(t *testing.T) {
	bot := newAuditTestBot(t, Config{WebhookSecret: "shared-secret", Hooks: PolicyHooks{
		Transform: func(context.Context, []byte) ([]byte, error) { return nil, errors.New("policy failure") },
	}}, nil)
	if got := webhookRequest(bot, `{"update_id":3,"message":{"text":"hello"}}`, "shared-secret").Code; got != http.StatusForbidden {
		t.Fatalf("policy error status=%d; want %d", got, http.StatusForbidden)
	}
	if got := len(bot.queue); got != 0 {
		t.Fatalf("policy failure enqueued update; depth=%d", got)
	}
}

func TestPollingAppliesPolicyTransformAndAdmission(t *testing.T) {
	var calls atomic.Int32
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":41,"message":{"message_id":8,"chat":{"id":5},"text":"before"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer apiServer.Close()
	spool := t.TempDir() + "/updates.spool"
	offsetPath := t.TempDir() + "/polling.offset"
	bot := newAuditTestBot(t, Config{
		Mode: "polling", SpoolPath: spool, PollingOffsetPath: offsetPath,
		Hooks: PolicyHooks{
			Transform: func(_ context.Context, payload []byte) ([]byte, error) {
				return bytes.ReplaceAll(payload, []byte(`"before"`), []byte(`"after"`)), nil
			},
			Route:     func(context.Context, []byte) (string, bool, error) { return "echo-handler", true, nil },
			Authorize: func(context.Context, string, string, []byte) (bool, error) { return true, nil },
		},
	}, nil)
	bot.telegramAPIURL = apiServer.URL
	bot.http = apiServer.Client()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { bot.poll(ctx); close(done) }()
	waitForAuditTest(t, 2*time.Second, func() bool { return len(bot.queue) == 1 }, "policy-admitted update was not enqueued")
	update := <-bot.queue
	if update.UpdateID != 41 || update.Message == nil || update.Message.Text != "after" {
		t.Fatalf("polled update after policy transform = %#v", update)
	}
	if update.PolicyRoute() != "echo-handler" {
		t.Fatalf("polling policy route = %q, want echo-handler", update.PolicyRoute())
	}
	stored, err := json.Marshal(update)
	if err != nil {
		t.Fatalf("marshal policy-routed update: %v", err)
	}
	var replay Update
	if err := json.Unmarshal(stored, &replay); err != nil {
		t.Fatalf("unmarshal replayed policy-routed update: %v", err)
	}
	if replay.PolicyRoute() != "echo-handler" {
		t.Fatalf("replayed policy route = %q, want echo-handler", replay.PolicyRoute())
	}
	if _, leaked := replay.EventPayloads[internalPolicyRouteField]; leaked {
		t.Fatal("internal policy route leaked into Telegram event payloads")
	}
	waitForAuditTest(t, time.Second, func() bool {
		offset, err := decodePollingOffsetFile(offsetPath)
		return err == nil && offset == 42
	}, "polling did not checkpoint the admitted update")
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("poller did not stop after cancellation")
	}
}

func TestPollingPolicyDenialAndChangedIDAdvanceOriginalOffset(t *testing.T) {
	for _, test := range []struct {
		name      string
		transform func(context.Context, []byte) ([]byte, error)
		authorize func(context.Context, string, string, []byte) (bool, error)
	}{
		{
			name: "authorization denial",
			authorize: func(context.Context, string, string, []byte) (bool, error) {
				return false, nil
			},
		},
		{
			name: "identity-changing transform",
			transform: func(_ context.Context, _ []byte) ([]byte, error) {
				return []byte(`{"update_id":151,"message":{"text":"changed"}}`), nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":51,"message":{"text":"original"}}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			}))
			defer apiServer.Close()
			offsetPath := t.TempDir() + "/polling.offset"
			bot := newAuditTestBot(t, Config{
				Mode: "polling", SpoolPath: t.TempDir() + "/updates.spool", PollingOffsetPath: offsetPath,
				Hooks: PolicyHooks{Transform: test.transform, Authorize: test.authorize},
			}, nil)
			bot.telegramAPIURL = apiServer.URL
			bot.http = apiServer.Client()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { bot.poll(ctx); close(done) }()
			waitForAuditTest(t, 2*time.Second, func() bool {
				offset, err := decodePollingOffsetFile(offsetPath)
				return err == nil && offset == 52
			}, "denied update did not checkpoint the original update ID")
			if got := len(bot.queue); got != 0 {
				t.Fatalf("policy-rejected update entered queue; depth=%d", got)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("poller did not stop after cancellation")
			}
		})
	}
}

func decodePollingOffsetFile(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return decodePollingOffset(data)
}
