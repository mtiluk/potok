package store

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"
)

func newTestVault(t *testing.T, s *Store) Vault {
	t.Helper()
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "a@example.com", "hunter2")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	v, err := s.CreateVault(ctx, u.ID, "notes")
	if err != nil {
		t.Fatalf("CreateVault: %v", err)
	}
	return v
}

func TestPutBlobTwice(t *testing.T) {
	s := newTestStore(t)
	v := newTestVault(t, s)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := s.PutBlob(ctx, v.ID, "b1", 10); err != nil {
			t.Fatalf("PutBlob #%d: %v", i+1, err)
		}
	}
}

func TestTouchBlob(t *testing.T) {
	s := newTestStore(t)
	v := newTestVault(t, s)
	ctx := context.Background()

	if ok, err := s.TouchBlob(ctx, v.ID, "b1"); err != nil || ok {
		t.Fatalf("TouchBlob(missing) = %v, %v; want false, nil", ok, err)
	}
	if err := s.PutBlob(ctx, v.ID, "b1", 10); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.TouchBlob(ctx, v.ID, "b1"); err != nil || !ok {
		t.Fatalf("TouchBlob(stored) = %v, %v; want true, nil", ok, err)
	}
}

func TestPruneBlobs(t *testing.T) {
	s := newTestStore(t)
	v := newTestVault(t, s)
	ctx := context.Background()

	for _, id := range []string{"keep", "drop1", "drop2"} {
		if err := s.PutBlob(ctx, v.ID, id, 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PutManifest(ctx, v.ID, 0, []byte("ct")); err != nil {
		t.Fatal(err)
	}
	keep := map[string]bool{"keep": true}
	future := time.Now().Add(time.Hour)

	t.Run("refuses a stale generation", func(t *testing.T) {
		if _, err := s.PruneBlobs(ctx, v.ID, 0, keep, future); !errors.Is(err, ErrManifestConflict) {
			t.Fatalf("PruneBlobs(gen 0) error = %v, want ErrManifestConflict", err)
		}
	})

	t.Run("keeps recently uploaded blobs", func(t *testing.T) {
		pruned, err := s.PruneBlobs(ctx, v.ID, 1, keep, time.Now().Add(-time.Hour))
		if err != nil || len(pruned) != 0 {
			t.Fatalf("PruneBlobs(old cutoff) = %v, %v; want nothing pruned", pruned, err)
		}
	})

	t.Run("prunes what is not kept", func(t *testing.T) {
		pruned, err := s.PruneBlobs(ctx, v.ID, 1, keep, future)
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(pruned)
		if len(pruned) != 2 || pruned[0] != "drop1" || pruned[1] != "drop2" {
			t.Fatalf("pruned %v, want [drop1 drop2]", pruned)
		}
		for id, want := range map[string]bool{"keep": true, "drop1": false, "drop2": false} {
			if has, _ := s.HasBlob(ctx, v.ID, id); has != want {
				t.Errorf("HasBlob(%s) = %v, want %v", id, has, want)
			}
		}
	})
}
