package llgo

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeQueueRecoversUnacknowledgedUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.spool")
	q := &RuntimeQueue{SpoolPath: path, Capacity: 4}
	if err := q.Open(); err != nil {
		t.Fatal(err)
	}
	want := RuntimeUpdate{ID: 7, Kind: "telegram.update", Payload: []byte(`{"update_id":7}`)}
	if !q.Push(want) {
		t.Fatal("push rejected")
	}
	q2 := &RuntimeQueue{SpoolPath: path, Capacity: 4}
	if err := q2.Open(); err != nil {
		t.Fatal(err)
	}
	got, ok := q2.Pop(context.Background())
	if !ok || got.ID != want.ID || string(got.Payload) != string(want.Payload) {
		t.Fatalf("recovered = %#v, %v", got, ok)
	}
}

func TestRuntimeQueueTruncatesIncompleteTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.spool")
	q := &RuntimeQueue{SpoolPath: path, Capacity: 4}
	if err := q.Open(); err != nil {
		t.Fatal(err)
	}
	if !q.Push(RuntimeUpdate{ID: 7, Kind: "valid", Payload: []byte("payload")}) {
		t.Fatal("push rejected")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	validSize := info.Size()
	var tail [17]byte
	binary.BigEndian.PutUint32(tail[:4], 3)
	binary.BigEndian.PutUint32(tail[4:8], 5)
	binary.BigEndian.PutUint64(tail[8:16], 8)
	tail[16] = 'x' // partial kind field simulates a crash during append
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(tail[:]); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	recovered := &RuntimeQueue{SpoolPath: path, Capacity: 4}
	if err := recovered.Open(); err != nil {
		t.Fatalf("Open() failed to recover incomplete tail: %v", err)
	}
	got, ok := recovered.Pop(context.Background())
	if !ok || got.ID != 7 || got.Kind != "valid" {
		t.Fatalf("recovered update = %#v, %v", got, ok)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != validSize {
		t.Fatalf("spool size after recovery = %d, want %d", info.Size(), validSize)
	}
}

func TestRuntimeQueueAckFailureRetainsInflightUpdate(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "queue")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "updates.spool")
	q := &RuntimeQueue{SpoolPath: path, Capacity: 4}
	if err := q.Open(); err != nil {
		t.Fatal(err)
	}
	if !q.Push(RuntimeUpdate{ID: 8, Kind: "test"}) {
		t.Fatal("push rejected")
	}
	if _, ok := q.Pop(context.Background()); !ok {
		t.Fatal("pop failed")
	}
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := q.Ack(8); err == nil {
		t.Fatal("Ack() succeeded while its spool directory was unavailable")
	}
	if stats := q.Stats(); stats.Inflight != 1 {
		t.Fatalf("inflight after failed Ack() = %d, want 1", stats.Inflight)
	}
	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	if err := q.Ack(8); err != nil {
		t.Fatalf("Ack() after restoring spool directory: %v", err)
	}
}

func TestWorkerPoolRetriesAndDeadLetters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dead.spool")
	q := &RuntimeQueue{Capacity: 2}
	var calls atomic.Int32
	pool := &WorkerPool{Queue: q, Workers: 1, MaxRetries: 1, RetryBase: time.Millisecond, DeadLetters: &DeadLetterQueue{Path: path}, Handler: func(context.Context, RuntimeUpdate) error { calls.Add(1); return errors.New("broken") }}
	if !q.Push(RuntimeUpdate{ID: 1, Kind: "x"}) {
		t.Fatal("push rejected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := pool.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for pool.Failed.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond * 5)
	}
	pool.Stop()
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	letters, err := pool.DeadLetters.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(letters) != 1 || letters[0].Update.ID != 1 {
		t.Fatalf("dead letters = %#v", letters)
	}
}

func TestWorkerPoolRetainsFailureWhenDeadLetterUnavailable(t *testing.T) {
	q := &RuntimeQueue{Capacity: 2}
	if !q.Push(RuntimeUpdate{ID: 9, Kind: "test"}) {
		t.Fatal("push rejected")
	}
	called := make(chan struct{}, 1)
	pool := &WorkerPool{Queue: q, Workers: 1, Handler: func(context.Context, RuntimeUpdate) error {
		select {
		case called <- struct{}{}:
		default:
		}
		return errors.New("handler failed")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := pool.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("handler was not called")
	}
	pool.Stop()
	if stats := q.Stats(); stats.Depth != 1 || stats.Inflight != 0 {
		t.Fatalf("failed update was not retained: %#v", stats)
	}
}

func TestWorkerPoolDuplicateStartIsIdempotent(t *testing.T) {
	q := &RuntimeQueue{Capacity: 2}
	if !q.Push(RuntimeUpdate{ID: 10, Kind: "test"}) {
		t.Fatal("push rejected")
	}
	entered := make(chan struct{}, 1)
	pool := &WorkerPool{Queue: q, Workers: 1, Handler: func(context.Context, RuntimeUpdate) error {
		entered <- struct{}{}
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := pool.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.Start(ctx); err != nil {
		t.Fatalf("duplicate Start() returned an error: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("handler was not called")
	}
	pool.Stop()
	if stats := q.Stats(); stats.Depth != 0 || stats.Inflight != 0 {
		t.Fatalf("queue after stop = %#v", stats)
	}
	if pool.started {
		t.Fatal("worker pool lifecycle state was not reset by Stop()")
	}
}

func TestLeaseCoordinatorOwnershipAndRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	a := &LeaseCoordinator{NodeID: "a", Path: path, TTL: time.Minute}
	b := &LeaseCoordinator{NodeID: "b", Path: path, TTL: time.Minute}
	if ok, err := a.Acquire(time.Now()); err != nil || !ok {
		t.Fatalf("a acquire = %v, %v", ok, err)
	}
	if ok, err := b.Acquire(time.Now()); err != nil || ok {
		t.Fatalf("b acquire = %v, %v", ok, err)
	}
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Acquire(time.Now()); err != nil || !ok {
		t.Fatalf("b takeover = %v, %v", ok, err)
	}
}

func TestPolicyHooksNarrowAdmissionAndACLRecords(t *testing.T) {
	called := false
	hooks := PolicyHooks{Transform: func(_ context.Context, p []byte) ([]byte, error) { called = true; return p, nil }, Middleware: func(context.Context, []byte) (bool, error) { return false, nil }}
	if _, err := hooks.Apply(context.Background(), []byte(`{}`)); err == nil || !called {
		t.Fatalf("hooks result = %v, called=%v", err, called)
	}
	acl := NewACL()
	acl.Grant("operator", "send")
	if !acl.Check("operator", "send") || acl.Check("guest", "send") {
		t.Fatal("ACL decision incorrect")
	}
	if len(acl.Audit.Snapshot()) != 2 {
		t.Fatal("ACL audit was not recorded")
	}
}

func TestAuditLogSanitizesRecordDelimiters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.tsv")
	audit := &AuditLog{Path: path}
	if err := audit.Record("principal\tinside\rreturn\nline", "send\twrite\rnow\n", "blocked\tallowed\r\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSuffix(string(data), "\n")
	if strings.ContainsAny(line, "\r\n") {
		t.Fatalf("audit record contains a record delimiter: %q", line)
	}
	fields := strings.Split(line, "\t")
	if len(fields) != 4 {
		t.Fatalf("audit record has %d columns, want 4: %q", len(fields), line)
	}
	want := []string{"principal inside return line", "send write now ", "blocked allowed  "}
	for i := range want {
		if fields[i+1] != want[i] {
			t.Errorf("field %d = %q, want %q", i+1, fields[i+1], want[i])
		}
	}
	entries := audit.Snapshot()
	if len(entries) != 1 || entries[0].Principal != want[0] || entries[0].Action != want[1] || entries[0].Decision != want[2] {
		t.Fatalf("audit snapshot = %#v", entries)
	}
}

func TestPolicyRateDecisionEnforcesBucketCostDeterministically(t *testing.T) {
	limiter := &requestPacer{}
	now := time.Unix(100, 0)
	decision := PolicyRateDecision{Allow: true, Bucket: "updates", Cost: 2}
	authorizeCalls := 0
	hooks := PolicyHooks{
		Authorize: func(context.Context, string, string, []byte) (bool, error) {
			authorizeCalls++
			return true, nil
		},
		RateDecision: func(context.Context, []byte) (PolicyRateDecision, error) { return decision, nil },
		AdmitRate: func(bucket string, cost int) bool {
			return limiter.allowBucketAt(bucket, cost, 3, now)
		},
	}
	if _, err := hooks.Apply(context.Background(), []byte(`{}`)); err != nil {
		t.Fatalf("first weighted admission failed: %v", err)
	}
	if _, err := hooks.Apply(context.Background(), []byte(`{}`)); !errors.Is(err, ErrPolicyRateLimited) {
		t.Fatalf("second weighted admission error = %v, want rate denial", err)
	}
	decision.Cost = 1
	if _, err := hooks.Apply(context.Background(), []byte(`{}`)); err != nil {
		t.Fatalf("remaining token was not admitted: %v", err)
	}
	decision.Bucket = "other"
	decision.Cost = 2
	if _, err := hooks.Apply(context.Background(), []byte(`{}`)); err != nil {
		t.Fatalf("independent bucket was not admitted: %v", err)
	}
	if authorizeCalls != 4 {
		t.Fatalf("authorization calls = %d, want 4", authorizeCalls)
	}
}

func TestPolicyRateLimiterRefillsAndFailsClosed(t *testing.T) {
	limiter := &requestPacer{}
	start := time.Unix(200, 0)
	if !limiter.allowBucketAt("updates", 2, 2, start) {
		t.Fatal("initial full bucket denied cost 2")
	}
	if limiter.allowBucketAt("updates", 1, 2, start) {
		t.Fatal("empty bucket admitted another token")
	}
	if !limiter.allowBucketAt("updates", 1, 2, start.Add(500*time.Millisecond)) {
		t.Fatal("bucket did not refill one token after 500ms")
	}
	if limiter.allowBucketAt("updates", 3, 2, start.Add(time.Second)) {
		t.Fatal("cost larger than bucket capacity was admitted")
	}

	hooks := PolicyHooks{RateDecision: func(context.Context, []byte) (PolicyRateDecision, error) {
		return PolicyRateDecision{Allow: true, Bucket: "updates", Cost: 1}, nil
	}}
	if _, err := hooks.Apply(context.Background(), []byte(`{}`)); err == nil {
		t.Fatal("policy with no limiter did not fail closed")
	}
	admissionCalled := false
	rateDenied := PolicyHooks{
		RateDecision: func(context.Context, []byte) (PolicyRateDecision, error) {
			return PolicyRateDecision{Allow: false, Bucket: "updates", Cost: 1}, nil
		},
		AdmitRate: func(string, int) bool {
			admissionCalled = true
			return true
		},
	}
	if _, err := rateDenied.Apply(context.Background(), []byte(`{}`)); !errors.Is(err, ErrPolicyRateLimited) || admissionCalled {
		t.Fatalf("explicit policy denial = %v, limiter called=%v", err, admissionCalled)
	}
	denying := PolicyHooks{Authorize: func(context.Context, string, string, []byte) (bool, error) {
		return false, nil
	}, RateDecision: hooks.RateDecision}
	if _, err := denying.Apply(context.Background(), []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "authorization") {
		t.Fatalf("authorization denial = %v, want authorization rejection before rate admission", err)
	}
}

func TestWebhookRateBucketRunsAfterAuthorization(t *testing.T) {
	authorized := false
	authorizeCalls := 0
	bot := &Bot{
		cfg:   Config{PolicyRateCapacity: 1, WebhookSecret: "test-secret"},
		queue: make(chan Update, 2),
	}
	bot.cfg.Hooks = PolicyHooks{
		Authorize: func(context.Context, string, string, []byte) (bool, error) {
			authorizeCalls++
			return authorized, nil
		},
		RateDecision: func(context.Context, []byte) (PolicyRateDecision, error) {
			return PolicyRateDecision{Allow: true, Bucket: "inbound", Cost: 1}, nil
		},
	}
	request := func(id string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		body := strings.NewReader(`{"update_id":` + id + `}`)
		req := httptest.NewRequest(http.MethodPost, "/", body)
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "test-secret")
		bot.webhook(recorder, req)
		return recorder
	}
	if got := request("10").Code; got != http.StatusForbidden {
		t.Fatalf("unauthorized webhook status = %d, want 403", got)
	}
	authorized = true
	if got := request("11").Code; got != http.StatusAccepted {
		t.Fatalf("first authorized webhook status = %d, want 202", got)
	}
	if got := request("12").Code; got != http.StatusTooManyRequests {
		t.Fatalf("exhausted bucket webhook status = %d, want 429", got)
	}
	if authorizeCalls != 3 || len(bot.queue) != 1 {
		t.Fatalf("authorization calls=%d queued=%d, want 3 and 1", authorizeCalls, len(bot.queue))
	}
}

func TestTLSConfigRejectsMissingFiles(t *testing.T) {
	if _, err := ReloadingTLSConfig("missing-cert", "missing-key", "", false); err == nil {
		t.Fatal("missing TLS files accepted")
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "missing")); !os.IsNotExist(err) {
		t.Fatal("test setup unexpected")
	}
}
