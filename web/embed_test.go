package web

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestEmbeddedDistContainsDashboardAssets(t *testing.T) {
	fsys, err := FS()
	if err != nil {
		t.Fatalf("FS(): %v", err)
	}
	for _, name := range []string{
		"index.html",
		"background.jpg",
		"background-kiosk-light.jpg",
		"background-kiosk-dark.jpg",
		"favicon.svg",
	} {
		b, err := fs.ReadFile(fsys, name)
		if err != nil || len(b) == 0 {
			t.Fatalf("missing embedded asset %q: err=%v len=%d", name, err, len(b))
		}
	}
	ver := HashFS(fsys)
	if len(ver) != 12 {
		t.Fatalf("expected 12-hex web version hash, got %q", ver)
	}
}

func TestHashFSFollowsContent(t *testing.T) {
	a := fstest.MapFS{"index.html": {Data: []byte("<p>1</p>")}, "assets/app.js": {Data: []byte("x")}}
	b := fstest.MapFS{"index.html": {Data: []byte("<p>2</p>")}, "assets/app.js": {Data: []byte("x")}}
	if HashFS(a) != HashFS(a) || HashFS(a) == HashFS(b) {
		t.Fatal("HashFS must be deterministic and change when file contents change")
	}
	if HashFS(nil) != "" {
		t.Fatal("HashFS(nil) must return empty string")
	}
}
