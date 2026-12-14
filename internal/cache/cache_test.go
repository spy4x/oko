package cache

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spy4x/oko/internal/gatus"
)

func TestCache_FreshHit(t *testing.T) {
	// Pre-populate the cache directly via store + immediate Get.
	data := map[string]gatus.Status{
		"uptime-cloud|home_a": {Healthy: ptrBool(true)},
	}
	c := New(time.Minute, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		t.Fatal("fetcher should not be called on a fresh hit")
		return nil, nil
	})
	c.store([]string{"uptime-cloud|home_a"}, data)
	defer c.Stop()

	got, err := c.Get(t.Context(), []string{"uptime-cloud|home_a"})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("got %d, want 1", len(got))
	}
}

func TestCache_StaleTriggersFetch(t *testing.T) {
	var hits int32
	data := map[string]gatus.Status{
		"uptime-cloud|home_a": {Healthy: ptrBool(true)},
	}
	c := New(20*time.Millisecond, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		atomic.AddInt32(&hits, 1)
		return data, nil
	})
	defer c.Stop()

	if _, err := c.Get(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Errorf("hits=%d, want 1", hits)
	}

	// Wait past TTL, then Get should refetch.
	time.Sleep(40 * time.Millisecond)
	if _, err := c.Get(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&hits) < 2 {
		t.Errorf("hits=%d, want >=2 after TTL", hits)
	}
}

func TestCache_SingleFlight(t *testing.T) {
	// Fetcher blocks on a channel so we can hold N callers in flight.
	hold := make(chan struct{})
	var inFlight int32
	var maxInFlight int32

	c := New(time.Minute, func(ctx context.Context, _ []string) (map[string]gatus.Status, error) {
		n := atomic.AddInt32(&inFlight, 1)
		for {
			cur := atomic.LoadInt32(&maxInFlight)
			if n <= cur || atomic.CompareAndSwapInt32(&maxInFlight, cur, n) {
				break
			}
		}
		<-hold
		atomic.AddInt32(&inFlight, -1)
		return map[string]gatus.Status{}, nil
	})
	defer c.Stop()

	const N = 10
	done := make(chan struct{}, N)
	for i := 0; i < N; i++ {
		go func() {
			_, _ = c.Get(t.Context(), nil)
			done <- struct{}{}
		}()
	}

	// Give them a moment to all pile up on the single-flight lock.
	time.Sleep(50 * time.Millisecond)
	if got := atomic.LoadInt32(&maxInFlight); got != 1 {
		t.Errorf("max in-flight = %d, want 1 (single-flight)", got)
	}

	close(hold)
	for i := 0; i < N; i++ {
		<-done
	}
}

func TestCache_RefreshForcesFetch(t *testing.T) {
	var hits int32
	c := New(time.Hour, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		atomic.AddInt32(&hits, 1)
		return map[string]gatus.Status{}, nil
	})
	defer c.Stop()

	if err := c.Refresh(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Refresh(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("hits=%d, want 2", got)
	}
}

func TestCache_FetchErrorPropagated(t *testing.T) {
	want := errors.New("gatus down")
	c := New(time.Minute, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		return nil, want
	})
	defer c.Stop()

	_, err := c.Get(t.Context(), nil)
	if !errors.Is(err, want) {
		t.Errorf("got %v, want %v", err, want)
	}
}

// A key whose first fetch fails must come back on the next tick. The
// ticker used to re-fetch only the keys present in the snapshot, so a
// failed key stayed missing until restart while the ticker kept the
// snapshot "fresh" (issue #11).
func TestCache_TickerRetriesFailedKeys(t *testing.T) {
	var calls int32
	c := New(20*time.Millisecond, func(_ context.Context, keys []string) (map[string]gatus.Status, error) {
		out := map[string]gatus.Status{}
		first := atomic.AddInt32(&calls, 1) == 1
		for _, k := range keys {
			if first && k == "h|b" {
				continue // b fails on the first fetch only
			}
			out[k] = gatus.Status{Healthy: ptrBool(true)}
		}
		return out, nil
	})
	defer c.Stop()

	keys := []string{"h|a", "h|b"}
	got, err := c.Get(t.Context(), keys)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["h|b"]; ok {
		t.Fatal("h|b should be missing after the first fetch")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, ok := c.snapshot()["h|b"]; ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("ticker never retried h|b")
}

// Adding a service to the catalog changes the key set; the next Get
// must fetch instead of serving the old snapshot until the TTL ends.
func TestCache_NewKeysBypassFreshSnapshot(t *testing.T) {
	var hits int32
	c := New(time.Hour, func(_ context.Context, keys []string) (map[string]gatus.Status, error) {
		atomic.AddInt32(&hits, 1)
		out := map[string]gatus.Status{}
		for _, k := range keys {
			out[k] = gatus.Status{Healthy: ptrBool(true)}
		}
		return out, nil
	})
	defer c.Stop()

	if _, err := c.Get(t.Context(), []string{"h|a"}); err != nil {
		t.Fatal(err)
	}
	// The same set again is a hit.
	if _, err := c.Get(t.Context(), []string{"h|a"}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Get(t.Context(), []string{"h|b", "h|a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["h|b"]; !ok {
		t.Error("new key h|b not fetched")
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Errorf("hits=%d, want 2", n)
	}
}

// When gatus is unreachable every lookup fails and the snapshot is empty.
// That result is cached like any other, so visitors don't each wait out
// a full fetch timeout; the ticker retries in the background.
func TestCache_EmptyResultIsCached(t *testing.T) {
	var hits int32
	c := New(time.Hour, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		atomic.AddInt32(&hits, 1)
		return map[string]gatus.Status{}, nil
	})
	defer c.Stop()

	keys := []string{"h|a"}
	for i := 0; i < 3; i++ {
		if _, err := c.Get(t.Context(), keys); err != nil {
			t.Fatal(err)
		}
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("hits=%d, want 1", n)
	}
}

func ptrBool(b bool) *bool { return &b }

// #51: ?refresh=1 fell back to Get, which refetched from Gatus when the
// snapshot had expired, so one failed refresh hit Gatus twice. Stale must
// hand back the last snapshot without calling the fetcher.
func TestCache_StaleReturnsTheLastSnapshotWithoutFetching(t *testing.T) {
	var hits int32
	data := map[string]gatus.Status{"uptime-cloud|home_a": {Healthy: ptrBool(true)}}
	c := New(time.Minute, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		atomic.AddInt32(&hits, 1)
		return data, nil
	})
	defer c.Stop()
	c.store([]string{"uptime-cloud|home_a"}, data)
	c.mu.Lock()
	c.expiry = time.Now().Add(-time.Second) // expired, like a failed refresh
	c.mu.Unlock()

	got, ok := c.Stale([]string{"uptime-cloud|home_a"})
	if !ok {
		t.Fatal("Stale reported no snapshot for the keys it holds")
	}
	if len(got) != 1 {
		t.Errorf("got %d entries, want 1", len(got))
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Errorf("fetcher called %d times, want 0", n)
	}
}

func TestCache_StaleRejectsOtherKeys(t *testing.T) {
	c := New(time.Minute, func(_ context.Context, _ []string) (map[string]gatus.Status, error) {
		t.Fatal("fetcher should not be called")
		return nil, nil
	})
	defer c.Stop()
	c.store([]string{"a"}, map[string]gatus.Status{"a": {}})

	if _, ok := c.Stale([]string{"b"}); ok {
		t.Fatal("Stale answered for keys the snapshot was not fetched for")
	}
}
