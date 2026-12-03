package llgo

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClusterHeartbeatAndDeterministicOwnership(t *testing.T) {
	cluster := NewCluster()
	cluster.Upsert(Node{ID: "b", Healthy: true})
	cluster.Upsert(Node{ID: "a", Healthy: true})
	cluster.Upsert(Node{ID: "stale", Healthy: true, LastSeen: time.Now().Add(-31 * time.Second)})
	leader, ok := cluster.Leader()
	if !ok || leader.ID != "a" {
		t.Fatalf("Leader() = %#v, %v; want a", leader, ok)
	}
	if cluster.Heartbeat("missing", time.Now()) {
		t.Fatal("Heartbeat accepted an unregistered node")
	}
	if !cluster.Heartbeat("stale", time.Now()) {
		t.Fatal("Heartbeat rejected a registered node")
	}
	if owner1, ok := cluster.Owner("key"); !ok {
		t.Fatal("Owner() found no healthy member")
	} else if owner2, ok := cluster.Owner("key"); !ok || owner1.ID != owner2.ID {
		t.Fatalf("ownership was not deterministic: %q then %q", owner1.ID, owner2.ID)
	}
	cluster.Remove("a")
	if leader, ok := cluster.Leader(); !ok || leader.ID != "b" {
		t.Fatalf("Leader() after remove = %#v, %v; want b", leader, ok)
	}
}

func TestLeaseCoordinatorConcurrentOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	start := make(chan struct{})
	results := make(chan bool, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"node-a", "node-b"} {
		coordinator := &LeaseCoordinator{NodeID: id, Path: path, TTL: time.Minute}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			acquired, err := coordinator.Acquire(time.Unix(100, 0))
			results <- acquired
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	owners := 0
	for acquired := range results {
		if acquired {
			owners++
		}
	}
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Acquire() error: %v", err)
		}
	}
	if owners != 1 {
		t.Fatalf("concurrent acquisitions produced %d owners; want exactly one", owners)
	}
}

func TestLeaseCoordinatorExpiryAndRenewal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	start := time.Unix(1_700_000_000, 0)
	a := &LeaseCoordinator{NodeID: "a", Path: path, TTL: 10 * time.Second}
	b := &LeaseCoordinator{NodeID: "b", Path: path, TTL: 10 * time.Second}
	if ok, err := a.Acquire(start); err != nil || !ok {
		t.Fatalf("initial Acquire() = %v, %v", ok, err)
	}
	if ok, err := b.Acquire(start.Add(8 * time.Second)); err != nil || ok {
		t.Fatalf("active lease takeover = %v, %v; want denied", ok, err)
	}
	if ok, err := a.Renew(start.Add(9 * time.Second)); err != nil || !ok {
		t.Fatalf("Renew() = %v, %v", ok, err)
	}
	if ok, err := b.Acquire(start.Add(10 * time.Second)); err != nil || ok {
		t.Fatalf("takeover before renewed expiry = %v, %v; want denied", ok, err)
	}
	if ok, err := b.Acquire(start.Add(19 * time.Second)); err != nil || !ok {
		t.Fatalf("takeover at expiry = %v, %v; want acquired", ok, err)
	}
	if err := a.Release(); err == nil {
		t.Fatal("former owner removed a successor's lease")
	}
	if err := b.Release(); err != nil {
		t.Fatalf("current owner Release() = %v", err)
	}
}

func TestLeaseCoordinatorRejectsMalformedRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	if err := os.WriteFile(path, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	coordinator := &LeaseCoordinator{NodeID: "node", Path: path, TTL: time.Minute}
	if acquired, err := coordinator.Acquire(time.Now()); err == nil || acquired {
		t.Fatalf("malformed lease Acquire() = %v, %v; want an error", acquired, err)
	}
}

func TestLeaseCoordinatorReadsLegacyLGL1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lease")
	now := time.Unix(1_700_000_000, 0)
	record := make([]byte, 12+len("legacy-owner"))
	copy(record, "LGL1")
	binary.BigEndian.PutUint64(record[4:12], uint64(now.Add(time.Minute).UnixNano()))
	copy(record[12:], "legacy-owner")
	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}
	other := &LeaseCoordinator{NodeID: "other", Path: path, TTL: time.Minute}
	if acquired, err := other.Acquire(now); err != nil || acquired {
		t.Fatalf("legacy lease conflict = %v, %v; want denied", acquired, err)
	}
	owner := &LeaseCoordinator{NodeID: "legacy-owner", Path: path, TTL: time.Minute}
	if acquired, err := owner.Renew(now); err != nil || !acquired {
		t.Fatalf("legacy owner renewal = %v, %v", acquired, err)
	}
	if err := owner.Release(); err != nil {
		t.Fatalf("release migrated lease: %v", err)
	}
}

func sharedOwnerForTest(coordinator *SharedQueueCoordinator, update RuntimeUpdate) string {
	return coordinator.owner(fmt.Sprintf("%s:%d", update.Kind, update.ID))
}

func TestSharedQueueConcurrentOwnership(t *testing.T) {
	dir := t.TempDir()
	queueA := &RuntimeQueue{Capacity: 256, SpoolPath: filepath.Join(t.TempDir(), "node-a.spool")}
	queueB := &RuntimeQueue{Capacity: 256, SpoolPath: filepath.Join(t.TempDir(), "node-b.spool")}
	if err := queueA.Open(); err != nil {
		t.Fatal(err)
	}
	if err := queueB.Open(); err != nil {
		t.Fatal(err)
	}
	backend := &FileSharedQueueBackend{Dir: dir}
	a := &SharedQueueCoordinator{NodeID: "a", Members: []string{"a", "b"}, Backend: backend, Local: queueA}
	b := &SharedQueueCoordinator{NodeID: "b", Members: []string{"a", "b"}, Backend: backend, Local: queueB}
	const count = 200
	var wg sync.WaitGroup
	for i := 1; i <= count; i++ {
		update := RuntimeUpdate{ID: int64(i), Kind: "event", Payload: []byte(fmt.Sprintf("payload-%d", i))}
		sender := a
		if i%2 == 0 {
			sender = b
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !sender.Enqueue(update) {
				t.Errorf("enqueue of update %d failed", update.ID)
			}
		}()
	}
	wg.Wait()
	if _, err := a.DrainOwnedErr(); err != nil {
		t.Fatalf("drain node a: %v", err)
	}
	if _, err := b.DrainOwnedErr(); err != nil {
		t.Fatalf("drain node b: %v", err)
	}
	seen := map[int64]bool{}
	for _, queue := range []*RuntimeQueue{queueA, queueB} {
		for queue.Stats().Depth > 0 {
			update, ok := queue.Pop(context.Background())
			if !ok {
				break
			}
			if seen[update.ID] {
				t.Fatalf("update %d was delivered to more than one owner", update.ID)
			}
			seen[update.ID] = true
			if err := queue.Ack(update.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(seen) != count {
		t.Fatalf("delivered %d unique updates; want %d", len(seen), count)
	}
}

func TestSharedQueueDrainRecoversAfterLocalAdmissionFailure(t *testing.T) {
	dir := t.TempDir()
	backend := &FileSharedQueueBackend{Dir: dir}
	localFull := &RuntimeQueue{Capacity: 1, SpoolPath: filepath.Join(t.TempDir(), "full.spool")}
	if err := localFull.Open(); err != nil {
		t.Fatal(err)
	}
	if !localFull.Push(RuntimeUpdate{ID: 900, Kind: "local"}) {
		t.Fatal("could not fill local queue")
	}
	a := &SharedQueueCoordinator{NodeID: "a", Members: []string{"a", "b"}, Backend: backend, Local: &RuntimeQueue{Capacity: 4}}
	b := &SharedQueueCoordinator{NodeID: "b", Members: []string{"a", "b"}, Backend: backend, Local: localFull}
	update := RuntimeUpdate{ID: 77, Kind: "event", Payload: []byte("recover-me")}
	if sharedOwnerForTest(a, update) != "b" {
		update.ID = 78
		for sharedOwnerForTest(a, update) != "b" {
			update.ID++
		}
	}
	if !a.Enqueue(update) {
		t.Fatal("remote shared-queue enqueue failed")
	}
	if moved, err := b.DrainOwnedErr(); err != nil || moved != 0 {
		t.Fatalf("drain with full local queue = %d, %v; want retained update", moved, err)
	}
	_, drainPath, err := backend.paths("b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(drainPath); err != nil {
		t.Fatalf("unaccepted shared drain was not retained for recovery: %v", err)
	}

	recovered := &RuntimeQueue{Capacity: 4, SpoolPath: filepath.Join(t.TempDir(), "recovered.spool")}
	if err := recovered.Open(); err != nil {
		t.Fatal(err)
	}
	restarted := &SharedQueueCoordinator{NodeID: "b", Members: []string{"a", "b"}, Backend: backend, Local: recovered}
	if moved, err := restarted.DrainOwnedErr(); err != nil || moved != 1 {
		t.Fatalf("recovered drain = %d, %v; want one update", moved, err)
	}
	got, ok := recovered.Pop(context.Background())
	if !ok || got.ID != update.ID || string(got.Payload) != string(update.Payload) {
		t.Fatalf("recovered update = %#v, %v; want %#v", got, ok, update)
	}
}

func TestWorkerPoolDrainsSharedQueueCoordinator(t *testing.T) {
	dir := t.TempDir()
	localA := &RuntimeQueue{Capacity: 8, SpoolPath: filepath.Join(t.TempDir(), "producer.spool")}
	localB := &RuntimeQueue{Capacity: 8, SpoolPath: filepath.Join(t.TempDir(), "worker.spool")}
	coordinatorA := &SharedQueueCoordinator{NodeID: "a", Members: []string{"a", "b"}, Backend: &FileSharedQueueBackend{Dir: dir}, Local: localA}
	coordinatorB := &SharedQueueCoordinator{NodeID: "b", Members: []string{"a", "b"}, Backend: &FileSharedQueueBackend{Dir: dir}, Local: localB}
	update := RuntimeUpdate{ID: 1, Kind: "event", Payload: []byte("runtime-integration")}
	for sharedOwnerForTest(coordinatorA, update) != "b" {
		update.ID++
	}
	delivered := make(chan RuntimeUpdate, 1)
	pool := &WorkerPool{
		Queue: localB, SharedQueue: coordinatorB, Workers: 1,
		Handler: func(_ context.Context, update RuntimeUpdate) error {
			delivered <- update
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := pool.Start(ctx); err != nil {
		t.Fatalf("WorkerPool.Start() = %v", err)
	}
	defer pool.Stop()
	if !coordinatorA.Enqueue(update) {
		t.Fatal("remote shared enqueue failed")
	}
	select {
	case got := <-delivered:
		if got.ID != update.ID || string(got.Payload) != string(update.Payload) {
			t.Fatalf("worker received %#v; want %#v", got, update)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WorkerPool did not receive the shared inbox update")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestBotPollingLeaseRenewsAndTransfersOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "polling.lease")
	requests := make(chan string, 8)
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		parts := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
		token := strings.TrimPrefix(parts[0], "bot")
		requests <- token
		<-request.Context().Done()
		return nil, request.Context().Err()
	})
	newPollingBot := func(token, node string) *Bot {
		bot, err := New(Config{
			Token: token, Mode: "polling", PollingNodeID: node,
			PollingLeasePath: path, PollingLeaseTTL: 600 * time.Millisecond,
		}, func(context.Context, Update, *Bot) error { return nil })
		if err != nil {
			t.Fatalf("New(%s) = %v", node, err)
		}
		bot.http = &http.Client{Transport: transport}
		return bot
	}
	a, b := newPollingBot("token-a", "node-a"), newPollingBot("token-b", "node-b")
	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan struct{})
	go func() { a.poll(ctxA); close(doneA) }()
	select {
	case token := <-requests:
		if token != "token-a" {
			t.Fatalf("first poll token = %q; want token-a", token)
		}
	case <-time.After(time.Second):
		cancelA()
		t.Fatal("first poller did not acquire the lease")
	}

	ctxB, cancelB := context.WithCancel(context.Background())
	doneB := make(chan struct{})
	go func() { b.poll(ctxB); close(doneB) }()
	// This exceeds the configured lease TTL; only periodic renewal can preserve A's ownership.
	select {
	case token := <-requests:
		cancelA()
		cancelB()
		t.Fatalf("competing poller %q entered getUpdates while A held the lease", token)
	case <-time.After(800 * time.Millisecond):
	}
	cancelA()
	select {
	case <-doneA:
	case <-time.After(time.Second):
		cancelB()
		t.Fatal("first poller did not stop")
	}
	select {
	case token := <-requests:
		if token != "token-b" {
			cancelB()
			t.Fatalf("takeover poll token = %q; want token-b", token)
		}
	case <-time.After(2 * time.Second):
		cancelB()
		t.Fatal("second poller did not acquire the released lease")
	}
	cancelB()
	select {
	case <-doneB:
	case <-time.After(time.Second):
		t.Fatal("second poller did not stop")
	}
}
