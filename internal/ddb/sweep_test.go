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
func TestSweepTTLInSteps(t *testing.T) {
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
	took := time.Since(t0)
	close(stop)
	wg.Wait()

	if n != expired {
		t.Fatalf("removed %d, want %d", n, expired)
	}
	if got := db.Table("w").ItemCount(); got != kept {
		t.Fatalf("%d items left, want %d", got, kept)
	}
	w := time.Duration(atomic.LoadInt64(&worst))
	t.Logf("sweep of 250k items took %v; the longest read during it waited %v", took, w)
	if w > 50*time.Millisecond {
		t.Fatalf("a read waited %v during the sweep", w)
	}
}
