package ddb

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The TTL sweep removes exactly the expired items, in big and small
// partitions, and never holds the table lock long enough to stall traffic.
//
// The limit on the wait is a share of the sweep's own time, not a number of milliseconds, so it
// means the same on a slow machine: a sweep that kept the lock would make a read wait for most of
// it. A shared CI runner can also pause the whole process at any moment, so a long wait counts only
// if it happens in every one of three sweeps. A sweep that keeps the lock does it every time.
func TestSweepTTLInSteps(t *testing.T) {
	const tries = 3
	for i := 1; ; i++ {
		took, worst := sweepUnderReads(t)
		t.Logf("sweep of 250k items took %v; the longest read during it waited %v", took, worst)
		if worst <= took/4 {
			return
		}
		if i == tries {
			t.Fatalf("a read waited %v of a %v sweep, and more than a quarter of each of %d sweeps", worst, took, tries)
		}
	}
}

// sweepUnderReads fills a table, sweeps it while another goroutine reads from it, checks what is
// left, and returns how long the sweep took and the longest that one read waited.
func sweepUnderReads(t *testing.T) (took, longest time.Duration) {
	t.Helper()
	db := New()
	now := time.Unix(2_000_000_000, 0)
	db.Now = func() time.Time { return now }
	db.CreateTable(TableDef{Name: "w", Hash: KeyDef{"key", KS}, Range: &KeyDef{"seq", KS}, TTLAttr: "ttl"})
	expired, kept := 0, 0
	put := func(key string, i int) {
		ttl := now.Unix() + 3600
		if i%3 == 0 {
			ttl = now.Unix() - 10
			expired++
		} else {
			kept++
		}
		if _, err := db.PutItem(PutInput{Table: "w", Item: NewMap("key", S(key), "seq", S(fmt.Sprintf("%09d", i)),
			"ttl", Int(ttl), "body", S("x"))}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 200_000; i++ { // one hot partition, like a webhook key under load
		put("hot", i)
	}
	for i := 0; i < 50_000; i++ { // many small ones, like recon groups
		put(fmt.Sprintf("k%d", i), i)
	}

	// Measure how long a plain read waits while the sweep runs.
	var worst int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			t0 := time.Now()
			db.GetItem(GetInput{Table: "w", Key: NewMap("key", S("hot"), "seq", S("000000001"))})
			if d := int64(time.Since(t0)); d > atomic.LoadInt64(&worst) {
				atomic.StoreInt64(&worst, d)
			}
		}
	}()
	t0 := time.Now()
	n := db.SweepTTL()
	took = time.Since(t0)
	close(stop)
	wg.Wait()

	if n != expired {
		t.Fatalf("removed %d, want %d", n, expired)
	}
	if got := db.Table("w").ItemCount(); got != kept {
		t.Fatalf("%d items left, want %d", got, kept)
	}
	return took, time.Duration(atomic.LoadInt64(&worst))
}
