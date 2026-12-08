package vault

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestToManifestPath(t *testing.T) {
	// Windows-style separators become forward slashes.
	if got := ToManifestPath(filepath.Join("Daily", "2026", "note.md")); got != "Daily/2026/note.md" {
		t.Errorf("ToManifestPath = %q, want Daily/2026/note.md", got)
	}
	// Decomposed Unicode (as macOS can return it) becomes composed.
	decomposed := "Cafe\u0301.md" // e + combining acute
	if got := ToManifestPath(decomposed); got != "Caf\u00e9.md" {
		t.Errorf("ToManifestPath(%q) = %q, want the NFC form", decomposed, got)
	}
}

func TestFromManifestPathRoundTrip(t *testing.T) {
	local := filepath.Join("folder", "sub", "note.md")
	got, err := FromManifestPath(ToManifestPath(local), false)
	if err != nil || got != local {
		t.Fatalf("FromManifestPath(ToManifestPath(%q)) = %q, %v", local, got, err)
	}
}

func TestFromManifestPathLegacyBackslashes(t *testing.T) {
	// A version-0 manifest pushed from Windows stored "folder\note.md".
	got, err := FromManifestPath(`folder\note.md`, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("folder", "note.md"); got != want {
		t.Errorf("legacy path = %q, want %q", got, want)
	}
}

func TestFromManifestPathUnsafe(t *testing.T) {
	unsafe := []string{
		"", ".", "..", "../x.md", "a/../../x.md", "/etc/passwd", "a//b.md", "a/./b.md",
		`\x.md`, `..\x.md`, `a\..\..\x.md`, `C:\Windows\x.md`, `C:x.md`, `c:/x.md`,
	}
	for _, p := range unsafe {
		for _, legacy := range []bool{false, true} {
			if _, err := FromManifestPath(p, legacy); !errors.Is(err, ErrUnsafePath) {
				t.Errorf("FromManifestPath(%q, legacy=%v) error = %v, want ErrUnsafePath", p, legacy, err)
			}
		}
	}
}

func TestFromManifestPathUnportableOnWindows(t *testing.T) {
	names := []string{"note:1.md", "what?.md", `quote".md`, "pipe|.md", "trailing.", "trailing ", "CON", "con.md", "folder/NUL.txt", "lpt1.md", "tab\t.md"}
	for _, p := range names {
		_, err := FromManifestPath(p, false)
		if runtime.GOOS == "windows" {
			if !errors.Is(err, ErrUnportablePath) {
				t.Errorf("on Windows, FromManifestPath(%q) error = %v, want ErrUnportablePath", p, err)
			}
		} else if err != nil {
			t.Errorf("on %s, FromManifestPath(%q) error = %v, want nil", runtime.GOOS, p, err)
		}
	}
}

func TestNameProblem(t *testing.T) {
	tests := []struct {
		path, goos string
		bad        bool
	}{
		{"notes/a.md", "windows", false},
		{"notes/CONSOLE.md", "windows", false}, // only exact device names are reserved
		{"notes/a:b.md", "windows", true},
		{"notes/a:b.md", "linux", false},
		{"notes/a:b.md", "darwin", false},
		{"aux.txt", "windows", true},
		{"dir./a.md", "windows", true},
		{"nul\x00.md", "linux", true},
	}
	for _, test := range tests {
		if got := NameProblem(test.path, test.goos) != ""; got != test.bad {
			t.Errorf("NameProblem(%q, %s) bad = %v, want %v", test.path, test.goos, got, test.bad)
		}
	}
}

func TestPortabilityWarnings(t *testing.T) {
	warnings := PortabilityWarnings([]string{"ok.md", "Note.md", "note.md", "time 10:30.md", "fine/also.md"})
	joined := strings.Join(warnings, "\n")
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want 2:\n%s", len(warnings), joined)
	}
	if !strings.Contains(joined, "time 10:30.md") || !strings.Contains(joined, "letter case") {
		t.Errorf("warnings missing an expected problem:\n%s", joined)
	}
}
