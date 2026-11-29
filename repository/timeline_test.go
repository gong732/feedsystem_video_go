package repository

import (
	"slices"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestTimelineSameMillisecondMemberOrder(t *testing.T) {
	const ts = 1700000000000
	ids := []uint{9, 10, 99, 100, 999, 1000, ^uint(0)}
	members := make([]string, 0, len(ids))
	for _, id := range ids {
		entry := timelineEntry(id, ts)
		members = append(members, entry.Member.(string))
		got := redisZToItems([]redis.Z{entry})
		if len(got) != 1 || got[0].VideoID != id || got[0].Ts != ts {
			t.Fatalf("timeline entry for %d decoded as %v", id, got)
		}
	}
	// Redis compares members bytewise on equal scores. The input IDs are in numeric order.
	if !slices.IsSorted(members) {
		t.Fatalf("equal-score members sort differently from numeric IDs: %v", members)
	}
}
