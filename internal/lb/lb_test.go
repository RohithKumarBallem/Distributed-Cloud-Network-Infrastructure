package lb

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func mkPool(t *testing.T, weights ...int) (*Pool, []*Backend) {
	t.Helper()
	var bs []*Backend
	for i, w := range weights {
		b, err := NewBackend(fmt.Sprintf("n%d", i), fmt.Sprintf("http://10.0.0.%d:80", i+1), w)
		if err != nil {
			t.Fatal(err)
		}
		bs = append(bs, b)
	}
	return NewPool(bs...), bs
}

func TestWeightedRoundRobinDistribution(t *testing.T) {
	pool, bs := mkPool(t, 5, 1, 1)
	bal, _ := NewBalancer(RoundRobin, pool)
	got := map[string]int{}
	for i := 0; i < 700; i++ {
		b, err := bal.Pick("")
		if err != nil {
			t.Fatal(err)
		}
		got[b.Name]++
	}
	if got[bs[0].Name] != 500 || got[bs[1].Name] != 100 || got[bs[2].Name] != 100 {
		t.Fatalf("weights not honoured exactly: %v", got)
	}
}

func TestSmoothRoundRobinInterleaves(t *testing.T) {
	pool, _ := mkPool(t, 5, 1, 1)
	bal, _ := NewBalancer(RoundRobin, pool)
	run, maxRun, last := 0, 0, ""
	for i := 0; i < 70; i++ {
		b, _ := bal.Pick("")
		if b.Name == last {
			run++
		} else {
			run, last = 1, b.Name
		}
		if run > maxRun {
			maxRun = run
		}
	}
	if maxRun > 5 {
		t.Fatalf("smooth WRR should not send more than weight in a row; longest run %d", maxRun)
	}
}

func TestLeastConnectionsPrefersIdle(t *testing.T) {
	pool, bs := mkPool(t, 1, 1, 1)
	bal, _ := NewBalancer(LeastConnections, pool)
	r0 := bs[0].Acquire()
	r1 := bs[1].Acquire()
	defer r0()
	defer r1()
	b, _ := bal.Pick("")
	if b != bs[2] {
		t.Fatalf("expected idle backend, got %s", b.Name)
	}
}

func TestIPHashStickyAndMinimalDisruption(t *testing.T) {
	pool, bs := mkPool(t, 1, 1, 1, 1)
	bal, _ := NewBalancer(IPHash, pool)
	first := map[string]string{}
	for i := 0; i < 400; i++ {
		ip := fmt.Sprintf("192.0.2.%d", i)
		b, _ := bal.Pick(ip)
		first[ip] = b.Name
		if again, _ := bal.Pick(ip); again.Name != b.Name {
			t.Fatalf("not sticky for %s", ip)
		}
	}
	bs[3].SetHealthy(false) // remove one node: only its keys may move
	moved := 0
	for ip, was := range first {
		b, _ := bal.Pick(ip)
		if b.Name == bs[3].Name {
			t.Fatal("picked unhealthy backend")
		}
		if was != bs[3].Name && b.Name != was {
			moved++
		}
	}
	if moved != 0 {
		t.Fatalf("%d keys moved that were not on the removed node", moved)
	}
}

func TestPowerOfTwoAvoidsBusy(t *testing.T) {
	pool, bs := mkPool(t, 1, 1)
	for i := 0; i < 50; i++ {
		bs[0].Acquire()
	}
	bal, _ := NewBalancer(Random2, pool)
	idle := 0
	for i := 0; i < 200; i++ {
		if b, _ := bal.Pick(""); b == bs[1] {
			idle++
		}
	}
	if idle < 150 {
		t.Fatalf("expected most picks on idle node, got %d/200", idle)
	}
}

func TestNoBackend(t *testing.T) {
	pool, bs := mkPool(t, 1)
	bs[0].SetHealthy(false)
	for _, algo := range []string{RoundRobin, LeastConnections, IPHash, Random2} {
		bal, _ := NewBalancer(algo, pool)
		if _, err := bal.Pick("x"); err != ErrNoBackend {
			t.Errorf("%s: want ErrNoBackend, got %v", algo, err)
		}
	}
	if _, err := NewBalancer("nope", pool); err == nil {
		t.Error("unknown algorithm should error")
	}
}

func TestCircuitBreakerEjectsAndRecovers(t *testing.T) {
	_, bs := mkPool(t, 1)
	b := bs[0]
	now := time.Now()
	for i := 0; i < 3; i++ {
		b.ReportResult(false, 3, 10*time.Second, now)
	}
	if b.Available(now.Add(time.Second)) {
		t.Fatal("should be ejected")
	}
	if !b.Available(now.Add(11 * time.Second)) {
		t.Fatal("should be back after cooldown")
	}
	fresh, _ := NewBackend("fresh", "http://10.9.9.9:80", 1)
	fresh.ReportResult(false, 3, time.Second, now)
	fresh.ReportResult(false, 3, time.Second, now)
	fresh.ReportResult(true, 3, time.Second, now) // success resets the streak
	fresh.ReportResult(false, 3, time.Second, now)
	if !fresh.Available(now) {
		t.Fatal("streak should have been reset")
	}
}

func TestHealthCheckerFlipsState(t *testing.T) {
	var mu sync.Mutex
	up := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !up {
			http.Error(w, "down", 503)
		}
	}))
	defer srv.Close()
	b, _ := NewBackend("n", srv.URL, 1)
	c := &Checker{Pool: NewPool(b), Rise: 2, Fall: 2}
	ctx := context.Background()

	mu.Lock()
	up = false
	mu.Unlock()
	c.CheckOnce(ctx)
	if !b.Available(time.Now()) {
		t.Fatal("one failure must not mark down (Fall=2)")
	}
	c.CheckOnce(ctx)
	if b.Available(time.Now()) {
		t.Fatal("should be down after Fall failures")
	}
	mu.Lock()
	up = true
	mu.Unlock()
	c.CheckOnce(ctx)
	if b.Available(time.Now()) {
		t.Fatal("one success must not bring it back (Rise=2)")
	}
	c.CheckOnce(ctx)
	if !b.Available(time.Now()) {
		t.Fatal("should be up after Rise successes")
	}
}

func TestPoolConcurrentUse(t *testing.T) {
	pool, _ := mkPool(t, 1, 2, 3)
	bal, _ := NewBalancer(RoundRobin, pool)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				b, err := bal.Pick("k")
				if err != nil {
					t.Error(err)
					return
				}
				rel := b.Acquire()
				rel()
			}
		}()
	}
	wg.Wait()
}
