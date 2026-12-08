package protocol

import "time"

type Manifest struct {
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
