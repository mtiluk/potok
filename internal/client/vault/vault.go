package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type FileInfo struct {
	Path    string
	Size    int64
	ModTime time.Time
	Hash    string
}

func ScanVault(dir string) ([]FileInfo, error) {
	var files []FileInfo

	stat, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !stat.IsDir() {
		return nil, os.ErrNotExist
	}

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("vault: walk %s: %w", path, err)
		}

		if Ignored(d.Name()) && path != dir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if !d.IsDir() {
			name, err := filepath.Rel(dir, path)
			if err != nil {
				return fmt.Errorf("vault: relative path for %s: %w", path, err)
			}

			info, err := d.Info()
			if err != nil {
				return fmt.Errorf("vault: stat %s: %w", path, err)
			}

			hash, err := hashFile(path)
			if err != nil {
				return fmt.Errorf("vault: hash %s: %w", path, err)
			}

			files = append(files, FileInfo{
				Path:    name,
				Size:    info.Size(),
				ModTime: info.ModTime(),
				Hash:    hash,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return files, nil
}

// osJunkNames are files and folders operating systems create on their own.
// They are not part of a vault, and syncing them would litter other platforms
// with them (.DS_Store on Windows, Thumbs.db on macOS).
var osJunkNames = map[string]bool{
	".DS_Store":                 true, // macOS Finder
	".Spotlight-V100":           true, // macOS
	".Trashes":                  true, // macOS
	".fseventsd":                true, // macOS
	".TemporaryItems":           true, // macOS
	"Thumbs.db":                 true, // Windows Explorer
	"ehthumbs.db":               true, // Windows
	"desktop.ini":               true, // Windows Explorer
	"$RECYCLE.BIN":              true, // Windows
	"System Volume Information": true, // Windows
	".directory":                true, // KDE Dolphin
}

func isOSJunk(name string) bool {
	// "._name" files are AppleDouble metadata macOS writes on non-Apple filesystems.
	return osJunkNames[name] || strings.HasPrefix(name, "._")
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// Ignored reports whether a file or folder name is never synced: files and
// folders the OS creates on its own, and potok's own temporary files.
func Ignored(name string) bool {
	return isOSJunk(name) || strings.HasPrefix(name, ".potok-")
}
