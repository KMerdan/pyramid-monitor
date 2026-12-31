package refresh

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestResourceClaimsDoNotRefresh(t *testing.T) {
	db, base := fixture(t)
	reg := plain(t, db, filepath.Join(base, "project"))
	meta := filepath.Join(reg.Root(), ".pyramid")
	tmp := filepath.Join(meta, "local-v1/.local-write-claims")
	names := []string{"local-v1/resources.json", "local-v1/resources.commit.json", "resource-claims.json"}
	for _, name := range names {
		put(t, filepath.Join(meta, name), "{}")
	}
	put(t, tmp, `{"revision":2}`)
	s := pool[int](t, Config{Interval: time.Hour, PollOnly: true})
	reads := 0
	h, err := s.Add(reg, Inputs{}, func(context.Context, Changes, *int) (int, error) {
		reads++
		if reads == 1 {
			return reads, os.Rename(tmp, filepath.Join(meta, names[0]))
		}
		return reads, nil
	})
	must(t, err)
	settled(t, s, 0)
	first := get(t, h)
	if first.Stale || first.Value != 1 {
		t.Fatalf("resource publish interrupted first read: %+v", first)
	}
	poll := func() Snapshot[int] {
		h.Hint()
		settled(t, s, 0)
		return get(t, h)
	}
	for _, name := range names[1:] {
		put(t, tmp, `{"revision":3}`)
		must(t, os.Rename(tmp, filepath.Join(meta, name)))
		if poll() != first {
			t.Fatalf("%s invalidated the snapshot", name)
		}
	}
	put(t, filepath.Join(meta, "state.json"), "{}")
	if next := poll(); next.Stale || next.Value != 2 || next.Cursor == first.Cursor {
		t.Fatal("state change did not refresh")
	}
}
