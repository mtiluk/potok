package commands

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mtiluk/potok/internal/client/transport"
	"github.com/mtiluk/potok/internal/protocol"
)

// device is one computer syncing a vault, keeping its last-synced generation
// and sync state the way the push and pull commands do.
type device struct {
	t      *testing.T
	client *transport.Client
	key    []byte
	dir    string
	gen    int64
	state  *syncState
}

func newDevice(t *testing.T, client *transport.Client, key []byte) *device {
	return &device{t: t, client: client, key: key, dir: t.TempDir()}
}

func (d *device) push() pushResult {
	d.t.Helper()
	res, err := pushVaultFiles(d.client, "notes", d.dir, d.key, d.gen)
	if err != nil {
		d.t.Fatalf("push: %v", err)
	}
	d.gen, d.state = res.Generation, &res.State
	return res
}

func (d *device) pull() pullResult {
	d.t.Helper()
	res, err := pullVaultFiles(d.client, "notes", d.dir, d.key, d.gen, baseFor(d.state, d.gen))
	if err != nil {
		d.t.Fatalf("pull: %v", err)
	}
	d.gen, d.state = res.Generation, &res.State
	return res
}

func (d *device) write(rel, content string) {
	d.t.Helper()
	writeVaultFile(d.t, d.dir, rel, []byte(content))
}

func (d *device) remove(rel string) {
	d.t.Helper()
	if err := os.Remove(filepath.Join(d.dir, rel)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) read(rel string) (string, bool) {
	d.t.Helper()
	data, err := os.ReadFile(filepath.Join(d.dir, rel))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		d.t.Fatal(err)
	}
	return string(data), true
}

func (d *device) expect(rel, want string) {
	d.t.Helper()
	got, ok := d.read(rel)
	if !ok {
		d.t.Errorf("%s: missing, want %q", rel, want)
	} else if got != want {
		d.t.Errorf("%s = %q, want %q", rel, got, want)
	}
}

func (d *device) expectGone(rel string) {
	d.t.Helper()
	if _, ok := d.read(rel); ok {
		d.t.Errorf("%s still exists", rel)
	}
}

// conflictCopies returns the contents of rel's sync-conflict copies.
func (d *device) conflictCopies(rel string) []string {
	d.t.Helper()
	ext := filepath.Ext(rel)
	matches, err := filepath.Glob(filepath.Join(d.dir, strings.TrimSuffix(rel, ext)+".sync-conflict-*"+ext))
	if err != nil {
		d.t.Fatal(err)
	}
	var out []string
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			d.t.Fatal(err)
		}
		out = append(out, string(data))
	}
	return out
}

func TestPullMergesChangesFromBothDevices(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	a, b := newDevice(t, client, key), newDevice(t, client, key)

	for _, f := range []string{"keep.md", "edit-remote.md", "edit-both.md", "del-remote.md", "del-remote-edited-here.md", "sub/del-local.md", "gone/deep/del.md"} {
		a.write(f, "v1 "+f)
	}
	a.push()
	b.pull()

	// A changes things and pushes.
	a.write("edit-remote.md", "A edit")
	a.write("edit-both.md", "A edit")
	a.remove("del-remote.md")
	a.remove("del-remote-edited-here.md")
	a.remove("gone/deep/del.md")
	a.push()

	// Meanwhile B changes things too, then pulls.
	b.write("edit-both.md", "B edit")
	b.write("del-remote-edited-here.md", "B edit")
	b.remove("sub/del-local.md")
	b.write("new-here.md", "B new")
	res := b.pull()

	b.expect("keep.md", "v1 keep.md")
	b.expect("edit-remote.md", "A edit")
	b.expect("edit-both.md", "B edit")
	if got := b.conflictCopies("edit-both.md"); len(got) != 1 || got[0] != "A edit" {
		t.Errorf("conflict copies of edit-both.md = %q, want [\"A edit\"]", got)
	}
	b.expectGone("del-remote.md")
	b.expect("del-remote-edited-here.md", "B edit")
	b.expectGone("sub/del-local.md")
	b.expect("new-here.md", "B new")
	b.expectGone("gone/deep/del.md")
	if _, err := os.Stat(filepath.Join(b.dir, "gone")); !os.IsNotExist(err) {
		t.Errorf("empty folder left behind after deleting gone/deep/del.md (stat err %v)", err)
	}
	if len(res.Conflicts) != 1 || len(res.Deleted) != 2 {
		t.Errorf("pull reported %d conflict(s) and %d deletion(s), want 1 and 2", len(res.Conflicts), len(res.Deleted))
	}

	// Pulling again changes nothing.
	again := b.pull()
	if len(again.Written)+len(again.Deleted)+len(again.Conflicts) != 0 {
		t.Errorf("second pull changed files: %+v", again)
	}

	// B pushes the merged result and A catches up.
	b.push()
	a.pull()
	a.expect("edit-both.md", "B edit")
	if got := a.conflictCopies("edit-both.md"); len(got) != 1 || got[0] != "A edit" {
		t.Errorf("A: conflict copies of edit-both.md = %q", got)
	}
	a.expect("del-remote-edited-here.md", "B edit")
	a.expectGone("sub/del-local.md")
	a.expect("new-here.md", "B new")
}

func TestFirstPullKeepsLocalFiles(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	a, b := newDevice(t, client, key), newDevice(t, client, key)

	a.write("same.md", "same")
	a.write("differs.md", "server")
	a.push()

	b.write("same.md", "same")
	b.write("differs.md", "local")
	b.write("only-local.md", "local")
	res := b.pull()

	b.expect("same.md", "same")
	b.expect("differs.md", "local")
	if got := b.conflictCopies("differs.md"); len(got) != 1 || got[0] != "server" {
		t.Errorf("conflict copies of differs.md = %q, want [\"server\"]", got)
	}
	b.expect("only-local.md", "local")
	if len(res.Deleted) != 0 {
		t.Errorf("first pull deleted %v", res.Deleted)
	}
}

func TestPullRestoresModTime(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	a, b := newDevice(t, client, key), newDevice(t, client, key)

	a.write("note.md", "hello")
	when := time.Date(2024, 3, 1, 12, 30, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(a.dir, "note.md"), when, when); err != nil {
		t.Fatal(err)
	}
	a.push()
	b.pull()

	info, err := os.Stat(filepath.Join(b.dir, "note.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(when) {
		t.Errorf("pulled mtime = %v, want %v", info.ModTime(), when)
	}
}

func TestPushUploadsOnlyChangedFiles(t *testing.T) {
	env := newTestEnv(t)
	key := vaultKey(t, env.client, "notes", "hunter2")
	a := newDevice(t, env.client, key)

	a.write("one.md", "1")
	a.write("two.md", "2")
	a.write("three.md", "3")
	if res := a.push(); res.Uploaded != 3 {
		t.Fatalf("first push uploaded %d, want 3", res.Uploaded)
	}

	before := a.gen
	if res := a.push(); res.Uploaded != 0 || !res.NoChange || res.Generation != before {
		t.Errorf("unchanged push: uploaded %d, no-change %v, generation %d -> %d; want nothing pushed",
			res.Uploaded, res.NoChange, before, res.Generation)
	}

	a.write("two.md", "2 changed")
	a.remove("three.md")
	res := a.push()
	if res.Uploaded != 1 {
		t.Errorf("push after one edit uploaded %d, want 1", res.Uploaded)
	}
	// The old two.md and three.md are no longer referenced.
	if res.Pruned != 2 {
		t.Errorf("pruned %d blob(s), want 2", res.Pruned)
	}

	remote, err := env.client.GetOrCreateVault("notes")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(env.dataDir, "vaults", remote.ID, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("server holds %d blob file(s), want 2", len(entries))
	}

	b := newDevice(t, env.client, key)
	b.pull()
	b.expect("one.md", "1")
	b.expect("two.md", "2 changed")
	b.expectGone("three.md")
}

func TestPushRefusedUntilPulled(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	a, b := newDevice(t, client, key), newDevice(t, client, key)

	a.write("a.md", "from A")
	a.push()

	b.write("b.md", "from B")
	if _, err := pushVaultFiles(client, "notes", b.dir, key, b.gen); !errors.Is(err, ErrBehind) {
		t.Fatalf("push from a device that has not pulled: error = %v, want ErrBehind", err)
	}

	b.pull()
	b.push()
	a.pull()
	a.expect("a.md", "from A")
	a.expect("b.md", "from B")
}

func TestSyncStateRoundTrip(t *testing.T) {
	t.Setenv("POTOK_CONFIG_DIR", t.TempDir())

	if st, err := loadSyncState("CON"); err != nil || st != nil {
		t.Fatalf("loadSyncState(missing) = %v, %v", st, err)
	}
	want := syncState{Generation: 4, Files: map[string]string{"a.md": "h"}}
	if err := saveSyncState("CON", want); err != nil {
		t.Fatalf("saveSyncState: %v", err)
	}
	got, err := loadSyncState("CON")
	if err != nil || got == nil || got.Generation != 4 || got.Files["a.md"] != "h" {
		t.Fatalf("loadSyncState = %+v, %v", got, err)
	}

	if baseFor(got, 4) == nil {
		t.Error("baseFor(matching generation) = nil")
	}
	if baseFor(got, 5) != nil {
		t.Error("baseFor(other generation) should be nil")
	}

	if err := deleteSyncState("CON"); err != nil {
		t.Fatal(err)
	}
	if st, _ := loadSyncState("CON"); st != nil {
		t.Error("state survived deleteSyncState")
	}
}

// A file this computer cannot store was never pulled here, so pushing from
// here must not delete it from the server.
func TestPushKeepsFilesThisComputerCannotStore(t *testing.T) {
	client := newTestServer(t)
	key := vaultKey(t, client, "notes", "hunter2")
	paths := []string{"ok.md", "meeting 10:30.md", "Same.md", "same.md"}
	pushRawManifest(t, client, key, protocol.ManifestVersion, paths...)

	d := newDevice(t, client, key)
	d.pull()
	d.write("ok.md", "edited")
	d.push()

	m, _, _, err := fetchManifest(client, "notes", key, d.gen)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range m.Files {
		have[f.Path] = true
	}
	for _, p := range paths {
		if !have[p] {
			t.Errorf("%q was dropped from the server by a push from %s", p, runtime.GOOS)
		}
	}
}
