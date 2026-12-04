// Package llgo is a language-only Telegram Bot API runtime for Go.
package llgo

import (
	"bufio"
	"container/heap"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Config struct {
	Token, Listen, WebhookPath, WebhookSecret, Mode           string
	FileRoot                                                  string
	Workers, QueueCapacity, MaxRetries                        int
	WebhookDedupeCapacity                                     int
	WebhookDedupeTTL                                          time.Duration
	SpoolPath, DeadLetterPath, PollingOffsetPath, MetricsPath string
	PollingNodeID, PollingLeasePath                           string
	PollingLeaseTTL                                           time.Duration
	PollingLimit, PollingTimeout                              int
	TelegramRequestsPerSecond                                 int
	Telegram429MaxRetries                                     int
	PolicyRateCapacity                                        int // Burst size and refill rate in tokens/second per local policy bucket.
	TLSCert, TLSKey, TLSCA                                    string
	MTLS                                                      bool
	Hooks                                                     PolicyHooks
	OnStart, OnShutdown                                       func()
}

func (c *Config) defaults() {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.WebhookPath == "" {
		c.WebhookPath = "/telegram/webhook"
	}
	if c.Mode == "" {
		c.Mode = "webhook"
	}
	if c.Workers <= 0 {
		c.Workers = 9
	}
	if c.Workers > 9 {
		c.Workers = 9
	}
	if c.QueueCapacity <= 0 {
		c.QueueCapacity = 1024
	}
	if c.MaxRetries <= 0 {
		c.MaxRetries = 5
	}
	if c.PollingLimit <= 0 {
		c.PollingLimit = 100
	}
	if c.PollingTimeout <= 0 {
		c.PollingTimeout = 25
	}
	if c.TelegramRequestsPerSecond <= 0 {
		c.TelegramRequestsPerSecond = 30
	}
	if c.Telegram429MaxRetries <= 0 {
		c.Telegram429MaxRetries = 3
	}
	if c.PolicyRateCapacity <= 0 {
		c.PolicyRateCapacity = 30
	}
	if c.WebhookDedupeCapacity == 0 {
		c.WebhookDedupeCapacity = defaultWebhookDedupeCapacity
	}
	if c.WebhookDedupeTTL == 0 {
		c.WebhookDedupeTTL = defaultWebhookDedupeTTL
	}
	if c.MetricsPath == "" {
		c.MetricsPath = "/metrics"
	}
}

const (
	defaultWebhookDedupeCapacity = 100000
	maxWebhookDedupeCapacity     = 1000000
	defaultWebhookDedupeTTL      = 10 * time.Minute
	maxWebhookDedupeTTL          = 365 * 24 * time.Hour
)

func validateWebhookDedupeConfig(cfg Config) error {
	if cfg.WebhookDedupeCapacity < 0 || cfg.WebhookDedupeCapacity > maxWebhookDedupeCapacity {
		return fmt.Errorf("WebhookDedupeCapacity must be 0 (default) or between 1 and %d", maxWebhookDedupeCapacity)
	}
	if cfg.WebhookDedupeTTL < 0 || cfg.WebhookDedupeTTL > maxWebhookDedupeTTL {
		return fmt.Errorf("WebhookDedupeTTL must be 0 (default) or between 1ns and %s", maxWebhookDedupeTTL)
	}
	return nil
}

type Update struct {
	UpdateID      int64                      `json:"update_id"`
	Message       *Message                   `json:"message,omitempty"`
	CallbackQuery *CallbackQuery             `json:"callback_query,omitempty"`
	InlineQuery   *InlineQuery               `json:"inline_query,omitempty"`
	EventPayloads map[string]json.RawMessage `json:"-"`
	raw           json.RawMessage            `json:"-"`
	policyRoute   string
}

const internalPolicyRouteField = "_llgo_policy_route"

// PolicyRoute returns the handler label selected by the configured Route
// policy. Applications may use it to dispatch to their own named handlers.
func (u Update) PolicyRoute() string { return u.policyRoute }

func (u *Update) UnmarshalJSON(data []byte) error {
	type plain Update
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	var policyRoute string
	if rawRoute := fields[internalPolicyRouteField]; len(rawRoute) > 0 {
		if err := json.Unmarshal(rawRoute, &policyRoute); err != nil {
			return fmt.Errorf("invalid internal policy route: %w", err)
		}
	}
	events := map[string]json.RawMessage{}
	for k, v := range fields {
		if k != "update_id" && k != "message" && k != "callback_query" && k != "inline_query" && k != internalPolicyRouteField {
			events[k] = v
		}
	}
	*u = Update(decoded)
	u.EventPayloads = events
	u.policyRoute = policyRoute
	u.raw = append(u.raw[:0], data...)
	return nil
}

// MarshalJSON preserves update event payloads not modeled by this port's typed
// fields. This is important for durable spool/replay and forward compatibility
// as Telegram adds new update kinds.
func (u Update) MarshalJSON() ([]byte, error) {
	type plain Update
	var fields map[string]json.RawMessage
	if len(u.raw) > 0 {
		if err := json.Unmarshal(u.raw, &fields); err != nil {
			return nil, err
		}
	} else {
		known, err := json.Marshal(plain(u))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(known, &fields); err != nil {
			return nil, err
		}
	}
	for name, payload := range u.EventPayloads {
		if name == "" || name == "update_id" || name == "message" || name == "callback_query" || name == "inline_query" || name == internalPolicyRouteField {
			continue
		}
		if !json.Valid(payload) {
			return nil, fmt.Errorf("invalid payload for update event %q", name)
		}
		fields[name] = payload
	}
	if u.policyRoute == "" {
		delete(fields, internalPolicyRouteField)
	} else {
		route, err := json.Marshal(u.policyRoute)
		if err != nil {
			return nil, err
		}
		fields[internalPolicyRouteField] = route
	}
	return json.Marshal(fields)
}

type Message struct {
	Chat      Chat   `json:"chat"`
	MessageID int64  `json:"message_id,omitempty"`
	Text      string `json:"text,omitempty"`
}
type Chat struct {
	ID int64 `json:"id"`
}
type CallbackQuery struct {
	ID      string   `json:"id"`
	Data    string   `json:"data,omitempty"`
	Message *Message `json:"message,omitempty"`
}
type InlineQuery struct {
	ID    string `json:"id"`
	Query string `json:"query,omitempty"`
}
type apiEnvelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// APIError reports a Telegram API rejection and any server-requested retry delay.
type APIError struct {
	Method      string
	Description string
	RetryAfter  time.Duration
}

func (e *APIError) Error() string { return fmt.Sprintf("telegram %s: %s", e.Method, e.Description) }

type Handler func(context.Context, Update, *Bot) error

// Route is a native Go shorthand route. Routes are evaluated in declaration order.
type Route func(context.Context, Update, *Bot) (bool, error)

// Router combines routes into the Handler accepted by New. Unclaimed updates are ignored.
func Router(routes ...Route) Handler {
	return func(ctx context.Context, u Update, b *Bot) error {
		for _, route := range routes {
			if route == nil {
				continue
			}
			matched, err := route(ctx, u, b)
			if err != nil || matched {
				return err
			}
		}
		return nil
	}
}

func routeHandler(fn Handler, match func(Update) bool) Route {
	return func(ctx context.Context, u Update, b *Bot) (bool, error) {
		if !match(u) {
			return false, nil
		}
		return true, fn(ctx, u, b)
	}
}

// Command matches the complete command message (for example, "/start").
// Arguments and bot-name suffixes are intentionally not part of this exact route.
func Command(name string, fn Handler) Route {
	name = strings.TrimPrefix(strings.TrimSpace(name), "/")
	return routeHandler(fn, func(u Update) bool {
		return u.Message != nil && u.Message.Text == "/"+name
	})
}

// OnCommand is an explicit-name alias for Command.
func OnCommand(name string, fn Handler) Route { return Command(name, fn) }

// Text matches complete non-command message text.
func Text(value string, fn Handler) Route {
	return routeHandler(fn, func(u Update) bool {
		return u.Message != nil && u.Message.Text == value && !strings.HasPrefix(value, "/")
	})
}

// OnText is an explicit-name alias for Text.
func OnText(value string, fn Handler) Route { return Text(value, fn) }

// Event routes named update events, including callback_query and inline_query.
func Event(name string, fn Handler) Route {
	name = strings.ToLower(strings.TrimSpace(name))
	return routeHandler(fn, func(u Update) bool { return eventPresent(name, u) })
}

// On is the concise named-event alias for Event.
func On(name string, fn Handler) Route { return Event(name, fn) }
func OnCallbackQuery(fn Handler) Route { return Event("callback_query", fn) }
func OnInlineQuery(fn Handler) Route   { return Event("inline_query", fn) }

// EventField matches an event only when a documented bounded payload field has
// the requested exact value. Use PayloadFields for the extracted field set.
func EventField(name, field, value string, fn Handler) Route {
	return When(EventFieldIs(name, field, value), fn)
}

// EventPayload matches an event's extracted generic payload (data, query, id,
// user_id, chat_id, invoice_payload, and other bounded PayloadFields values).
func EventPayload(name, value string, fn Handler) Route {
	return When(EventPayloadIs(name, value), fn)
}

func eventPresent(name string, u Update) bool {
	switch name {
	case "message", "text":
		return u.Message != nil
	case "callback_query", "callbackquery":
		return u.CallbackQuery != nil
	case "inline_query", "inlinequery":
		return u.InlineQuery != nil
	default:
		_, ok := u.EventPayloads[name]
		return ok
	}
}

// Context is a reply-oriented facade over a Telegram update.
type Context struct {
	context.Context
	Update Update
	Bot    *Bot
}

func (c *Context) Reply(text string) error {
	if c == nil || c.Bot == nil || c.Update.Message == nil {
		return errors.New("reply requires an update message")
	}
	return c.Bot.Reply(c.Context, c.Update, text)
}

func (b *Bot) Context(ctx context.Context, u Update) *Context {
	return &Context{Context: ctx, Update: u, Bot: b}
}

// Reply is shorthand for sendMessage to the update message's chat.
func (b *Bot) Reply(ctx context.Context, u Update, text string) error {
	if u.Message == nil {
		return errors.New("reply requires an update message")
	}
	return b.API(ctx, "sendMessage", map[string]any{"chat_id": u.Message.Chat.ID, "text": text}, nil)
}

type Bot struct {
	cfg                      Config
	http                     *http.Client
	telegramAPIURL           string
	handler                  Handler
	queue                    chan Update
	spool                    *spool
	dead                     *spool
	dedupe                   map[int64]dedupeRecord
	dedupeExpiry             dedupeExpiryHeap
	inflight                 atomic.Int64
	accepted                 atomic.Uint64
	rejected                 atomic.Uint64
	handled                  atomic.Uint64
	failed                   atomic.Uint64
	retried                  atomic.Uint64
	deadLetters              atomic.Uint64
	webhookAccepted          atomic.Uint64
	webhookRejected          atomic.Uint64
	dedupeEvictions          atomic.Uint64
	dedupeCapacityRejections atomic.Uint64
	pollingRequests          atomic.Uint64
	pollingErrors            atomic.Uint64
	telegramRequests         atomic.Uint64
	telegramErrors           atomic.Uint64
	policyErrors             atomic.Uint64
	policyRejected           atomic.Uint64
	ready                    atomic.Bool
	started                  time.Time
	log                      *log.Logger
	lifecycleMu              sync.Mutex
	cfgMu                    sync.RWMutex
	dedupeMu                 sync.Mutex
	workers                  sync.WaitGroup
	stop                     context.CancelFunc
	queueMu                  sync.RWMutex
	queueClosed              bool
	running                  bool
	scheduler                *Scheduler
	apiPacer                 requestPacer
}

type dedupeRecord struct {
	active    bool
	expiresAt time.Time
}

type dedupeExpiry struct {
	updateID  int64
	expiresAt time.Time
}

type dedupeExpiryHeap []dedupeExpiry

func (h dedupeExpiryHeap) Len() int           { return len(h) }
func (h dedupeExpiryHeap) Less(i, j int) bool { return h[i].expiresAt.Before(h[j].expiresAt) }
func (h dedupeExpiryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *dedupeExpiryHeap) Push(value any)    { *h = append(*h, value.(dedupeExpiry)) }
func (h *dedupeExpiryHeap) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}

// requestPacer reserves evenly spaced request start slots shared by all API paths.
type requestPacer struct {
	mu            sync.Mutex
	nextSlot      time.Time
	policyBuckets map[string]policyRateBucket
}

type policyRateBucket struct {
	tokens  float64
	updated time.Time
}

const maxPolicyRateBuckets = 4096

var gracefulWorkerDrain = 10 * time.Second

func (p *requestPacer) reserve(now time.Time, interval time.Duration) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nextSlot.IsZero() || now.After(p.nextSlot) {
		p.nextSlot = now
	}
	slot := p.nextSlot
	p.nextSlot = p.nextSlot.Add(interval)
	if delay := slot.Sub(now); delay > 0 {
		return delay
	}
	return 0
}

// allowBucketAt admits weighted policy work through a process-local token
// bucket. The capacity also defines the refill rate in tokens per second.
func (p *requestPacer) allowBucketAt(bucket string, cost, capacity int, now time.Time) bool {
	if p == nil || bucket == "" || cost <= 0 || capacity <= 0 || cost > capacity {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.policyBuckets == nil {
		p.policyBuckets = make(map[string]policyRateBucket)
	}
	state, exists := p.policyBuckets[bucket]
	if !exists {
		if len(p.policyBuckets) >= maxPolicyRateBuckets {
			return false
		}
		state = policyRateBucket{tokens: float64(capacity), updated: now}
	} else {
		if now.Before(state.updated) {
			now = state.updated
		}
		state.tokens += now.Sub(state.updated).Seconds() * float64(capacity)
		if state.tokens > float64(capacity) {
			state.tokens = float64(capacity)
		}
		state.updated = now
	}
	if state.tokens < float64(cost) {
		p.policyBuckets[bucket] = state
		return false
	}
	state.tokens -= float64(cost)
	p.policyBuckets[bucket] = state
	return true
}

func (b *Bot) waitForAPIRequest(ctx context.Context) error {
	if b == nil {
		return errors.New("bot is nil")
	}
	perSecond := b.config().TelegramRequestsPerSecond
	if perSecond <= 0 {
		perSecond = 30
	}
	delay := b.apiPacer.reserve(time.Now(), time.Second/time.Duration(perSecond))
	if delay == 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func New(cfg Config, handler Handler) (*Bot, error) {
	if err := validateWebhookDedupeConfig(cfg); err != nil {
		return nil, err
	}
	cfg.defaults()
	if cfg.Token == "" {
		return nil, errors.New("telegram token is required")
	}
	if cfg.Mode != "webhook" && cfg.Mode != "polling" {
		return nil, fmt.Errorf("Mode must be webhook or polling, got %q", cfg.Mode)
	}
	if handler == nil {
		return nil, errors.New("handler is required")
	}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return nil, errors.New("TLSCert and TLSKey must be provided together")
	}
	if cfg.PollingOffsetPath != "" && cfg.SpoolPath == "" {
		return nil, errors.New("PollingOffsetPath requires SpoolPath so queued updates remain durable")
	}
	if (cfg.PollingNodeID == "") != (cfg.PollingLeasePath == "") {
		return nil, errors.New("PollingNodeID and PollingLeasePath must be provided together")
	}
	if cfg.PollingLeasePath != "" && cfg.Mode != "polling" {
		return nil, errors.New("polling lease configuration requires Mode=polling")
	}
	paths := map[string]string{}
	for name, path := range map[string]string{"SpoolPath": cfg.SpoolPath, "DeadLetterPath": cfg.DeadLetterPath, "PollingOffsetPath": cfg.PollingOffsetPath, "PollingLeasePath": cfg.PollingLeasePath} {
		if path == "" {
			continue
		}
		abs, err := filepath.Abs(filepath.Clean(path))
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", name, err)
		}
		if prior, exists := paths[abs]; exists {
			return nil, fmt.Errorf("%s and %s must use different paths", prior, name)
		}
		paths[abs] = name
	}
	b := &Bot{cfg: cfg, http: &http.Client{Timeout: 45 * time.Second}, telegramAPIURL: "https://api.telegram.org", handler: handler, queue: make(chan Update, cfg.QueueCapacity), dedupe: make(map[int64]dedupeRecord), log: log.Default(), scheduler: &Scheduler{}, started: time.Now()}
	var err error
	if cfg.SpoolPath != "" {
		b.spool, err = openSpool(cfg.SpoolPath)
		if err != nil {
			return nil, err
		}
	}
	if cfg.DeadLetterPath != "" {
		b.dead, err = openSpool(cfg.DeadLetterPath)
		if err != nil {
			return nil, err
		}
	}
	if cfg.PollingOffsetPath != "" {
		if err := ensureParent(cfg.PollingOffsetPath); err != nil {
			return nil, err
		}
	}
	return b, nil
}
func ensureParent(path string) error {
	dir := filepath.Dir(path)
	if dir == "." {
		return nil
	}
	return os.MkdirAll(dir, 0750)
}
func (b *Bot) API(ctx context.Context, method string, params any, out any) error {
	method = canonicalMethod(method)
	if b == nil {
		return errors.New("bot is nil")
	}
	cfg := b.config()
	if cfg.Token == "" || strings.ContainsAny(cfg.Token, "/\\?# \t\r\n") {
		return errors.New("telegram token is empty or malformed")
	}
	if !validTelegramMethod(method) {
		return fmt.Errorf("invalid Telegram method %q", method)
	}
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	body, err = normalizeTelegramRequestBody(body)
	if err != nil {
		return err
	}
	var semanticParams map[string]any
	if err := json.Unmarshal(body, &semanticParams); err != nil {
		return err
	}
	if err := ValidateMethodParams(method, semanticParams); err != nil {
		return err
	}
	if err := validateGeneratedMethodParams(method, semanticParams); err != nil {
		return err
	}
	responseBody, statusCode, status, err := b.doTelegram(ctx, cfg, method, "application/json", body)
	if err != nil {
		return err
	}
	var e apiEnvelope
	if err = json.Unmarshal(responseBody, &e); err != nil {
		if statusCode < 200 || statusCode >= 300 {
			return fmt.Errorf("telegram HTTP status %s", status)
		}
		return err
	}
	if !e.OK {
		return &APIError{Method: method, Description: e.Description, RetryAfter: time.Duration(e.Parameters.RetryAfter) * time.Second}
	}
	if statusCode < 200 || statusCode >= 300 {
		return fmt.Errorf("telegram HTTP status %s", status)
	}
	if out != nil {
		return json.Unmarshal(e.Result, out)
	}
	return nil
}

// doTelegram applies the per-bot pacer independently to every HTTP attempt.
// It retries only 429 responses, because retrying other failures can repeat a
// successful side effect whose response was lost.
func (b *Bot) doTelegram(ctx context.Context, cfg Config, method, contentType string, body []byte) ([]byte, int, string, error) {
	const responseLimit = 8 << 20
	for retry := 0; ; retry++ {
		baseURL := b.telegramAPIURL
		if baseURL == "" {
			baseURL = "https://api.telegram.org"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/bot"+cfg.Token+"/"+method, strings.NewReader(string(body)))
		if err != nil {
			return nil, 0, "", err
		}
		req.Header.Set("Content-Type", contentType)
		if err := b.waitForAPIRequest(ctx); err != nil {
			return nil, 0, "", err
		}
		b.telegramRequests.Add(1)
		resp, err := b.http.Do(req)
		if err != nil {
			b.telegramErrors.Add(1)
			return nil, 0, "", redactToken(err, cfg.Token)
		}
		responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
		statusCode, status := resp.StatusCode, resp.Status
		closeErr := resp.Body.Close()
		if readErr != nil {
			b.telegramErrors.Add(1)
			return nil, statusCode, status, readErr
		}
		if len(responseBody) > responseLimit {
			b.telegramErrors.Add(1)
			return nil, statusCode, status, errors.New("telegram response exceeds 8 MiB limit")
		}
		if closeErr != nil {
			b.telegramErrors.Add(1)
			return nil, statusCode, status, closeErr
		}
		var envelope apiEnvelope
		is429 := statusCode == http.StatusTooManyRequests
		decodeErr := json.Unmarshal(responseBody, &envelope)
		if decodeErr == nil && envelope.ErrorCode == http.StatusTooManyRequests {
			is429 = true
		}
		if statusCode >= 400 || decodeErr != nil || (decodeErr == nil && !envelope.OK) {
			b.telegramErrors.Add(1)
		}
		if !is429 || retry >= cfg.Telegram429MaxRetries {
			return responseBody, statusCode, status, nil
		}
		delay := time.Duration(envelope.Parameters.RetryAfter) * time.Second
		if delay <= 0 {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return nil, statusCode, status, ctx.Err()
		case <-timer.C:
		}
	}
}

func validTelegramMethod(method string) bool {
	if method == "" {
		return false
	}
	for i, r := range method {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(i > 0 && ((r >= '0' && r <= '9') || r == '_')) {
			continue
		}
		return false
	}
	return true
}

func redactToken(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	message := strings.ReplaceAll(err.Error(), token, "[REDACTED]")
	if message == err.Error() {
		return err
	}
	return errors.New(message)
}

func canonicalMethod(method string) string {
	method = strings.TrimSpace(method)
	switch method {
	case "kickChatMember":
		return "banChatMember"
	case "getChatMembersCount":
		return "getChatMemberCount"
	}
	if !strings.Contains(method, "_") {
		return method
	}
	parts := strings.Split(strings.ToLower(method), "_")
	if len(parts) == 0 || parts[0] == "" {
		return method
	}
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// SendMessage is the typed direct-method shorthand for API("sendMessage", ...).
func (b *Bot) SendMessage(ctx context.Context, chatID int64, text string) error {
	return b.API(ctx, "send_message", map[string]any{"chat_id": chatID, "text": text}, nil)
}
func (b *Bot) enqueue(u Update) error { return b.enqueueUpdate(u, true) }

func (b *Bot) enqueueReplay(u Update) error { return b.enqueueUpdate(u, false) }

func (b *Bot) enqueueUpdate(u Update, persist bool) error {
	b.queueMu.RLock()
	defer b.queueMu.RUnlock()
	if b.queueClosed {
		return errors.New("update queue is closed")
	}
	cfg := b.config()
	if cfg.WebhookDedupeCapacity <= 0 {
		cfg.WebhookDedupeCapacity = defaultWebhookDedupeCapacity
	}
	b.dedupeMu.Lock()
	defer b.dedupeMu.Unlock()
	if b.dedupe == nil {
		b.dedupe = make(map[int64]dedupeRecord)
	}
	b.pruneDedupeLocked(time.Now())
	if _, exists := b.dedupe[u.UpdateID]; exists {
		return nil
	}
	if len(b.dedupe) >= cfg.WebhookDedupeCapacity {
		b.dedupeCapacityRejections.Add(1)
		return errors.New("update deduplication capacity exceeded")
	}
	if persist && b.spool != nil {
		if err := b.spool.append(u); err != nil {
			return err
		}
	}
	select {
	case b.queue <- u:
		b.dedupe[u.UpdateID] = dedupeRecord{active: true}
		b.accepted.Add(1)
		return nil
	default:
		if persist && b.spool != nil {
			_ = b.spool.remove(u.UpdateID)
		}
		b.rejected.Add(1)
		return errors.New("queue capacity exceeded")
	}
}

func (b *Bot) pruneDedupeLocked(now time.Time) {
	for len(b.dedupeExpiry) > 0 && !b.dedupeExpiry[0].expiresAt.After(now) {
		expired := heap.Pop(&b.dedupeExpiry).(dedupeExpiry)
		if record, ok := b.dedupe[expired.updateID]; ok && !record.active && record.expiresAt.Equal(expired.expiresAt) {
			delete(b.dedupe, expired.updateID)
			b.dedupeEvictions.Add(1)
		}
	}
}

func (b *Bot) finishDedupe(updateID int64) {
	b.dedupeMu.Lock()
	defer b.dedupeMu.Unlock()
	record, ok := b.dedupe[updateID]
	if !ok || !record.active {
		return
	}
	ttl := b.config().WebhookDedupeTTL
	if ttl <= 0 {
		ttl = defaultWebhookDedupeTTL
	}
	record.active = false
	record.expiresAt = time.Now().Add(ttl)
	b.dedupe[updateID] = record
	heap.Push(&b.dedupeExpiry, dedupeExpiry{updateID: updateID, expiresAt: record.expiresAt})
}
func (b *Bot) closeQueue() {
	b.queueMu.Lock()
	defer b.queueMu.Unlock()
	if !b.queueClosed {
		close(b.queue)
		b.queueClosed = true
	}
}
func (b *Bot) worker(ctx context.Context) {
	defer b.workers.Done()
	for {
		select {
		case u, ok := <-b.queue:
			if !ok {
				return
			}
			b.inflight.Add(1)
			err := b.handle(ctx, u)
			b.inflight.Add(-1)
			if err != nil {
				b.failed.Add(1)
				if b.dead != nil && b.dead.append(u) == nil {
					b.deadLetters.Add(1)
					if b.spool != nil {
						_ = b.spool.remove(u.UpdateID)
					}
				}
			} else {
				b.handled.Add(1)
				if b.spool != nil {
					_ = b.spool.remove(u.UpdateID)
				}
			}
			b.finishDedupe(u.UpdateID)
		}
	}
}
func (b *Bot) handle(ctx context.Context, u Update) error {
	for n := 0; ; n++ {
		err := b.handler(ctx, u, b)
		if err == nil {
			return nil
		}
		if n >= b.cfg.MaxRetries {
			return err
		}
		b.retried.Add(1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(1<<min(n, 6)) * 250 * time.Millisecond):
		}
	}
}
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func (b *Bot) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	b.lifecycleMu.Lock()
	if b.running {
		b.lifecycleMu.Unlock()
		cancel()
		return errors.New("bot is already running")
	}
	b.running = true
	b.queueMu.Lock()
	if b.queueClosed {
		b.queue = make(chan Update, b.config().QueueCapacity)
		b.queueClosed = false
		b.dedupeMu.Lock()
		b.dedupe = make(map[int64]dedupeRecord)
		b.dedupeExpiry = nil
		b.dedupeMu.Unlock()
	}
	b.queueMu.Unlock()
	b.stop = cancel
	b.lifecycleMu.Unlock()
	defer func() {
		cancel()
		b.Scheduler().Stop()
		b.lifecycleMu.Lock()
		b.stop = nil
		b.running = false
		b.lifecycleMu.Unlock()
	}()
	cfg := b.config()
	srv := &http.Server{Addr: cfg.Listen, Handler: b.routes()}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		cancel()
		return err
	}
	if cfg.TLSCert != "" {
		tlsCfg, e := ReloadingTLSConfig(cfg.TLSCert, cfg.TLSKey, cfg.TLSCA, cfg.MTLS)
		if e != nil {
			_ = ln.Close()
			cancel()
			return e
		}
		srv.TLSConfig = tlsCfg
		ln = tls.NewListener(ln, tlsCfg)
	}
	b.Scheduler().Start(ctx)
	workerCtx, workerCancel := context.WithCancel(context.Background())
	for i := 0; i < min(cfg.Workers, 9); i++ {
		b.workers.Add(1)
		go b.worker(workerCtx)
	}
	if b.spool != nil {
		if replayErr := Replay(cfg.SpoolPath, func(u Update) error {
			if err := b.enqueueReplay(u); err != nil {
				return fmt.Errorf("replay enqueue update %d: %w", u.UpdateID, err)
			}
			return nil
		}); replayErr != nil {
			cancel()
			workerCancel()
			b.closeQueue()
			b.workers.Wait()
			_ = ln.Close()
			return fmt.Errorf("replay update spool: %w", replayErr)
		}
	}
	var pollDone chan struct{}
	if cfg.Mode == "polling" {
		pollDone = make(chan struct{})
		go func() {
			defer close(pollDone)
			b.poll(ctx)
		}()
	}
	if cfg.OnStart != nil {
		cfg.OnStart()
	}
	if cfg.Mode == "polling" {
		b.ready.Store(false)
	} else {
		b.ready.Store(true)
	}
	errCh := make(chan error, 1)
	go func() {
		if e := srv.Serve(ln); e != http.ErrServerClosed {
			errCh <- e
		}
	}()
	var serveErr error
	select {
	case <-ctx.Done():
		b.ready.Store(false)
		if cfg.OnShutdown != nil {
			cfg.OnShutdown()
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		serveErr = srv.Shutdown(shutdownCtx)
	case e := <-errCh:
		b.ready.Store(false)
		serveErr = e
	}
	cancel()
	if pollDone != nil {
		<-pollDone
	}
	b.closeQueue()
	workersDone := make(chan struct{})
	go func() {
		b.workers.Wait()
		close(workersDone)
	}()
	shutdownTimer := time.NewTimer(gracefulWorkerDrain)
	select {
	case <-workersDone:
		if !shutdownTimer.Stop() {
			select {
			case <-shutdownTimer.C:
			default:
			}
		}
	case <-shutdownTimer.C:
		// Give cooperative handlers a cancellation signal if they exceed the
		// graceful-drain window. The queue spool retains unfinished updates.
		workerCancel()
		<-workersDone
	}
	workerCancel()
	return serveErr
}

// Scheduler returns the bot's process-local interval scheduler. Register tasks
// before calling Start or Serve; the bot starts and stops it with its lifecycle.
func (b *Bot) Scheduler() *Scheduler {
	if b == nil {
		return nil
	}
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	if b.scheduler == nil {
		b.scheduler = &Scheduler{}
	}
	return b.scheduler
}

// Start is the lifecycle alias for Serve.
func (b *Bot) Start(ctx context.Context) error { return b.Serve(ctx) }

// Stop requests graceful shutdown of a running Serve or Start call.
func (b *Bot) Stop() error {
	b.lifecycleMu.Lock()
	stop := b.stop
	b.lifecycleMu.Unlock()
	if stop != nil {
		stop()
	}
	return nil
}

// Reload applies runtime-safe configuration fields. Listener and queue topology
// remain fixed until the next Start call.
func (b *Bot) Reload(cfg Config) error {
	b.lifecycleMu.Lock()
	current := b.config()
	if cfg.Mode == "" {
		cfg.Mode = current.Mode
	}
	if err := validateWebhookDedupeConfig(cfg); err != nil {
		b.lifecycleMu.Unlock()
		return err
	}
	cfg.defaults()
	if b.running && cfg.Mode != current.Mode {
		b.lifecycleMu.Unlock()
		return errors.New("cannot change webhook/polling mode while the bot is running")
	}
	b.cfgMu.Lock()
	b.cfg.Token = cfg.Token
	b.cfg.WebhookSecret = cfg.WebhookSecret
	b.cfg.WebhookPath = cfg.WebhookPath
	b.cfg.MetricsPath = cfg.MetricsPath
	b.cfg.Mode = cfg.Mode
	b.cfg.TelegramRequestsPerSecond = cfg.TelegramRequestsPerSecond
	b.cfg.Telegram429MaxRetries = cfg.Telegram429MaxRetries
	b.cfg.PolicyRateCapacity = cfg.PolicyRateCapacity
	b.cfg.WebhookDedupeCapacity = cfg.WebhookDedupeCapacity
	b.cfg.WebhookDedupeTTL = cfg.WebhookDedupeTTL
	b.cfgMu.Unlock()
	b.lifecycleMu.Unlock()
	return nil
}
func (b *Bot) config() Config {
	b.cfgMu.RLock()
	defer b.cfgMu.RUnlock()
	return b.cfg
}
func (b *Bot) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !b.ready.Load() {
			http.Error(w, "not ready", 503)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		cfg := b.config()
		switch r.URL.Path {
		case cfg.MetricsPath:
			b.metrics(w, r)
		case cfg.WebhookPath:
			if cfg.Mode == "polling" {
				http.NotFound(w, r)
				return
			}
			b.webhook(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	return mux
}
func (b *Bot) webhook(w http.ResponseWriter, r *http.Request) {
	accepted := false
	defer func() {
		if accepted {
			b.webhookAccepted.Add(1)
		} else {
			b.webhookRejected.Add(1)
		}
	}()
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	cfg := b.config()
	if cfg.WebhookSecret == "" {
		http.Error(w, "webhook secret is not configured", http.StatusInternalServerError)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(cfg.WebhookSecret)) != 1 {
		http.Error(w, "forbidden", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	decoder := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil || len(raw) == 0 || raw[0] != '{' {
		http.Error(w, "invalid update", 400)
		return
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		http.Error(w, "invalid update", 400)
		return
	}
	var original struct {
		UpdateID int64 `json:"update_id"`
	}
	if err := json.Unmarshal(raw, &original); err != nil || original.UpdateID <= 0 {
		http.Error(w, "invalid update_id", http.StatusBadRequest)
		return
	}
	var u Update
	capacity := cfg.PolicyRateCapacity
	if capacity <= 0 {
		capacity = 30
	}
	admit := func(bucket string, cost int) bool {
		return b.apiPacer.allowBucketAt(bucket, cost, capacity, time.Now())
	}
	transformed, policyRoute, policyErr := cfg.Hooks.applyWithRoute(r.Context(), raw, admit)
	if policyErr != nil {
		if errors.Is(policyErr, ErrPolicyRejected) || errors.Is(policyErr, ErrPolicyRateLimited) {
			b.policyRejected.Add(1)
		} else {
			b.policyErrors.Add(1)
		}
		status := http.StatusForbidden
		if errors.Is(policyErr, ErrPolicyRateLimited) {
			status = http.StatusTooManyRequests
		}
		http.Error(w, "policy rejected update", status)
		return
	}
	if err := json.Unmarshal(transformed, &u); err != nil {
		b.policyErrors.Add(1)
		http.Error(w, "invalid update", 400)
		return
	}
	if u.UpdateID != original.UpdateID {
		b.policyErrors.Add(1)
		http.Error(w, "policy transform changed update_id", http.StatusBadRequest)
		return
	}
	u.policyRoute = policyRoute
	if err := b.enqueue(u); err != nil {
		http.Error(w, "queue full", 503)
		return
	}
	accepted = true
	w.WriteHeader(202)
}
func (b *Bot) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	cfg := b.config()
	b.dedupeMu.Lock()
	dedupeEntries := len(b.dedupe)
	b.dedupeMu.Unlock()
	spoolBytes, durable := int64(0), 0
	if cfg.SpoolPath != "" {
		durable = 1
		if info, err := os.Stat(cfg.SpoolPath); err == nil {
			spoolBytes = info.Size()
		}
	}
	uptime := 0.0
	if !b.started.IsZero() {
		uptime = time.Since(b.started).Seconds()
	}
	fmt.Fprintf(w, "# TYPE llgo_queue_depth gauge\nllgo_queue_depth %d\n# TYPE llgo_queue_inflight gauge\nllgo_queue_inflight %d\n# TYPE llgo_queue_spool_bytes gauge\nllgo_queue_spool_bytes %d\n# TYPE llgo_queue_durable gauge\nllgo_queue_durable %d\n", len(b.queue), b.inflight.Load(), spoolBytes, durable)
	write := func(name string, value uint64) {
		fmt.Fprintf(w, "# TYPE llgo_%s counter\nllgo_%s %d\n", name, name, value)
	}
	write("queue_enqueued_total", b.accepted.Load())
	write("queue_rejected_total", b.rejected.Load())
	write("queue_processed_total", b.handled.Load())
	write("queue_failed_total", b.failed.Load())
	write("queue_retried_total", b.retried.Load())
	write("dead_letters_total", b.deadLetters.Load())
	write("webhook_accepted_total", b.webhookAccepted.Load())
	write("webhook_rejected_total", b.webhookRejected.Load())
	fmt.Fprintf(w, "# TYPE llgo_webhook_dedupe_entries gauge\nllgo_webhook_dedupe_entries %d\n", dedupeEntries)
	write("webhook_dedupe_evictions_total", b.dedupeEvictions.Load())
	write("webhook_dedupe_capacity_rejections_total", b.dedupeCapacityRejections.Load())
	write("polling_requests_total", b.pollingRequests.Load())
	write("polling_errors_total", b.pollingErrors.Load())
	write("telegram_requests_total", b.telegramRequests.Load())
	write("telegram_errors_total", b.telegramErrors.Load())
	write("policy_errors_total", b.policyErrors.Load())
	write("policy_rejected_total", b.policyRejected.Load())
	fmt.Fprintf(w, "# TYPE llgo_uptime_seconds gauge\nllgo_uptime_seconds %.3f\n", uptime)
}
func (b *Bot) poll(ctx context.Context) {
	b.ready.Store(false)
	defer b.ready.Store(false)
	cfg := b.config()
	var lease *LeaseCoordinator
	if cfg.PollingLeasePath != "" {
		lease = &LeaseCoordinator{NodeID: cfg.PollingNodeID, Path: cfg.PollingLeasePath, TTL: cfg.PollingLeaseTTL}
		defer func() { _ = lease.Release() }()
	}
	var offset int64
	if cfg.PollingOffsetPath != "" {
		if data, err := os.ReadFile(cfg.PollingOffsetPath); err == nil {
			var loadErr error
			offset, loadErr = decodePollingOffset(data)
			if loadErr != nil {
				b.log.Printf("invalid polling offset file %q", cfg.PollingOffsetPath)
				return
			}
		} else if !os.IsNotExist(err) {
			b.log.Printf("read polling offset: %v", err)
			return
		}
	}
	for {
		cfg = b.config()
		if lease != nil {
			acquired, err := lease.Acquire(time.Now())
			if err != nil {
				b.log.Printf("acquire polling lease: %v", err)
				if !waitPollRetry(ctx, time.Second) {
					return
				}
				continue
			}
			if !acquired {
				b.ready.Store(false)
				if !waitPollRetry(ctx, time.Second) {
					return
				}
				continue
			}
		}
		var updates []Update
		requestCtx, leaseLost, stopRenewal := startPollingLeaseRenewal(ctx, lease)
		b.pollingRequests.Add(1)
		err := b.API(requestCtx, "getUpdates", map[string]any{"offset": offset, "limit": cfg.PollingLimit, "timeout": cfg.PollingTimeout}, &updates)
		if leaseLost() {
			stopRenewal()
			b.ready.Store(false)
			b.log.Printf("polling lease lost during getUpdates")
			if !waitPollRetry(ctx, time.Second) {
				return
			}
			continue
		}
		if err != nil {
			b.pollingErrors.Add(1)
			stopRenewal()
			b.ready.Store(false)
			if ctx.Err() != nil {
				return
			}
			delay := time.Second
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
				delay = apiErr.RetryAfter
			}
			if !waitPollRetry(ctx, delay) {
				return
			}
			continue
		}
		b.ready.Store(true)
		for _, u := range updates {
			if leaseLost() {
				break
			}
			u.policyRoute = ""
			if u.UpdateID <= 0 {
				continue
			}
			if cfg.Hooks.Transform != nil || cfg.Hooks.Middleware != nil || cfg.Hooks.Route != nil || cfg.Hooks.Authorize != nil || cfg.Hooks.Rate != nil || cfg.Hooks.RateDecision != nil {
				originalID := u.UpdateID
				payload, marshalErr := json.Marshal(u)
				policyCtx, policyCancel := context.WithTimeout(ctx, 100*time.Millisecond)
				capacity := cfg.PolicyRateCapacity
				if capacity <= 0 {
					capacity = 30
				}
				admit := func(bucket string, cost int) bool {
					return b.apiPacer.allowBucketAt(bucket, cost, capacity, time.Now())
				}
				var transformed []byte
				var policyRoute string
				var policyErr error
				if marshalErr != nil {
					policyErr = marshalErr
				} else {
					transformed, policyRoute, policyErr = cfg.Hooks.applyWithRoute(policyCtx, payload, admit)
				}
				policyCancel()
				var policyUpdate Update
				if policyErr == nil {
					policyErr = json.Unmarshal(transformed, &policyUpdate)
					if policyErr == nil && policyUpdate.UpdateID != originalID {
						policyErr = errors.New("policy transform changed update_id")
					}
				}
				if policyErr != nil {
					if errors.Is(policyErr, ErrPolicyRejected) || errors.Is(policyErr, ErrPolicyRateLimited) {
						b.policyRejected.Add(1)
					} else {
						b.policyErrors.Add(1)
					}
					b.log.Printf("poll update %d denied by policy: %v", originalID, policyErr)
					// A rejected update is deliberately dropped, so checkpoint its
					// original Telegram ID just like the reference poller does.
					next := originalID + 1
					if cfg.PollingOffsetPath != "" {
						if err := persistOffset(cfg.PollingOffsetPath, next); err != nil {
							b.log.Printf("persist polling offset after policy denial: %v", err)
							b.ready.Store(false)
							stopRenewal()
							return
						}
					}
					offset = next
					continue
				}
				u = policyUpdate
				u.policyRoute = policyRoute
			}
			if err := b.enqueue(u); err != nil {
				b.log.Printf("poll update %d rejected: %v", u.UpdateID, err)
				b.ready.Store(false)
				stopRenewal()
				return
			}
			next := u.UpdateID + 1
			if leaseLost() {
				break
			}
			if cfg.PollingOffsetPath != "" {
				if err := persistOffset(cfg.PollingOffsetPath, next); err != nil {
					b.log.Printf("persist polling offset: %v", err)
					b.ready.Store(false)
					stopRenewal()
					return
				}
			}
			offset = next
		}
		lost := leaseLost()
		stopRenewal()
		if lost {
			b.ready.Store(false)
			b.log.Printf("polling lease lost while handling getUpdates response")
			if !waitPollRetry(ctx, time.Second) {
				return
			}
		}
	}
}

func startPollingLeaseRenewal(ctx context.Context, lease *LeaseCoordinator) (context.Context, func() bool, func()) {
	if lease == nil {
		return ctx, func() bool { return false }, func() {}
	}
	requestCtx, cancel := context.WithCancel(ctx)
	ttl := lease.TTL
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	interval := ttl / 3
	if interval <= 0 {
		interval = time.Millisecond
	}
	var lost atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-requestCtx.Done():
				return
			case now := <-ticker.C:
				acquired, err := lease.Renew(now)
				if err != nil || !acquired {
					lost.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	stop := func() {
		cancel()
		<-done
	}
	return requestCtx, lost.Load, stop
}

func waitPollRetry(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		delay = time.Millisecond
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func persistOffset(path string, offset int64) error {
	if offset < 0 {
		return errors.New("polling offset must not be negative")
	}
	if err := ensureParent(path); err != nil {
		return err
	}
	tmp := path + ".tmp"
	record := make([]byte, 20)
	copy(record[:4], "LGO1")
	binary.BigEndian.PutUint64(record[4:12], uint64(offset))
	binary.BigEndian.PutUint32(record[12:16], crc32.ChecksumIEEE(record[:12]))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(record); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = dir.Sync()
	if closeErr := dir.Close(); err == nil {
		err = closeErr
	}
	return err
}

func decodePollingOffset(data []byte) (int64, error) {
	if len(data) == 20 && string(data[:4]) == "LGO1" {
		if crc32.ChecksumIEEE(data[:12]) != binary.BigEndian.Uint32(data[12:16]) {
			return 0, errors.New("polling offset checksum mismatch")
		}
		offset := binary.BigEndian.Uint64(data[4:12])
		if offset > uint64(^uint64(0)>>1) {
			return 0, errors.New("polling offset is out of range")
		}
		return int64(offset), nil
	}
	// Accept the previous decimal format so upgrades do not reset polling progress.
	legacy := strings.TrimSpace(string(data))
	if legacy == "" {
		return 0, errors.New("empty polling offset")
	}
	offset, err := strconv.ParseInt(legacy, 10, 64)
	if err != nil || offset < 0 {
		return 0, errors.New("invalid polling offset")
	}
	return offset, nil
}
func (b *Bot) Close() error {
	if b.spool != nil {
		_ = b.spool.close()
	}
	if b.dead != nil {
		return b.dead.close()
	}
	return nil
}
func Run(ctx context.Context, b *Bot) error {
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return b.Serve(ctx)
}

type spool struct {
	mu   sync.Mutex
	f    *os.File
	path string
}

func openSpool(path string) (*spool, error) {
	if err := ensureParent(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	return &spool{f: f, path: path}, nil
}
func (s *spool) append(u Update) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, e := json.Marshal(u)
	if e != nil {
		return e
	}
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(v)))
	if _, e = s.f.Write(append(n[:], v...)); e != nil {
		return e
	}
	return s.f.Sync()
}
func (s *spool) remove(updateID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.f.Sync(); err != nil {
		return err
	}
	input, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer input.Close()
	tmp := s.path + ".tmp"
	output, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	keep := func(u Update) error {
		if u.UpdateID == updateID {
			return nil
		}
		v, e := json.Marshal(u)
		if e != nil {
			return e
		}
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(v)))
		_, e = output.Write(append(n[:], v...))
		return e
	}
	err = Replay(s.path, keep)
	if closeErr := output.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err = os.Rename(tmp, s.path); err != nil {
		return err
	}
	_ = s.f.Close()
	s.f, err = os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	return err
}
func (s *spool) close() error { s.mu.Lock(); defer s.mu.Unlock(); return s.f.Close() }
func Replay(path string, fn func(Update) error) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		var n [4]byte
		if _, e = io.ReadFull(r, n[:]); e != nil {
			if e == io.EOF {
				return nil
			}
			return e
		}
		v := make([]byte, binary.BigEndian.Uint32(n[:]))
		if _, e = io.ReadFull(r, v); e != nil {
			return e
		}
		var u Update
		if e = json.Unmarshal(v, &u); e != nil {
			return e
		}
		if e = fn(u); e != nil {
			return e
		}
	}
}
func TLSConfig(certFile, keyFile, caFile string, mutual bool) (*tls.Config, error) {
	cert, e := tls.LoadX509KeyPair(certFile, keyFile)
	if e != nil {
		return nil, e
	}
	c := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	if mutual && caFile != "" {
		pem, e := os.ReadFile(caFile)
		if e != nil {
			return nil, e
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid CA PEM")
		}
		c.ClientCAs = pool
		c.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return c, nil
}
