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
	_, v := newTestUserVault(t, s)
	return v
}

func newTestUserVault(t *testing.T, s *Store) (User, Vault) {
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
	return u, v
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

func TestRekeyVault(t *testing.T) {
	s := newTestStore(t)
	u, v := newTestUserVault(t, s)
	ctx := context.Background()
	if _, err := s.PutManifest(ctx, v.ID, 0, []byte("old")); err != nil {
		t.Fatal(err)
	}
	kdf := KDF{Salt: []byte("0123456789abcdef"), Time: 3, MemoryKiB: 65536, Threads: 4}

	if _, err := s.RekeyVault(ctx, v.ID, kdf, 0, []byte("new")); !errors.Is(err, ErrManifestConflict) {
		t.Fatalf("RekeyVault(stale generation) error = %v, want ErrManifestConflict", err)
	}
	got, err := s.VaultByName(ctx, u.ID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.KDFSalt) == string(kdf.Salt) {
		t.Fatal("a refused re-key changed the salt")
	}

	m, err := s.RekeyVault(ctx, v.ID, kdf, 1, []byte("new"))
	if err != nil {
		t.Fatalf("RekeyVault: %v", err)
	}
	if m.Generation != 2 || string(m.Ciphertext) != "new" {
		t.Errorf("manifest after re-key = gen %d %q", m.Generation, m.Ciphertext)
	}
	got, err = s.VaultByName(ctx, u.ID, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.KDFSalt) != string(kdf.Salt) || got.KDFTime != 3 || got.KDFMemoryKiB != 65536 || got.KDFThreads != 4 {
		t.Errorf("vault KDF after re-key = %x t=%d m=%d p=%d", got.KDFSalt, got.KDFTime, got.KDFMemoryKiB, got.KDFThreads)
	}
}
