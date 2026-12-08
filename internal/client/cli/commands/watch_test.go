package commands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mtiluk/potok/internal/client/config"
	"github.com/mtiluk/potok/internal/client/transport"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// eventually polls cond until it holds or the deadline passes. CI machines
// are slow and file watching is asynchronous, so no fixed sleeps.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type runningWatch struct {
	dir    string
	out    *syncBuffer
	cancel context.CancelFunc
	done   chan error
}

// startWatch registers a vault folder in a fresh config and runs watch on it.
func startWatch(t *testing.T, client *transport.Client, passphrase string, interval time.Duration) *runningWatch {
	t.Helper()
	t.Setenv("POTOK_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	if err := config.Save(&config.Config{ServerURL: "http://potok.invalid", Vaults: []config.Vault{{Name: "notes", Path: dir}}}); err != nil {
		t.Fatal(err)
	}
	out := &syncBuffer{}
	s := &vaultSession{name: "notes", path: dir, client: client, passphrase: []byte(passphrase), out: out}
	w := &watcher{s: s, out: out, opts: watchOptions{
		Interval:   interval,
		Debounce:   100 * time.Millisecond,
		MaxDelay:   time.Second,
		MaxBackoff: time.Second,
	}}
	ctx, cancel := context.WithCancel(context.Background())
	rw := &runningWatch{dir: dir, out: out, cancel: cancel, done: make(chan error, 1)}
	go func() { rw.done <- w.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-rw.done:
		case <-time.After(20 * time.Second):
			t.Error("watch did not stop")
		}
	})
	return rw
}

func (rw *runningWatch) stop(t *testing.T) error {
	t.Helper()
	rw.cancel()
	select {
	case err := <-rw.done:
		rw.done <- err // for the cleanup
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("watch did not stop")
		return nil
	}
}

// serverHas reports whether the server's current manifest has path with
// exactly content.
func serverHas(t *testing.T, client *transport.Client, key []byte, path, content string) bool {
	t.Helper()
	gen, err := client.CurrentManifestGeneration("notes")
	if err != nil || gen == 0 {
		return false
	}
	m, _, _, err := fetchManifest(client, "notes", key, 0)
	if err != nil {
		t.Fatalf("fetch manifest: %v", err)
	}
	for _, f := range m.Files {
		if f.Path == path {
			return f.Hash == hashOf(content)
		}
	}
	return false
}

func TestWatchSyncsBothWays(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")

	// Long interval: local changes must be noticed by the folder watcher.
	rw := startWatch(t, client, "hunter2", time.Hour)
	writeVaultFile(t, rw.dir, "first.md", []byte("one"))
	eventually(t, "first.md to be pushed", func() bool { return serverHas(t, client, key, "first.md", "one") })

	// A new subfolder created after watch started is watched too.
	writeVaultFile(t, rw.dir, filepath.Join("later", "deep", "note.md"), []byte("nested"))
	eventually(t, "the nested note to be pushed", func() bool { return serverHas(t, client, key, "later/deep/note.md", "nested") })

	writeVaultFile(t, rw.dir, "first.md", []byte("one, edited"))
	eventually(t, "the edit to be pushed", func() bool { return serverHas(t, client, key, "first.md", "one, edited") })

	if err := rw.stop(t); err != nil {
		t.Fatalf("watch returned %v", err)
	}
}

func TestWatchPullsOtherDevicesChanges(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	other := newDevice(t, client, key)
	other.write("from-other.md", "hello")
	other.push()

	rw := startWatch(t, client, "hunter2", 200*time.Millisecond)
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(rw.dir, rel))
		if err != nil {
			return ""
		}
		return string(data)
	}
	eventually(t, "the initial pull", func() bool { return read("from-other.md") == "hello" })

	other.pull()
	other.write("from-other.md", "hello again")
	other.push()
	eventually(t, "the other device's edit to arrive", func() bool { return read("from-other.md") == "hello again" })

	// Its own pulls must not make it push new generations in a loop.
	other.pull()
	gen := other.gen
	time.Sleep(time.Second)
	if now, err := client.CurrentManifestGeneration("notes"); err != nil || now != gen {
		t.Errorf("generation moved from %d to %d with no edits (%v); watch is pushing its own pulls\n%s", gen, now, err, rw.out)
	}
}

func TestWatchStopsOnWrongPassphrase(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	other := newDevice(t, client, key)
	other.write("a.md", "secret")
	other.push()

	rw := startWatch(t, client, "wrong passphrase", 200*time.Millisecond)
	select {
	case err := <-rw.done:
		rw.done <- err
		if !errors.Is(err, ErrFatal) {
			t.Fatalf("watch returned %v, want a fatal error", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watch kept running with the wrong passphrase")
	}
}

func TestLockVault(t *testing.T) {
	t.Setenv("POTOK_CONFIG_DIR", t.TempDir())
	release, err := lockVault("notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockVault("notes"); !errors.Is(err, ErrLocked) {
		t.Errorf("second lock error = %v, want ErrLocked", err)
	}
	if r, err := lockVault("other"); err != nil {
		t.Errorf("lock on another vault: %v", err)
	} else {
		r()
	}
	release()
	r, err := lockVault("notes")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	r()

	// A lock left behind by a crashed process is taken over once stale.
	path, _ := syncStatePath("notes")
	if err := os.WriteFile(path+".lock", []byte("123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleLockAge)
	if err := os.Chtimes(path+".lock", old, old); err != nil {
		t.Fatal(err)
	}
	r, err = lockVault("notes")
	if err != nil {
		t.Fatalf("stale lock not taken over: %v", err)
	}
	r()
}

func hashOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
