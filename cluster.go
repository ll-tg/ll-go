package llgo

import (
	"context"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

// Node is a member record. A Cluster is process-local; nodes must be supplied
// from an external registry when membership must be consistent across hosts.
type Node struct {
	ID       string
	Address  string
	Healthy  bool
	LastSeen time.Time
}

type Cluster struct {
	mu    sync.RWMutex
	nodes map[string]Node
}

func NewCluster() *Cluster { return &Cluster{nodes: map[string]Node{}} }

func (c *Cluster) Upsert(node Node) {
	if c == nil || node.ID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes == nil {
		c.nodes = map[string]Node{}
	}
	c.nodes[node.ID] = node
}

func (c *Cluster) Remove(id string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.nodes, id)
}

func (c *Cluster) HealthyNodes() []Node {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Node, 0, len(c.nodes))
	for _, node := range c.nodes {
		if node.Healthy && (node.LastSeen.IsZero() || time.Since(node.LastSeen) < 30*time.Second) {
			out = append(out, node)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (c *Cluster) Heartbeat(id string, now time.Time) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	node, ok := c.nodes[id]
	if !ok {
		return false
	}
	node.Healthy, node.LastSeen = true, now
	c.nodes[id] = node
	return true
}

func (c *Cluster) Owner(key string) (Node, bool) {
	nodes := c.HealthyNodes()
	if len(nodes) == 0 {
		return Node{}, false
	}
	var owner Node
	var best uint32
	for i, node := range nodes {
		h := fnv.New32a()
		_, _ = h.Write([]byte(key))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(node.ID))
		score := h.Sum32()
		if i == 0 || score > best {
			best, owner = score, node
		}
	}
	return owner, true
}

func (c *Cluster) Leader() (Node, bool) {
	nodes := c.HealthyNodes()
	if len(nodes) == 0 {
		return Node{}, false
	}
	return nodes[0], true
}

// SharedQueueBackend is the persistence boundary used to route updates to
// another node. Implementations must serialize writers and preserve a claimed
// inbox until its updates have been accepted by the node's local queue.
type SharedQueueBackend interface {
	Enqueue(owner string, update RuntimeUpdate) error
	Drain(owner string, local *RuntimeQueue) (int, error)
}

// FileSharedQueueBackend is suitable only when all participating nodes share
// QueueDir and that filesystem provides coherent flock and atomic rename
// semantics. It is not a network queue service and does not discover members.
type FileSharedQueueBackend struct {
	Dir string
}

func (b *FileSharedQueueBackend) paths(owner string) (inbox, drain string, err error) {
	if b == nil || b.Dir == "" || owner == "" {
		return "", "", fmt.Errorf("shared queue directory and owner are required")
	}
	name := hex.EncodeToString([]byte(owner))
	return filepath.Join(b.Dir, name+".inbox"), filepath.Join(b.Dir, name+".drain"), nil
}

func lockQueueDir(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".queue.lock"), os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, err
	}
	if err := syncRuntimeDir(filepath.Join(dir, ".queue.lock")); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func unlockQueueDir(f *os.File) {
	if f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
}

func (b *FileSharedQueueBackend) Enqueue(owner string, update RuntimeUpdate) error {
	inbox, _, err := b.paths(owner)
	if err != nil {
		return err
	}
	lock, err := lockQueueDir(b.Dir)
	if err != nil {
		return err
	}
	defer unlockQueueDir(lock)
	return appendRuntimeFrame(inbox, update)
}

func (b *FileSharedQueueBackend) Drain(owner string, local *RuntimeQueue) (int, error) {
	if local == nil {
		return 0, fmt.Errorf("local runtime queue is required")
	}
	if local.SpoolPath == "" {
		return 0, fmt.Errorf("file-backed shared queue requires a durable local spool")
	}
	if err := local.Open(); err != nil {
		return 0, err
	}
	inbox, drain, err := b.paths(owner)
	if err != nil {
		return 0, err
	}
	// Keep the shared lock until the drain is acknowledged. This prevents two
	// runtime instances configured for one owner from delivering the same file.
	lock, err := lockQueueDir(b.Dir)
	if err != nil {
		return 0, err
	}
	defer unlockQueueDir(lock)
	if _, err := os.Stat(drain); os.IsNotExist(err) {
		if err := os.Rename(inbox, drain); err != nil {
			if os.IsNotExist(err) {
				return 0, nil
			}
			return 0, err
		}
		if err := syncRuntimeDir(drain); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	q := &RuntimeQueue{Capacity: local.Capacity, SpoolPath: drain}
	if err := q.Open(); err != nil {
		return 0, err
	}
	moved := 0
	for q.Stats().Depth > 0 {
		update, ok := q.Pop(context.Background())
		if !ok {
			break
		}
		if !local.Push(update) {
			q.Nack(update)
			break
		}
		if err := q.Ack(update.ID); err != nil {
			q.Nack(update)
			return moved, err
		}
		moved++
	}
	stats := q.Stats()
	if stats.Depth == 0 && stats.Inflight == 0 {
		if err := os.Remove(drain); err != nil && !os.IsNotExist(err) {
			return moved, err
		}
		if err := syncRuntimeDir(drain); err != nil {
			return moved, err
		}
	}
	return moved, nil
}

// SharedQueueCoordinator routes by consistent hash. Membership is either the
// explicitly configured Members list or a process-local Cluster snapshot.
type SharedQueueCoordinator struct {
	NodeID   string
	Members  []string
	Cluster  *Cluster
	QueueDir string
	Backend  SharedQueueBackend
	Local    *RuntimeQueue
	mu       sync.Mutex
}

func (c *SharedQueueCoordinator) owner(key string) string {
	members := append([]string(nil), c.Members...)
	if c.Cluster != nil {
		nodes := c.Cluster.HealthyNodes()
		members = members[:0]
		for _, node := range nodes {
			members = append(members, node.ID)
		}
	}
	sort.Strings(members)
	if len(members) == 0 {
		return c.NodeID
	}
	best := ""
	var score uint32
	for _, member := range members {
		h := fnv.New32a()
		_, _ = h.Write([]byte(key))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(member))
		if candidate := h.Sum32(); best == "" || candidate > score {
			best, score = member, candidate
		}
	}
	return best
}

func (c *SharedQueueCoordinator) backend() SharedQueueBackend {
	if c.Backend != nil {
		return c.Backend
	}
	if c.QueueDir != "" {
		return &FileSharedQueueBackend{Dir: c.QueueDir}
	}
	return nil
}

func (c *SharedQueueCoordinator) Enqueue(update RuntimeUpdate) bool {
	if c == nil {
		return false
	}
	owner := c.owner(fmt.Sprintf("%s:%d", update.Kind, update.ID))
	if owner == "" || owner == c.NodeID {
		return c.Local != nil && c.Local.Push(update)
	}
	backend := c.backend()
	if backend == nil {
		return false
	}
	return backend.Enqueue(owner, update) == nil
}

func (c *SharedQueueCoordinator) DrainOwned() int {
	if c == nil || c.Local == nil || (c.QueueDir == "" && c.Backend == nil) {
		return 0
	}
	moved, _ := c.DrainOwnedErr()
	return moved
}

func (c *SharedQueueCoordinator) DrainOwnedErr() (int, error) {
	if c == nil || c.Local == nil || c.NodeID == "" {
		return 0, fmt.Errorf("shared queue node and local queue are required")
	}
	backend := c.backend()
	if backend == nil {
		return 0, fmt.Errorf("shared queue backend is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return backend.Drain(c.NodeID, c.Local)
}

func (c *SharedQueueCoordinator) Run(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = c.DrainOwnedErr()
		}
	}
}
