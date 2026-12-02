package lb

import (
	"errors"
	"hash/fnv"
	"sort"
	"strconv"
	"sync"
	"time"
)

// ErrNoBackend is returned when no backend is available.
var ErrNoBackend = errors.New("lb: no available backend")

// Algorithm names accepted by NewBalancer.
const (
	RoundRobin       = "round_robin"       // smooth weighted round robin
	LeastConnections = "least_connections" // fewest in-flight requests, weight-adjusted
	IPHash           = "ip_hash"           // consistent hashing on a key (client IP)
	Random2          = "power_of_two"      // power of two choices
)

// Balancer picks a backend for a request. key is used by hash-based algorithms
// (typically the client IP) and ignored by the others.
type Balancer interface {
	Pick(key string) (*Backend, error)
}

// Pool is a set of backends.
type Pool struct {
	mu       sync.RWMutex
	backends []*Backend
}

func NewPool(bs ...*Backend) *Pool { return &Pool{backends: bs} }

func (p *Pool) Add(b *Backend) {
	p.mu.Lock()
	p.backends = append(p.backends, b)
	p.mu.Unlock()
}

func (p *Pool) Remove(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.backends[:0]
	for _, b := range p.backends {
		if b.Name != name {
			out = append(out, b)
		}
	}
	p.backends = out
}

// Snapshot returns the backends currently in the pool.
func (p *Pool) Snapshot() []*Backend {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return append([]*Backend(nil), p.backends...)
}

func (p *Pool) available(now time.Time) []*Backend {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*Backend, 0, len(p.backends))
	for _, b := range p.backends {
		if b.Available(now) {
			out = append(out, b)
		}
	}
	return out
}

// NewBalancer builds a balancer over pool using the named algorithm.
func NewBalancer(algo string, pool *Pool) (Balancer, error) {
	switch algo {
	case RoundRobin, "":
		return &weightedRR{pool: pool, current: map[*Backend]int{}, now: time.Now}, nil
	case LeastConnections:
		return &leastConn{pool: pool, now: time.Now}, nil
	case IPHash:
		return &ipHash{pool: pool, now: time.Now}, nil
	case Random2:
		return &p2c{pool: pool, now: time.Now, seed: uint64(time.Now().UnixNano())}, nil
	}
	return nil, errors.New("lb: unknown algorithm " + algo)
}

// --- smooth weighted round robin (the algorithm Nginx uses) -----------------

type weightedRR struct {
	mu      sync.Mutex
	pool    *Pool
	current map[*Backend]int
	now     func() time.Time
}

func (w *weightedRR) Pick(string) (*Backend, error) {
	avail := w.pool.available(w.now())
	if len(avail) == 0 {
		return nil, ErrNoBackend
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	total := 0
	var best *Backend
	for _, b := range avail {
		w.current[b] += b.Weight
		total += b.Weight
		if best == nil || w.current[b] > w.current[best] {
			best = b
		}
	}
	w.current[best] -= total
	return best, nil
}

// --- least connections --------------------------------------------------------

type leastConn struct {
	pool *Pool
	now  func() time.Time
}

func (l *leastConn) Pick(string) (*Backend, error) {
	avail := l.pool.available(l.now())
	if len(avail) == 0 {
		return nil, ErrNoBackend
	}
	best := avail[0]
	for _, b := range avail[1:] {
		// compare active/weight without division: a*wb < b*wa
		if b.Active()*int64(best.Weight) < best.Active()*int64(b.Weight) {
			best = b
		}
	}
	return best, nil
}

// --- consistent hashing -------------------------------------------------------

const vnodes = 160

type ipHash struct {
	pool *Pool
	now  func() time.Time

	mu    sync.Mutex
	sig   string
	ring  []uint32
	owner map[uint32]*Backend
}

func hash32(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s))
	return h.Sum32()
}

func (h *ipHash) rebuild(avail []*Backend) {
	sig := ""
	for _, b := range avail {
		sig += b.Name + ":" + strconv.Itoa(b.Weight) + ","
	}
	if sig == h.sig && h.ring != nil {
		return
	}
	h.sig = sig
	h.ring = h.ring[:0]
	h.owner = map[uint32]*Backend{}
	for _, b := range avail {
		for i := 0; i < vnodes*b.Weight; i++ {
			p := hash32(b.Name + "#" + strconv.Itoa(i))
			h.ring = append(h.ring, p)
			h.owner[p] = b
		}
	}
	sort.Slice(h.ring, func(i, j int) bool { return h.ring[i] < h.ring[j] })
}

func (h *ipHash) Pick(key string) (*Backend, error) {
	avail := h.pool.available(h.now())
	if len(avail) == 0 {
		return nil, ErrNoBackend
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rebuild(avail)
	k := hash32(key)
	i := sort.Search(len(h.ring), func(i int) bool { return h.ring[i] >= k })
	if i == len(h.ring) {
		i = 0
	}
	return h.owner[h.ring[i]], nil
}

// --- power of two choices -----------------------------------------------------

type p2c struct {
	pool *Pool
	now  func() time.Time
	mu   sync.Mutex
	seed uint64
}

func (p *p2c) next() uint64 { // xorshift64*
	p.mu.Lock()
	defer p.mu.Unlock()
	x := p.seed
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	p.seed = x
	return x * 2685821657736338717
}

func (p *p2c) Pick(string) (*Backend, error) {
	avail := p.pool.available(p.now())
	switch len(avail) {
	case 0:
		return nil, ErrNoBackend
	case 1:
		return avail[0], nil
	}
	// Two distinct candidates: drawing b from the remaining n-1 nodes means the
	// less loaded of two different backends always wins.
	i := p.next() % uint64(len(avail))
	j := p.next() % uint64(len(avail)-1)
	if j >= i {
		j++
	}
	a, b := avail[i], avail[j]
	if b.Active()*int64(a.Weight) < a.Active()*int64(b.Weight) {
		return b, nil
	}
	return a, nil
}
