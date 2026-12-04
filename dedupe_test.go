package llgo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newDedupeTestBot(capacity int, ttl time.Duration) *Bot {
	return &Bot{
		cfg:    Config{WebhookSecret: "secret", WebhookDedupeCapacity: capacity, WebhookDedupeTTL: ttl},
		queue:  make(chan Update, 128),
		dedupe: make(map[int64]dedupeRecord),
	}
}

func postDedupeWebhook(bot *Bot, id int64) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/telegram/webhook", strings.NewReader(`{"update_id":`+intString(id)+`}`))
	request.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
	bot.webhook(recorder, request)
	return recorder
}

func intString(value int64) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	index := len(digits)
	for value > 0 {
		index--
		digits[index] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[index:])
}

func expireDedupeEntryForTest(t *testing.T, bot *Bot, id int64) {
	t.Helper()
	bot.dedupeMu.Lock()
	defer bot.dedupeMu.Unlock()
	record, ok := bot.dedupe[id]
	if !ok || record.active {
		t.Fatalf("dedupe entry %d not in completed state: %#v, exists=%v", id, record, ok)
	}
	record.expiresAt = time.Now().Add(-time.Second)
	bot.dedupe[id] = record
	for i := range bot.dedupeExpiry {
		if bot.dedupeExpiry[i].updateID == id {
			bot.dedupeExpiry[i].expiresAt = record.expiresAt
		}
	}
}

func TestWebhookDedupeConfigDefaultsAndBounds(t *testing.T) {
	handler := func(context.Context, Update, *Bot) error { return nil }
	bot, err := New(Config{Token: "token"}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := bot.config(); cfg.WebhookDedupeCapacity != defaultWebhookDedupeCapacity || cfg.WebhookDedupeTTL != defaultWebhookDedupeTTL {
		t.Fatalf("dedupe defaults = capacity %d, TTL %s", cfg.WebhookDedupeCapacity, cfg.WebhookDedupeTTL)
	}
	for name, cfg := range map[string]Config{
		"negative capacity":   {Token: "token", WebhookDedupeCapacity: -1},
		"capacity over limit": {Token: "token", WebhookDedupeCapacity: maxWebhookDedupeCapacity + 1},
		"negative TTL":        {Token: "token", WebhookDedupeTTL: -time.Second},
		"TTL over limit":      {Token: "token", WebhookDedupeTTL: maxWebhookDedupeTTL + time.Nanosecond},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(cfg, handler); err == nil {
				t.Fatal("New() accepted an out-of-range dedupe setting")
			}
		})
	}
	if err := bot.Reload(Config{Token: "token", WebhookDedupeCapacity: maxWebhookDedupeCapacity + 1}); err == nil {
		t.Fatal("Reload() accepted an out-of-range dedupe capacity")
	}
}

func TestWebhookDedupeConcurrentDuplicatesEnqueueOnce(t *testing.T) {
	bot := newDedupeTestBot(1, time.Hour)
	const callers = 64
	var group sync.WaitGroup
	errors := make(chan error, callers)
	for i := 0; i < callers; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			errors <- bot.enqueue(Update{UpdateID: 42})
		}()
	}
	group.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Errorf("concurrent duplicate enqueue returned error: %v", err)
		}
	}
	if got := len(bot.queue); got != 1 {
		t.Fatalf("queued duplicate count = %d, want exactly one", got)
	}
	if got := bot.accepted.Load(); got != 1 {
		t.Fatalf("accepted counter = %d, want 1", got)
	}
}

func TestWebhookDedupeCapacityFailsClosedAndExportsMetrics(t *testing.T) {
	bot := newDedupeTestBot(1, time.Hour)
	if got := postDedupeWebhook(bot, 1).Code; got != http.StatusAccepted {
		t.Fatalf("first webhook status = %d, want 202", got)
	}
	if got := postDedupeWebhook(bot, 2).Code; got != http.StatusServiceUnavailable {
		t.Fatalf("new webhook at capacity status = %d, want 503", got)
	}
	if got := postDedupeWebhook(bot, 1).Code; got != http.StatusAccepted {
		t.Fatalf("duplicate webhook status = %d, want 202", got)
	}
	metrics := httptest.NewRecorder()
	bot.metrics(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, expected := range []string{
		"llgo_webhook_dedupe_entries 1",
		"llgo_webhook_dedupe_evictions_total 0",
		"llgo_webhook_dedupe_capacity_rejections_total 1",
	} {
		if !strings.Contains(metrics.Body.String(), expected) {
			t.Errorf("metrics missing %q:\n%s", expected, metrics.Body.String())
		}
	}
}

func TestWebhookDedupeTTLExpiresCompletedIDsOnly(t *testing.T) {
	bot := newDedupeTestBot(1, time.Hour)
	if err := bot.enqueue(Update{UpdateID: 7}); err != nil {
		t.Fatal(err)
	}
	bot.finishDedupe(7)
	expireDedupeEntryForTest(t, bot, 7)
	if got := postDedupeWebhook(bot, 7).Code; got != http.StatusAccepted {
		t.Fatalf("webhook after TTL expiry status = %d, want 202", got)
	}
	if got := bot.dedupeEvictions.Load(); got != 1 {
		t.Fatalf("TTL eviction count = %d, want 1", got)
	}
	if got := len(bot.queue); got != 2 {
		t.Fatalf("queue length after expiry = %d, want 2", got)
	}
}

func TestWebhookDedupeDoesNotEvictQueuedOrHandlingUpdate(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	bot := newDedupeTestBot(1, time.Hour)
	bot.handler = func(context.Context, Update, *Bot) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	}
	if err := bot.enqueue(Update{UpdateID: 10}); err != nil {
		t.Fatal(err)
	}
	bot.workers.Add(1)
	go bot.worker(context.Background())
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("worker did not begin handling the update")
	}
	if err := bot.enqueue(Update{UpdateID: 10}); err != nil {
		t.Fatalf("same in-flight update was not deduplicated: %v", err)
	}
	if err := bot.enqueue(Update{UpdateID: 11}); err == nil {
		t.Fatal("different update evicted an in-flight ID instead of failing closed")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		bot.dedupeMu.Lock()
		active := bot.dedupe[10].active
		bot.dedupeMu.Unlock()
		if !active {
			break
		}
		time.Sleep(time.Millisecond)
	}
	bot.dedupeMu.Lock()
	active := bot.dedupe[10].active
	bot.dedupeMu.Unlock()
	if active {
		t.Fatal("worker completion did not move update into its TTL retention period")
	}
	if err := bot.enqueue(Update{UpdateID: 11}); err == nil {
		t.Fatal("unexpired completed ID was evicted under capacity pressure")
	}
	expireDedupeEntryForTest(t, bot, 10)
	if err := bot.enqueue(Update{UpdateID: 11}); err != nil {
		t.Fatalf("new update after TTL eviction was rejected: %v", err)
	}
	bot.closeQueue()
	bot.workers.Wait()
	if got := bot.dedupeEvictions.Load(); got != 1 {
		t.Fatalf("evictions = %d, want 1 after explicit TTL expiry", got)
	}
}
