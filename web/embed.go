package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// FS returns the embedded static frontend rooted at web/dist.
func FS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}

// HashFS computes a short deterministic content hash (12 hex chars) over all
// files in fsys. Sent in SSE event: hello so kiosk screens auto-reload when
// a newer binary updates the embedded dashboard.
func HashFS(fsys fs.FS) string {
	if fsys == nil {
		return ""
	}
	h := sha256.New()
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s %d\n", p, len(b))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)[:6])
}
