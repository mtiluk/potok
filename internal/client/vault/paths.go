package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Manifest paths are stored in one portable form, whatever OS pushed them:
// forward slashes between folders, Unicode NFC (macOS can hand back
// decomposed names), relative to the vault folder.

// ErrUnsafePath means a manifest path points outside the vault folder
// (absolute, "..", empty). A manifest containing one is refused outright.
var ErrUnsafePath = errors.New("path is outside the vault folder")

// ErrUnportablePath means a manifest path is fine in itself but cannot be
// stored on this computer's filesystem, such as "a:b.md" on Windows. Such
// files are skipped with a warning rather than failing the whole pull.
var ErrUnportablePath = errors.New("file name cannot be stored on this system")

// ToManifestPath turns a path relative to the vault folder, as ScanVault
// returns it, into the portable manifest form.
func ToManifestPath(rel string) string {
	return norm.NFC.String(filepath.ToSlash(rel))
}

// FromManifestPath turns a manifest path into a path for this OS, relative
// to the vault folder. legacy is true for manifests pushed before paths were
// portable: those used the pushing OS's separator, so backslashes are taken
// as separators too.
func FromManifestPath(p string, legacy bool) (string, error) {
	if legacy {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	if !fs.ValidPath(p) || p == "." || escapesOnAnyOS(p) {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, p)
	}
	if problem := NameProblem(p, runtime.GOOS); problem != "" {
		return "", fmt.Errorf("%w: %q %s", ErrUnportablePath, p, problem)
	}
	local, err := filepath.Localize(p)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %v", ErrUnportablePath, p, err)
	}
	return local, nil
}

// escapesOnAnyOS reports whether p would point outside the vault folder on
// some OS, treating backslashes as separators too. The safety decision is the
// same on every OS, so a manifest that would be dangerous on Windows is
// refused on Linux as well.
func escapesOnAnyOS(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) {
		return true
	}
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
		return true // drive letter, e.g. C:\ or C:file
	}
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// windowsReservedNames are device names Windows will not use as file names,
// with or without an extension.
var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// NameProblem describes why the manifest path p cannot be stored on goos
// ("windows", "linux", "darwin", ...), or returns "" if it can.
func NameProblem(p, goos string) string {
	for _, name := range strings.Split(p, "/") {
		if strings.ContainsRune(name, 0) {
			return "contains a NUL character"
		}
		if goos != "windows" {
			continue
		}
		for _, r := range name {
			if r < 32 || strings.ContainsRune(`<>:"\|?*`, r) {
				return fmt.Sprintf("contains %q, which Windows does not allow in file names", r)
			}
		}
		if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			return "ends with a dot or space, which Windows does not allow"
		}
		base, _, _ := strings.Cut(name, ".")
		if windowsReservedNames[strings.ToUpper(strings.TrimRight(base, " "))] {
			return fmt.Sprintf("uses %q, a name Windows reserves for devices", base)
		}
	}
	return ""
}

// PortabilityWarnings lists manifest paths that will not pull everywhere:
// names Windows cannot store, and names that differ only in letter case
// (which collide on Windows and on macOS's default filesystem).
func PortabilityWarnings(paths []string) []string {
	var warnings []string
	seen := make(map[string]string, len(paths))
	for _, p := range paths {
		if problem := NameProblem(p, "windows"); problem != "" {
			warnings = append(warnings, fmt.Sprintf("%s %s; it will be skipped when pulling on Windows", p, problem))
		}
		key := foldCase(p)
		if other, dup := seen[key]; dup {
			warnings = append(warnings, fmt.Sprintf("%s and %s differ only in letter case; only one of them can exist on Windows or macOS", other, p))
			continue
		}
		seen[key] = p
	}
	return warnings
}

// foldCase maps a manifest path to the key a case-insensitive filesystem
// would treat it as.
func foldCase(p string) string {
	return strings.ToLower(norm.NFC.String(p))
}

// FoldCase is exported for pull, which drops later paths that would land on
// the same file as an earlier one on a case-insensitive filesystem.
func FoldCase(p string) string { return foldCase(path.Clean(p)) }
