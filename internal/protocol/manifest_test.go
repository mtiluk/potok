package protocol

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The manifest is encrypted and stored by old and new clients alike, so its
// JSON shape is a compatibility contract.
func TestManifestJSONShape(t *testing.T) {
	m := Manifest{
		Version:    ManifestVersion,
		Generation: 3,
		Files: []ManifestFile{{
			Path:    "Daily/note.md",
			BlobID:  "ab",
			Size:    5,
			ModTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Hash:    "cd",
		}},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":1,"generation":3,"files":[{"path":"Daily/note.md","blob_id":"ab","size":5,"mod_time":"2026-01-02T03:04:05Z","hash":"cd"}]}`
	if string(raw) != want {
		t.Errorf("manifest JSON =\n%s\nwant\n%s", raw, want)
	}
}

func TestManifestOmitsUnsetFields(t *testing.T) {
	raw, err := json.Marshal(Manifest{Files: []ManifestFile{{Path: "a.md", BlobID: "ab"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"version"`, `"generation"`, `"hash"`} {
		if strings.Contains(string(raw), field) {
			t.Errorf("%s written when unset: %s", field, raw)
		}
	}
}

// A manifest written before versions, generations and hashes existed must
// still decode, with those fields zero.
func TestLegacyManifestDecodes(t *testing.T) {
	legacy := `{"files":[{"path":"Daily\\note.md","blob_id":"ab","size":5,"mod_time":"2025-06-01T10:00:00Z"}]}`
	var m Manifest
	if err := json.Unmarshal([]byte(legacy), &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != 0 || m.Generation != 0 {
		t.Errorf("legacy version/generation = %d/%d, want 0/0", m.Version, m.Generation)
	}
	if len(m.Files) != 1 || m.Files[0].Path != `Daily\note.md` || m.Files[0].Hash != "" || m.Files[0].Size != 5 {
		t.Errorf("legacy files = %+v", m.Files)
	}
}

func TestManifestRoundTrip(t *testing.T) {
	in := Manifest{Version: ManifestVersion, Generation: 9, Files: []ManifestFile{
		{Path: "é.md", BlobID: "1", Size: 1, ModTime: time.Unix(1700000000, 123).UTC(), Hash: "h"},
	}}
	raw, _ := json.Marshal(in)
	var out Manifest
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Version != in.Version || out.Generation != in.Generation || len(out.Files) != 1 ||
		out.Files[0] != in.Files[0] {
		t.Errorf("round trip = %+v, want %+v", out, in)
	}
}
