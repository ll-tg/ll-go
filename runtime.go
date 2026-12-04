package llgo

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// RuntimeUpdate is the durable worker-boundary representation of a Telegram update.
type RuntimeUpdate struct {
	ID       int64
	Kind     string
	Payload  []byte
	Attempts int
}
type QueueStats struct {
	Depth, Inflight int
	Durable         bool
	SpoolBytes      int64
}

// RuntimeQueue is an at-least-once queue. Durable queues replay unacknowledged frames after restart.
type RuntimeQueue struct {
	mu        sync.Mutex
	items     []RuntimeUpdate
	inflight  map[int64]RuntimeUpdate
	notify    chan struct{}
	opened    bool
	err       error
	Capacity  int
	SpoolPath string
}

func (q *RuntimeQueue) init() {
	if q.inflight == nil {
		q.inflight = map[int64]RuntimeUpdate{}
	}
	if q.notify == nil {
		q.notify = make(chan struct{}, 1)
	}
}
func (q *RuntimeQueue) Open() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	if q.opened {
		return q.err
	}
	q.opened = true
	if q.SpoolPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(q.SpoolPath), 0750); err != nil {
		q.err = err
		return err
	}
	f, err := os.OpenFile(q.SpoolPath, os.O_RDWR|os.O_CREATE, 0640)
	if err != nil {
		q.err = err
		return err
	}
	defer f.Close()
	validEnd := int64(0)
	for {
		var h [16]byte
		if _, err = io.ReadFull(f, h[:]); err != nil {
			if err == io.EOF {
				break
			}
			if err == io.ErrUnexpectedEOF {
				if err = f.Truncate(validEnd); err != nil {
					q.err = fmt.Errorf("truncate queue spool tail: %w", err)
					return q.err
				}
				break
			}
			q.err = fmt.Errorf("read queue spool: %w", err)
			return q.err
		}
		kl, pl := binary.BigEndian.Uint32(h[:4]), binary.BigEndian.Uint32(h[4:8])
		if kl > 1<<20 || pl > 64<<20 {
			q.err = errors.New("queue frame too large")
			return q.err
		}
		k, p := make([]byte, kl), make([]byte, pl)
		if _, err = io.ReadFull(f, k); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				if err = f.Truncate(validEnd); err != nil {
					q.err = fmt.Errorf("truncate queue spool tail: %w", err)
					return q.err
				}
				break
			}
			q.err = fmt.Errorf("read queue kind: %w", err)
			return q.err
		}
		if _, err = io.ReadFull(f, p); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				if err = f.Truncate(validEnd); err != nil {
					q.err = fmt.Errorf("truncate queue spool tail: %w", err)
					return q.err
				}
				break
			}
			q.err = fmt.Errorf("read queue payload: %w", err)
			return q.err
		}
		q.items = append(q.items, RuntimeUpdate{ID: int64(binary.BigEndian.Uint64(h[8:])), Kind: string(k), Payload: p})
		validEnd = currentOffset(f)
	}
	return nil
}
func currentOffset(f *os.File) int64 { p, _ := f.Seek(0, io.SeekCurrent); return p }
func (q *RuntimeQueue) Push(u RuntimeUpdate) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	if !q.opened {
		if q.SpoolPath != "" {
			return false
		}
		q.opened = true
	}
	if q.err != nil {
		return false
	}
	for _, x := range q.items {
		if u.ID > 0 && x.ID == u.ID {
			return true
		}
	}
	if _, ok := q.inflight[u.ID]; u.ID > 0 && ok {
		return true
	}
	cap := q.Capacity
	if cap <= 0 {
		cap = 1024
	}
	if len(q.items)+len(q.inflight) >= cap {
		return false
	}
	if q.SpoolPath != "" && appendRuntimeFrame(q.SpoolPath, u) != nil {
		return false
	}
	q.items = append(q.items, u)
	select {
	case q.notify <- struct{}{}:
	default:
	}
	return true
}
func (q *RuntimeQueue) Pop(ctx context.Context) (RuntimeUpdate, bool) {
	q.mu.Lock()
	q.init()
	n := q.notify
	q.mu.Unlock()
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			u := q.items[0]
			q.items = q.items[1:]
			q.inflight[u.ID] = u
			q.mu.Unlock()
			return u, true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return RuntimeUpdate{}, false
		case <-n:
		}
	}
}
func (q *RuntimeQueue) Ack(id int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	u, ok := q.inflight[id]
	if !ok {
		return nil
	}
	delete(q.inflight, id)
	if q.SpoolPath == "" {
		return nil
	}
	if err := q.compactLocked(); err != nil {
		q.inflight[id] = u
		return err
	}
	return nil
}
func (q *RuntimeQueue) Nack(u RuntimeUpdate) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.inflight, u.ID)
	q.items = append(q.items, u)
	select {
	case q.notify <- struct{}{}:
	default:
	}
}
func (q *RuntimeQueue) Stats() QueueStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.init()
	s := QueueStats{Depth: len(q.items), Inflight: len(q.inflight), Durable: q.SpoolPath != ""}
	if i, e := os.Stat(q.SpoolPath); e == nil {
		s.SpoolBytes = i.Size()
	}
	return s
}
func appendRuntimeFrame(path string, u RuntimeUpdate) error {
	if len(u.Kind) > 1<<20 || len(u.Payload) > 64<<20 {
		return errors.New("queue update is too large")
	}
	var h [16]byte
	binary.BigEndian.PutUint32(h[:4], uint32(len(u.Kind)))
	binary.BigEndian.PutUint32(h[4:8], uint32(len(u.Payload)))
	binary.BigEndian.PutUint64(h[8:], uint64(u.ID))
	f, e := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if e != nil {
		return e
	}
	if _, e = f.Write(h[:]); e != nil {
		_ = f.Close()
		return e
	}
	if _, e = f.WriteString(u.Kind); e != nil {
		_ = f.Close()
		return e
	}
	if _, e = f.Write(u.Payload); e != nil {
		_ = f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		_ = f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return syncRuntimeDir(path)
}
func (q *RuntimeQueue) compactLocked() error {
	f, e := os.CreateTemp(filepath.Dir(q.SpoolPath), ".llgo-queue-")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	write := func(u RuntimeUpdate) error { return appendFrameTo(f, u) }
	for _, u := range q.items {
		if e = write(u); e != nil {
			f.Close()
			return e
		}
	}
	for _, u := range q.inflight {
		if e = write(u); e != nil {
			f.Close()
			return e
		}
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(tmp, q.SpoolPath); e != nil {
		return e
	}
	return syncRuntimeDir(q.SpoolPath)
}
func appendFrameTo(f *os.File, u RuntimeUpdate) error {
	var h [16]byte
	binary.BigEndian.PutUint32(h[:4], uint32(len(u.Kind)))
	binary.BigEndian.PutUint32(h[4:8], uint32(len(u.Payload)))
	binary.BigEndian.PutUint64(h[8:], uint64(u.ID))
	if _, e := f.Write(h[:]); e != nil {
		return e
	}
	if _, e := f.WriteString(u.Kind); e != nil {
		return e
	}
	_, e := f.Write(u.Payload)
	return e
}

// DeadLetterQueue stores terminal failures in a replayable length-delimited log.
type DeadLetter struct {
	Update RuntimeUpdate
	Error  string
}
type DeadLetterQueue struct {
	Path string
	mu   sync.Mutex
}

func (d *DeadLetterQueue) Append(u RuntimeUpdate, cause error) error {
	if d == nil || d.Path == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := os.MkdirAll(filepath.Dir(d.Path), 0750); e != nil {
		return e
	}
	f, e := os.OpenFile(d.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0640)
	if e != nil {
		return e
	}
	defer f.Close()
	msg := cause.Error()
	var h [28]byte
	binary.BigEndian.PutUint32(h[:4], uint32(len(u.Kind)))
	binary.BigEndian.PutUint32(h[4:8], uint32(len(u.Payload)))
	binary.BigEndian.PutUint32(h[8:12], uint32(len(msg)))
	binary.BigEndian.PutUint64(h[12:20], uint64(u.ID))
	binary.BigEndian.PutUint32(h[20:24], uint32(u.Attempts))
	binary.BigEndian.PutUint32(h[24:], 0x4c444c31)
	if _, e = f.Write(h[:]); e != nil {
		return e
	}
	if _, e = f.WriteString(u.Kind); e != nil {
		return e
	}
	if _, e = f.Write(u.Payload); e != nil {
		return e
	}
	if _, e = f.WriteString(msg); e != nil {
		return e
	}
	return f.Sync()
}
func (d *DeadLetterQueue) ReadAll() ([]DeadLetter, error) {
	if d == nil || d.Path == "" {
		return nil, nil
	}
	f, e := os.Open(d.Path)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	var out []DeadLetter
	for {
		var h [28]byte
		if _, e = io.ReadFull(f, h[:]); e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if binary.BigEndian.Uint32(h[24:]) != 0x4c444c31 {
			return nil, errors.New("invalid dead-letter frame")
		}
		k, p, m := make([]byte, binary.BigEndian.Uint32(h[:4])), make([]byte, binary.BigEndian.Uint32(h[4:8])), make([]byte, binary.BigEndian.Uint32(h[8:12]))
		if _, e = io.ReadFull(f, k); e != nil {
			return nil, e
		}
		if _, e = io.ReadFull(f, p); e != nil {
			return nil, e
		}
		if _, e = io.ReadFull(f, m); e != nil {
			return nil, e
		}
		out = append(out, DeadLetter{RuntimeUpdate{ID: int64(binary.BigEndian.Uint64(h[12:20])), Attempts: int(binary.BigEndian.Uint32(h[20:24])), Kind: string(k), Payload: p}, string(m)})
	}
	return out, nil
}

// WorkerPool supervises bounded retries and terminal dead-lettering.
type WorkerPool struct {
	Queue                      *RuntimeQueue
	SharedQueue                *SharedQueueCoordinator
	Handler                    func(context.Context, RuntimeUpdate) error
	DeadLetters                *DeadLetterQueue
	Workers, MaxRetries        int
	RetryBase                  time.Duration
	Processed, Failed, Retried atomic.Uint64
	cancel                     context.CancelFunc
	mu                         sync.Mutex
	started                    bool
	wg                         sync.WaitGroup
}

func (p *WorkerPool) Start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return nil
	}
	queue := p.Queue
	if queue == nil && p.SharedQueue != nil {
		queue = p.SharedQueue.Local
	}
	if queue == nil || p.Handler == nil {
		return errors.New("worker queue and handler are required")
	}
	if p.SharedQueue != nil {
		if p.SharedQueue.Local == nil {
			p.SharedQueue.Local = queue
		} else if p.SharedQueue.Local != queue {
			return errors.New("shared coordinator and worker must use the same local queue")
		}
	}
	p.Queue = queue
	if e := queue.Open(); e != nil {
		return e
	}
	n := p.Workers
	if n <= 0 {
		n = 1
	}
	pctx, c := context.WithCancel(ctx)
	p.cancel = c
	p.started = true
	if p.SharedQueue != nil {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.SharedQueue.Run(pctx)
		}()
	}
	for i := 0; i < n; i++ {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			for {
				if pctx.Err() != nil {
					return
				}
				u, ok := queue.Pop(pctx)
				if !ok {
					return
				}
				var e error
				for a := 0; ; a++ {
					u.Attempts = a + 1
					e = callRuntimeHandler(pctx, p.Handler, u)
					if e == nil {
						break
					}
					if a >= p.MaxRetries {
						break
					}
					p.Retried.Add(1)
					d := p.RetryBase
					if d <= 0 {
						d = 100 * time.Millisecond
					}
					select {
					case <-pctx.Done():
						e = pctx.Err()
						a = p.MaxRetries - 1
					case <-time.After(d * time.Duration(1<<min(a, 6))):
					}
				}
				if e != nil {
					p.Failed.Add(1)
					if pctx.Err() != nil || p.DeadLetters == nil || p.DeadLetters.Path == "" {
						if pctx.Err() == nil {
							waitRuntimeRetry(pctx, p.RetryBase, u.Attempts)
						}
						queue.Nack(u)
						if pctx.Err() != nil {
							return
						}
						continue
					}
					if deadErr := p.DeadLetters.Append(u, e); deadErr != nil {
						log.Printf("ll-go dead-letter append update=%d: %v; retaining update", u.ID, deadErr)
						waitRuntimeRetry(pctx, p.RetryBase, u.Attempts)
						queue.Nack(u)
						if pctx.Err() != nil {
							return
						}
						continue
					}
				}
				if ackErr := queue.Ack(u.ID); ackErr != nil {
					queue.Nack(u)
					log.Printf("ll-go queue ack update=%d: %v; retaining update", u.ID, ackErr)
				} else if e == nil {
					p.Processed.Add(1)
				}
			}
		}()
	}
	return nil
}
func (p *WorkerPool) Stop() {
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
	}
	cancelled := p.cancel != nil
	p.mu.Unlock()
	p.wg.Wait()
	if cancelled {
		p.mu.Lock()
		p.cancel = nil
		p.started = false
		p.mu.Unlock()
	}
}

func callRuntimeHandler(ctx context.Context, handler func(context.Context, RuntimeUpdate) error, update RuntimeUpdate) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("worker handler panic: %v", recovered)
		}
	}()
	return handler(ctx, update)
}

func waitRuntimeRetry(ctx context.Context, base time.Duration, attempts int) {
	if base <= 0 {
		base = 100 * time.Millisecond
	}
	shift := min(max(attempts-1, 0), 6)
	timer := time.NewTimer(base * time.Duration(1<<shift))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// LeaseCoordinator provides a filesystem lease for polling ownership. Cross-host
// use requires shared storage with coherent flock/rename semantics and clocks
// synchronized closely enough that nodes agree on expiry.
type LeaseCoordinator struct {
	NodeID, Path string
	TTL          time.Duration
	mu           sync.Mutex
	epoch        uint64
}

func decodeRuntimeLease(b []byte) (expires int64, epoch uint64, nodeID string, err error) {
	if len(b) >= 24 && string(b[:4]) == "LGL2" {
		nodeLen := int(binary.BigEndian.Uint32(b[20:24]))
		if nodeLen != len(b)-24 {
			return 0, 0, "", errors.New("invalid lease node ID length")
		}
		return int64(binary.BigEndian.Uint64(b[4:12])), binary.BigEndian.Uint64(b[12:20]), string(b[24:]), nil
	}
	if len(b) >= 12 && string(b[:4]) == "LGL1" {
		return int64(binary.BigEndian.Uint64(b[4:12])), 0, string(b[12:]), nil
	}
	return 0, 0, "", errors.New("invalid lease record")
}

func (c *LeaseCoordinator) lock() (*os.File, error) {
	f, err := os.OpenFile(c.Path+".lock", os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func unlockRuntimeLease(f *os.File) {
	if f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

func syncRuntimeDir(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (c *LeaseCoordinator) Acquire(now time.Time) (bool, error) {
	if c == nil || c.NodeID == "" || c.Path == "" {
		return true, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.TTL <= 0 {
		c.TTL = 15 * time.Second
	}
	if e := os.MkdirAll(filepath.Dir(c.Path), 0750); e != nil {
		return false, e
	}
	lock, e := c.lock()
	if e != nil {
		return false, e
	}
	defer unlockRuntimeLease(lock)
	b, e := os.ReadFile(c.Path)
	var epoch uint64
	if e == nil {
		expires, previousEpoch, owner, decodeErr := decodeRuntimeLease(b)
		if decodeErr != nil {
			return false, decodeErr
		}
		if time.Unix(0, expires).After(now) && owner != c.NodeID {
			return false, nil
		}
		if previousEpoch == ^uint64(0) {
			return false, errors.New("lease epoch exhausted")
		}
		epoch = previousEpoch + 1
	} else if !os.IsNotExist(e) {
		return false, e
	} else {
		epoch = 1
	}
	rec := make([]byte, 24+len(c.NodeID))
	copy(rec, "LGL2")
	binary.BigEndian.PutUint64(rec[4:12], uint64(now.Add(c.TTL).UnixNano()))
	binary.BigEndian.PutUint64(rec[12:20], epoch)
	binary.BigEndian.PutUint32(rec[20:24], uint32(len(c.NodeID)))
	copy(rec[24:], c.NodeID)
	tmp := c.Path + ".tmp"
	f, e := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0640)
	if e != nil {
		return false, e
	}
	if _, e = f.Write(rec); e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		return false, e
	}
	if e = os.Rename(tmp, c.Path); e != nil {
		return false, e
	}
	if e = syncRuntimeDir(c.Path); e != nil {
		return false, e
	}
	c.epoch = epoch
	return true, nil
}

func (c *LeaseCoordinator) Renew(now time.Time) (bool, error) { return c.Acquire(now) }

func (c *LeaseCoordinator) Release() error {
	if c == nil || c.Path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.Path), 0750); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	lock, err := c.lock()
	if err != nil {
		return err
	}
	defer unlockRuntimeLease(lock)
	b, e := os.ReadFile(c.Path)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	_, _, owner, decodeErr := decodeRuntimeLease(b)
	if decodeErr != nil {
		return decodeErr
	}
	if owner != c.NodeID {
		return errors.New("lease owned by another node")
	}
	if e := os.Remove(c.Path); e != nil {
		return e
	}
	return syncRuntimeDir(c.Path)
}

// ErrPolicyRateLimited indicates that a rate policy or its local bucket denied admission.
var ErrPolicyRateLimited = errors.New("policy rate rejected update")

// ErrPolicyRejected indicates an explicit middleware, route, or authorization denial.
var ErrPolicyRejected = errors.New("policy rejected update")

// PolicyRateDecision is the typed result of a native policy rate hook.
// Bucket is local to this process and a zero Cost defaults to one.
type PolicyRateDecision struct {
	Allow  bool
	Bucket string
	Cost   int
}

// PolicyHooks are Go-native admission hooks; hooks can only narrow admission.
type PolicyHooks struct {
	Transform    func(context.Context, []byte) ([]byte, error)
	Middleware   func(context.Context, []byte) (bool, error)
	Route        func(context.Context, []byte) (string, bool, error)
	Authorize    func(context.Context, string, string, []byte) (bool, error)
	Rate         func(context.Context, []byte) (bool, error)
	RateDecision func(context.Context, []byte) (PolicyRateDecision, error)
	AdmitRate    func(bucket string, cost int) bool
}

func (h PolicyHooks) Apply(ctx context.Context, p []byte) ([]byte, error) {
	return h.apply(ctx, p, nil)
}

func (h PolicyHooks) apply(ctx context.Context, p []byte, fallbackAdmission func(bucket string, cost int) bool) ([]byte, error) {
	p, _, err := h.applyWithRoute(ctx, p, fallbackAdmission)
	return p, err
}

// ApplyWithRoute applies the Go-native policies and returns the accepted
// route label, if the route hook selected one.
func (h PolicyHooks) ApplyWithRoute(ctx context.Context, p []byte) ([]byte, string, error) {
	return h.applyWithRoute(ctx, p, nil)
}

func (h PolicyHooks) applyWithRoute(ctx context.Context, p []byte, fallbackAdmission func(bucket string, cost int) bool) ([]byte, string, error) {
	var e error
	route := ""
	if h.Transform != nil {
		p, e = h.Transform(ctx, p)
		if e != nil {
			return nil, "", e
		}
	}
	if h.Middleware != nil {
		ok, e := h.Middleware(ctx, p)
		if e != nil {
			return nil, "", e
		}
		if !ok {
			return nil, "", fmt.Errorf("%w: middleware", ErrPolicyRejected)
		}
	}
	if h.Route != nil {
		selected, ok, e := h.Route(ctx, p)
		if e != nil {
			return nil, "", e
		}
		if !ok {
			return nil, "", fmt.Errorf("%w: route", ErrPolicyRejected)
		}
		if len(selected) > 256 {
			return nil, "", errors.New("policy route label exceeds 256 bytes")
		}
		route = selected
	}
	if h.Authorize != nil {
		ok, e := h.Authorize(ctx, "telegram", "telegram.receive", p)
		if e != nil {
			return nil, "", e
		}
		if !ok {
			return nil, "", fmt.Errorf("%w: authorization", ErrPolicyRejected)
		}
	}
	if h.Rate != nil {
		ok, e := h.Rate(ctx, p)
		if e != nil {
			return nil, "", e
		}
		if !ok {
			return nil, "", ErrPolicyRateLimited
		}
	}
	if h.RateDecision != nil {
		decision, err := h.RateDecision(ctx, p)
		if err != nil {
			return nil, "", err
		}
		if !decision.Allow {
			return nil, "", ErrPolicyRateLimited
		}
		bucket := strings.TrimSpace(decision.Bucket)
		if bucket == "" {
			bucket = "default"
		}
		if len(bucket) > 128 {
			return nil, "", errors.New("policy rate bucket exceeds 128 bytes")
		}
		cost := decision.Cost
		if cost == 0 {
			cost = 1
		}
		if cost < 0 {
			return nil, "", errors.New("policy rate cost must be positive")
		}
		admit := h.AdmitRate
		if admit == nil {
			admit = fallbackAdmission
		}
		if admit == nil {
			return nil, "", errors.New("policy rate limiter unavailable")
		}
		if !admit(bucket, cost) {
			return nil, "", ErrPolicyRateLimited
		}
	}
	return p, route, nil
}

type AuditEntry struct {
	At                          time.Time
	Principal, Action, Decision string
}
type AuditLog struct {
	mu         sync.Mutex
	Entries    []AuditEntry
	Path       string
	MaxEntries int
}

func (a *AuditLog) Record(principal, action, decision string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	sanitize := strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace
	e := AuditEntry{time.Now().UTC(), sanitize(principal), sanitize(action), sanitize(decision)}
	a.Entries = append(a.Entries, e)
	max := a.MaxEntries
	if max <= 0 {
		max = 10000
	}
	if len(a.Entries) > max {
		a.Entries = a.Entries[len(a.Entries)-max:]
	}
	if a.Path == "" {
		return nil
	}
	f, err := os.OpenFile(a.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s\t%s\t%s\t%s\n", e.At.Format(time.RFC3339Nano), e.Principal, e.Action, e.Decision)
	ce := f.Close()
	if err != nil {
		return err
	}
	return ce
}
func (a *AuditLog) Snapshot() []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]AuditEntry(nil), a.Entries...)
}

type ACL struct {
	mu     sync.RWMutex
	grants map[string]map[string]bool
	Audit  *AuditLog
}

func NewACL() *ACL { return &ACL{grants: map[string]map[string]bool{}, Audit: &AuditLog{}} }
func (a *ACL) Grant(p, c string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.grants[p] == nil {
		a.grants[p] = map[string]bool{}
	}
	a.grants[p][c] = true
}
func (a *ACL) Check(p, c string) bool {
	a.mu.RLock()
	ok := a.grants[p][c]
	a.mu.RUnlock()
	if a.Audit != nil && a.Audit.Record(p, c, func() string {
		if ok {
			return "allowed"
		}
		return "blocked"
	}()) != nil {
		return false
	}
	return ok
}

// ReloadingTLSConfig atomically swaps certificates on new handshakes and supports mTLS.
func ReloadingTLSConfig(certFile, keyFile, caFile string, mutual bool) (*tls.Config, error) {
	cert, e := tls.LoadX509KeyPair(certFile, keyFile)
	if e != nil {
		return nil, e
	}
	var mu sync.RWMutex
	var current = tls.Certificate(cert)
	var certMod, keyMod time.Time
	if info, err := os.Stat(certFile); err == nil {
		certMod = info.ModTime()
	}
	if info, err := os.Stat(keyFile); err == nil {
		keyMod = info.ModTime()
	}
	load := func() error {
		c, e := tls.LoadX509KeyPair(certFile, keyFile)
		if e != nil {
			return e
		}
		mu.Lock()
		current = c
		if info, err := os.Stat(certFile); err == nil {
			certMod = info.ModTime()
		}
		if info, err := os.Stat(keyFile); err == nil {
			keyMod = info.ModTime()
		}
		mu.Unlock()
		return nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		if ci, ce := os.Stat(certFile); ce == nil {
			if ki, ke := os.Stat(keyFile); ke == nil {
				mu.RLock()
				changed := ci.ModTime() != certMod || ki.ModTime() != keyMod
				mu.RUnlock()
				if changed {
					_ = load()
				}
			}
		}
		mu.RLock()
		defer mu.RUnlock()
		c := current
		return &c, nil
	}}
	if mutual {
		b, e := os.ReadFile(caFile)
		if e != nil {
			return nil, e
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return nil, errors.New("invalid CA PEM")
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return cfg, nil
}
