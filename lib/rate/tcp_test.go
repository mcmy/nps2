package rate

import (
	"math"
	"testing"
	"time"
)

func TestReceiveWindowTracksRateAndRTT(t *testing.T) {
	for _, tc := range []struct {
		limit int64
		rtt   time.Duration
		want  int
	}{
		{1, 0, 16 << 10},
		{256 << 10, 0, 20971},
		{1 << 20, 0, 83886},
		{1126 << 10, 0, 92241},
		{20 << 20, 0, 1677721},
		{20 << 20, 350 * time.Millisecond, 16357785},
		{math.MaxInt64, time.Hour, math.MaxInt32},
	} {
		if got := receiveWindowBytes(tc.limit, tc.rtt); got != tc.want {
			t.Errorf("receiveWindowBytes(%d, %v) = %d, want %d", tc.limit, tc.rtt, got, tc.want)
		}
	}
}

func TestStreamChunksFollowSharedLiveLimit(t *testing.T) {
	var reg IngressRegistry
	var live LiveBudget
	policy := []Budget{live.Budget()}
	a, doneA := reg.Acquire(policy)
	defer doneA()
	b, doneB := reg.Acquire(policy)
	defer doneB()
	live.SetLimit(256 << 10)
	if size := a.chunk(); size != 2097 {
		t.Fatalf("first bulk reservation = %d", size)
	}
	if size := b.chunk(); size != 2097 {
		t.Fatalf("sibling bulk reservation = %d", size)
	}
	live.SetLimit(1126 << 10)
	if size := b.chunk(); size != 9224 {
		t.Fatalf("new limit bulk reservation = %d", size)
	}
	live.SetLimit(0)
	if size := b.chunk(); size != 32<<10 {
		t.Fatalf("unlimited reservation = %d", size)
	}
}

func TestStreamChunkSharesActiveReservations(t *testing.T) {
	var registry IngressRegistry
	var live LiveBudget
	live.SetLimit(256 << 10)
	policy := []Budget{{Key: "task", BytesPerSecond: 1 << 20}, live.Budget()}
	stream, release := registry.Acquire(policy)
	defer release()
	liveRate := live.current.Load()
	liveRate.waiters.Add(3)
	if got := stream.chunk(); got != 524 {
		t.Fatalf("four active streams at 256 KiB/s: got %d bytes", got)
	}
	liveRate.waiters.Add(-3)
	if got := stream.chunk(); got != 2097 {
		t.Fatalf("single stream after contention: got %d bytes", got)
	}
	stream.buckets[0].waiters.Add(7)
	if got := stream.chunk(); got != 1048 {
		t.Fatalf("contended task budget: got %d bytes", got)
	}
	live.SetLimit(0)
	if got := stream.chunk(); got != 1048 {
		t.Fatalf("clearing client limit changed the shared task limit: %d bytes", got)
	}
}
