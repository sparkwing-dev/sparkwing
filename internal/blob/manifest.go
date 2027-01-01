package blob

import (
	"io/fs"
	"path"
	"path/filepath"
)

// Manifest names immutable artifact files. The store authorizes its members
// separately; readers require these bytes to describe those same edges.
type Manifest struct {
	Entries []ManifestEntry `json:"entries"`
}

// ManifestEntry carries the file's exact size and mode alongside its digest.
type ManifestEntry struct {
	Path   string `json:"path"`
	Digest Digest `json:"digest"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

// CheckManifestMembers validates manifest identity, file metadata and stageable paths.
func CheckManifestMembers(team string, digest Digest, members []Member) error {
	paths := make(map[string]bool, len(members))
	for _, member := range members {
		if member.Team != team || member.ManifestDigest != digest || !validDigest(member.Digest) || member.Size < 0 {
			return ErrIntegrity
		}
		if member.Path == "." || !fs.ValidPath(member.Path) || !filepath.IsLocal(filepath.FromSlash(member.Path)) || paths[member.Path] {
			return ErrIntegrity
		}
		paths[member.Path] = true
	}
	for name := range paths {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if paths[parent] {
				return ErrIntegrity
			}
		}
	}
	return nil
}
