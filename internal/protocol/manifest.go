package protocol

import "time"

// ManifestVersion is the manifest format pushed by this client. Version 1
// stores paths with forward slashes and in Unicode NFC whatever OS pushed
// them; version 0 (field absent) used the pushing OS's own separator.
const ManifestVersion = 1

type Manifest struct {
	// Version is the manifest format; see ManifestVersion.
	Version int `json:"version,omitempty"`
	// Generation is the manifest generation this manifest was pushed as. It
	// sits inside the encrypted manifest so the server cannot change it, which
	// lets clients detect a server serving an older manifest. Manifests pushed
	// before this field existed have 0.
	Generation int64          `json:"generation,omitempty"`
	Files      []ManifestFile `json:"files"`
}

type ManifestFile struct {
	Path    string    `json:"path"`
	BlobID  string    `json:"blob_id"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}
