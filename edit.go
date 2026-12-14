package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Editing the library from the page: a song's tags (title, artist, album...) are written into the file
// itself with ffmpeg (streams copied, nothing re-encoded) and the file is filed again under Artist/Album/,
// so the folders on the data drive keep matching what the page shows. Album covers and artist pictures
// can be set from the page too.

// Edit is one song's change; a nil field stays as it is.
type Edit struct {
	ID          string  `json:"id"`
	Title       *string `json:"title"`
	Artist      *string `json:"artist"`
	AlbumArtist *string `json:"albumArtist"`
	Album       *string `json:"album"`
	Year        *int    `json:"year"`
	No          *int    `json:"no"`
	Disc        *int    `json:"disc"`
	Genre       *string `json:"genre"`
}

// retag copies src to dst with the tags in set changed (an empty value removes the tag). The container
// is kept: dst's extension names it (src may be an upload's part file, which has none).
func retag(src, dst string, set map[string]string) error {
	ext := strings.ToLower(filepath.Ext(dst))
	format := map[string]string{".flac": "flac", ".mp3": "mp3", ".m4a": "mp4", ".alac": "mp4", ".aac": "mp4",
		".ogg": "ogg", ".opus": "opus", ".wav": "wav", ".aif": "aiff", ".aiff": "aiff", ".wv": "wv", ".tta": "tta"}[ext]
	if format == "" {
		return fmt.Errorf("tags of %s files can't be edited here", strings.TrimPrefix(ext, "."))
	}
	args := []string{"-nostdin", "-v", "error", "-y", "-i", src, "-map", "0:a"}
	switch format {
	case "flac", "mp3", "mp4": // keep the embedded cover picture
		args = append(args, "-map", "0:v?")
	}
	args = append(args, "-c", "copy", "-map_metadata", "0")
	for k, v := range set {
		args = append(args, "-metadata", k+"="+v)
	}
	if format == "mp3" {
		args = append(args, "-id3v2_version", "3")
	}
	args = append(args, "-f", format, dst)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if b, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		os.Remove(dst)
		return fmt.Errorf("ffmpeg could not write the tags: %s", short(string(b)))
	}
	return nil
}

// Apply writes one edit and moves the file to its new place. It returns the song as it is now (its id
// changes when its path does).
func (a *App) Apply(e Edit) (*Track, error) {
	t := a.lib.Get(e.ID)
	if t == nil {
		return nil, errors.New("no such song")
	}
	set := map[string]string{}
	str := func(k string, p *string) {
		if p != nil {
			set[k] = strings.TrimSpace(*p)
		}
	}
	num := func(k string, p *int) {
		if p != nil {
			if *p > 0 {
				set[k] = strconv.Itoa(*p)
			} else {
				set[k] = ""
			}
		}
	}
	str("title", e.Title)
	str("artist", e.Artist)
	str("album_artist", e.AlbumArtist)
	str("album", e.Album)
	str("genre", e.Genre)
	num("date", e.Year)
	num("track", e.No)
	num("disc", e.Disc)
	if e.Title != nil && set["title"] == "" {
		return nil, errors.New("a song needs a title")
	}
	if len(set) == 0 {
		return t, nil
	}
	old := a.lib.Abs(t)
	ext := strings.ToLower(filepath.Ext(old))
	tmp := filepath.Join(a.up.dir, "e"+randID()+ext)
	if err := retag(old, tmp, set); err != nil {
		return nil, err
	}
	// the old file goes first, so the song can land on the same path again
	keep := filepath.Join(a.up.dir, "k"+randID()+ext)
	if err := os.Rename(old, keep); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	nt, err := a.up.file(tmp, filepath.Base(old), nil)
	if err != nil {
		os.Rename(keep, old) // put it back as it was
		os.Remove(tmp)
		return nil, err
	}
	os.Remove(keep)
	if nt.ID != t.ID {
		a.lib.drop(t.ID)
		a.spk.Rename(t.ID, nt.ID)
		nt.Added = t.Added
		// the old folder's cover picture comes along when the new folder has none
		a.carryCover(filepath.Dir(old), filepath.Dir(a.lib.Abs(nt)))
		a.lib.tidy(filepath.Dir(old))
	} else {
		nt.Added = t.Added
	}
	a.lib.ForgetCover(t.AlbumID)
	a.lib.ForgetCover(nt.AlbumID)
	a.lib.save()
	return nt, nil
}

func (a *App) carryCover(from, to string) {
	if from == to || folderPicture(to) != "" {
		return
	}
	src := folderPicture(from)
	if src == "" {
		return
	}
	b, err := os.ReadFile(src)
	if err == nil {
		os.WriteFile(filepath.Join(to, "cover"+strings.ToLower(filepath.Ext(src))), b, 0o644)
	}
}

// folderPicture is the picture Library.Cover would use in dir, or "".
func folderPicture(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	src, best := "", 99
	for _, e := range ents {
		n := strings.ToLower(e.Name())
		if !imageExt[filepath.Ext(n)] {
			continue
		}
		rank := 5
		for i, w := range []string{"cover", "folder", "front", "album"} {
			if strings.HasPrefix(n, w) {
				rank = i
				break
			}
		}
		if rank < best {
			best, src = rank, filepath.Join(dir, e.Name())
		}
	}
	return src
}

// toJPEG turns an uploaded picture into a square-ish JPEG (at most 1000 px) at dst.
func toJPEG(src, dst string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-y", "-i", src, "-frames:v", "1",
		"-vf", "scale='min(1000,iw)':-2", "-q:v", "2", "-f", "image2", "-c:v", "mjpeg", dst).CombinedOutput()
	if err != nil {
		os.Remove(dst)
		return fmt.Errorf("not a picture ffmpeg can read: %s", short(string(b)))
	}
	return nil
}

// readPicture saves a request body (a picture, at most 25 MB) to a temporary file.
func (a *App) readPicture(w http.ResponseWriter, r *http.Request) (string, error) {
	tmp := filepath.Join(a.up.dir, "p"+randID())
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, 25<<20))
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return "", errors.New("the picture is too big (25 MB at most)")
	}
	return tmp, nil
}

// SetAlbumCover writes cover.jpg into every folder of the album (other cover pictures there are removed).
func (a *App) SetAlbumCover(w http.ResponseWriter, r *http.Request) error {
	list := a.lib.Album(r.PathValue("id"))
	if len(list) == 0 {
		return errors.New("no such album")
	}
	tmp, err := a.readPicture(w, r)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	jpg := tmp + ".jpg"
	if err := toJPEG(tmp, jpg); err != nil {
		return err
	}
	defer os.Remove(jpg)
	b, _ := os.ReadFile(jpg)
	dirs := map[string]bool{}
	for _, t := range list {
		dirs[filepath.Dir(a.lib.Abs(t))] = true
	}
	for d := range dirs {
		for p := folderPicture(d); p != ""; p = folderPicture(d) {
			if os.Remove(p) != nil {
				break
			}
		}
		if err := os.WriteFile(filepath.Join(d, "cover.jpg"), b, 0o644); err != nil {
			return err
		}
	}
	a.lib.ForgetCover(list[0].AlbumID)
	return nil
}

// --- artist pictures: data/artists/<id>.jpg, set from the page or looked up on Spotify once ---

func (a *App) artistFile(name string) string {
	return filepath.Join(a.lib.data, "artists", idOf(strings.ToLower(strings.TrimSpace(name)))+".jpg")
}

func (a *App) ArtistImage(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.NotFound(w, r)
		return
	}
	p := a.artistFile(name)
	fi, err := os.Stat(p)
	if err != nil && !strings.EqualFold(name, "Unknown artist") {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := a.spotify.ArtistPicture(name, p); err != nil {
			os.WriteFile(p, nil, 0o644) // remember: none (removed again by a picture set from the page)
		}
		fi, err = os.Stat(p)
	}
	if err != nil || fi.Size() == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeFile(w, r, p)
}

func (a *App) SetArtistImage(w http.ResponseWriter, r *http.Request) error {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		return errors.New("which artist?")
	}
	tmp, err := a.readPicture(w, r)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	p := a.artistFile(name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	return toJPEG(tmp, p)
}

// ArtistPicture saves the picture of Spotify's best match for name, if its name matches.
func (s *Spotify) ArtistPicture(name, dst string) error {
	if !s.On() {
		return errors.New("no Spotify keys")
	}
	tok, err := s.bearer()
	if err != nil {
		return err
	}
	req, _ := http.NewRequest("GET", "https://api.spotify.com/v1/search?type=artist&limit=5&q="+url.QueryEscape(name), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("spotify: %s", res.Status)
	}
	var v struct {
		Artists struct {
			Items []struct {
				Name   string `json:"name"`
				Images []struct {
					URL   string `json:"url"`
					Width int    `json:"width"`
				} `json:"images"`
			} `json:"items"`
		} `json:"artists"`
	}
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		return err
	}
	for _, it := range v.Artists.Items {
		if fold(it.Name) != fold(name) || len(it.Images) == 0 {
			continue
		}
		img := it.Images[0].URL // the biggest
		if !strings.HasPrefix(img, "https://i.scdn.co/") {
			return errors.New("unexpected picture host")
		}
		ir, err := s.http.Get(img)
		if err != nil {
			return err
		}
		defer ir.Body.Close()
		if ir.StatusCode != 200 {
			return errors.New(ir.Status)
		}
		f, err := os.Create(dst + ".tmp")
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(ir.Body, 10<<20))
		f.Close()
		if err != nil {
			os.Remove(dst + ".tmp")
			return err
		}
		return os.Rename(dst+".tmp", dst)
	}
	return errors.New("not on Spotify")
}
