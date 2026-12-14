package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Saved artists (data/artists.json): an artist can be created on the page before any of their songs is
// uploaded, and has an "About" text and a photo (data/artists/<id>.jpg). Songs link to an artist by name
// (their artist / album artist tags); the page lists saved artists and artists found in the tags together.

type ArtistInfo struct {
	Name  string `json:"name"`
	Bio   string `json:"bio,omitempty"`
	Added int64  `json:"added"`
}

type Artists struct {
	mu   sync.Mutex
	file string
	list []*ArtistInfo
}

func NewArtists(data string) *Artists {
	a := &Artists{file: filepath.Join(data, "artists.json")}
	if b, err := os.ReadFile(a.file); err == nil {
		json.Unmarshal(b, &a.list)
	}
	return a
}

func (a *Artists) All() []*ArtistInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := append([]*ArtistInfo{}, a.list...)
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (a *Artists) find(name string) int {
	for i, x := range a.list {
		if fold(strings.TrimSpace(x.Name)) == fold(strings.TrimSpace(name)) {
			return i
		}
	}
	return -1
}

func (a *Artists) saveLocked() error {
	b, _ := json.MarshalIndent(a.list, "", " ")
	tmp := a.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, a.file)
}

// Put creates or updates an artist. With old set, that artist is renamed (into an existing one: merged).
// bio == nil keeps the text there is.
func (a *Artists) Put(old, name string, bio *string) (*ArtistInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return nil, errors.New("the artist needs a name")
	}
	if bio != nil && len(*bio) > 20000 {
		return nil, errors.New("the about text is too long")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var keepBio string
	if old != "" && fold(old) != fold(name) {
		if i := a.find(old); i >= 0 {
			keepBio = a.list[i].Bio
			a.list = append(a.list[:i], a.list[i+1:]...)
		}
	}
	i := a.find(name)
	if i < 0 {
		a.list = append(a.list, &ArtistInfo{Name: name, Bio: keepBio, Added: time.Now().Unix()})
		i = len(a.list) - 1
	} else if a.list[i].Bio == "" {
		a.list[i].Bio = keepBio
	}
	x := a.list[i]
	if old == "" || fold(old) == fold(name) {
		x.Name = name // fixes capitals: "imagine dragons" -> "Imagine Dragons"
	}
	if bio != nil {
		x.Bio = strings.TrimSpace(*bio)
	}
	return x, a.saveLocked()
}

func (a *Artists) Delete(name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := a.find(name)
	if i < 0 {
		return nil
	}
	a.list = append(a.list[:i], a.list[i+1:]...)
	return a.saveLocked()
}

func (app *App) artistRoutes(priv func(string, http.HandlerFunc)) {
	priv("GET "+Base+"/api/artists", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, app.artists.All())
	})
	priv("POST "+Base+"/api/artists", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Old  string  `json:"old"`
			Name string  `json:"name"`
			Bio  *string `json:"bio"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&b); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		x, err := app.artists.Put(b.Old, b.Name, b.Bio)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		// the photo follows a rename, unless the new name has one already
		if b.Old != "" && fold(b.Old) != fold(b.Name) {
			from, to := app.artistFile(b.Old), app.artistFile(b.Name)
			if fi, err := os.Stat(to); err != nil || fi.Size() == 0 {
				os.Rename(from, to)
			}
		}
		writeJSON(w, x)
	})
	priv("DELETE "+Base+"/api/artists", func(w http.ResponseWriter, r *http.Request) {
		if err := app.artists.Delete(r.URL.Query().Get("name")); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
