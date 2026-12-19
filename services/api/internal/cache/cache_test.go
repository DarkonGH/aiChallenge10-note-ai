package cache

import (
	"testing"
	"time"
)

func TestCacheTTLAndEviction(t *testing.T) {
	c := New[string](time.Minute, 2)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	c.Set("a", "one")
	if got, ok := c.Get("a"); !ok || got != "one" {
		t.Fatalf("get a: %q %v", got, ok)
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get("a"); ok {
		t.Fatal("expired entry still present")
	}

	c.Set("a", "1")
	c.Set("b", "2")
	c.Set("c", "3")
	if c.Len() != 2 {
		t.Fatalf("want max 2 entries, got %d", c.Len())
	}
	if _, ok := c.Get("a"); ok {
		t.Fatal("oldest entry should have been evicted")
	}
}
