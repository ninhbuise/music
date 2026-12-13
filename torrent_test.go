package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestTorrentImport(t *testing.T) {
	tmp := t.TempDir()
	root, data, stage := filepath.Join(tmp, "lib"), filepath.Join(tmp, "data"), filepath.Join(tmp, "stage")
	os.MkdirAll(root, 0o755)
	os.MkdirAll(data, 0o755)
	album := filepath.Join(stage, "Some Album")
	os.MkdirAll(album, 0o755)
	if err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "sine=d=1", "-metadata", "title=Song", "-metadata", "artist=Tester", "-metadata", "album=Test Album", "-metadata", "track=3", filepath.Join(album, "a.flac")).Run(); err != nil {
		t.Skip("no ffmpeg")
	}
	os.WriteFile(filepath.Join(album, "cover.jpg"), []byte("jpg"), 0o644)
	os.WriteFile(filepath.Join(album, "rip.log"), []byte("log"), 0o644)
	deleted := ""
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.URL.Path == "/api/v2/torrents/delete" {
			deleted = r.Form.Get("hashes") + " " + r.Form.Get("deleteFiles")
		}
	}))
	defer qb.Close()
	lib, err := NewLibrary(root, data)
	if err != nil {
		t.Fatal(err)
	}
	tor := &Torrents{up: NewUploads(lib), qb: qb.URL, dir: stage, file: filepath.Join(data, "t.json"), http: qb.Client(), done: map[string]*Imported{}, busy: map[string]bool{}}
	h := "0123456789abcdef0123456789abcdef01234567"
	tor.importOne(h, qbTorrent{Hash: h, Name: "Some Album", ContentPath: album})
	if r := tor.done[h]; r == nil || r.Tracks != 1 || r.Error != "" {
		t.Fatalf("result %+v", r)
	}
	if deleted != h+" false" {
		t.Fatalf("qb delete %q", deleted)
	}
	if _, err := os.Stat(filepath.Join(root, "Tester", "Test Album", "03 Song.flac")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Tester", "Test Album", "cover.jpg")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(album); !os.IsNotExist(err) {
		t.Fatal("staging folder left behind")
	}
}
