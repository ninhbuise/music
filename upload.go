package main

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Uploads come in chunks (Cloudflare cuts a request body at 100 MB): the page sends
// POST /api/upload?id=<random>&name=<file>&offset=<n>&total=<size>, each chunk appended to
// .incoming/<id>. When the last byte arrives the file is filed under Artist/Album/.
// A .zip is unpacked: its audio files are filed the same way, and a picture in it becomes the cover.

var imageExt = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true}

var uploadID = regexp.MustCompile(`^[a-zA-Z0-9]{8,40}$`)

type Uploads struct {
	lib *Library
	mu  sync.Mutex
	dir string
}

func NewUploads(lib *Library) *Uploads {
	u := &Uploads{lib: lib, dir: filepath.Join(lib.root, ".incoming")}
	os.MkdirAll(u.dir, 0o755)
	// drop parts left over from an upload that never finished
	ents, _ := os.ReadDir(u.dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 24*time.Hour {
			os.RemoveAll(filepath.Join(u.dir, e.Name()))
		}
	}
	return u
}

type UploadResult struct {
	Done   bool     `json:"done"`
	Got    int64    `json:"got"`
	Tracks []*Track `json:"tracks,omitempty"`
	Skip   []string `json:"skipped,omitempty"`
}

const maxFile = 8 << 30 // 8 GB (a whole album zip at 24/192)

func (u *Uploads) Chunk(r *http.Request) (*UploadResult, error) {
	q := r.URL.Query()
	id, name := q.Get("id"), filepath.Base(q.Get("name"))
	offset, err1 := strconv.ParseInt(q.Get("offset"), 10, 64)
	total, err2 := strconv.ParseInt(q.Get("total"), 10, 64)
	if !uploadID.MatchString(id) || name == "." || name == "/" || err1 != nil || err2 != nil || total <= 0 || total > maxFile || offset < 0 {
		return nil, errors.New("bad upload request")
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !audioExt[ext] && !videoExt[ext] && ext != ".zip" && !imageExt[ext] {
		return nil, fmt.Errorf("%s: not an audio file, video, picture or .zip", name)
	}
	part := filepath.Join(u.dir, id)
	u.mu.Lock()
	defer u.mu.Unlock()
	var have int64
	if fi, err := os.Stat(part); err == nil {
		have = fi.Size()
	}
	if offset != have {
		return &UploadResult{Got: have}, nil // the page resumes from here
	}
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, total-offset))
	f.Close()
	if err != nil {
		return nil, err
	}
	have += n
	if have < total {
		return &UploadResult{Got: have}, nil
	}
	defer os.Remove(part)
	res := &UploadResult{Done: true, Got: have}
	switch {
	case ext == ".zip":
		err = u.unzip(part, res, uploadTags(q))
	case imageExt[ext]:
		err = errors.New("send the picture together with its album's songs, inside a .zip")
	default:
		var t *Track
		if videoExt[ext] {
			t, err = u.video(part, name, uploadTags(q))
		} else {
			t, err = u.file(part, name, uploadTags(q))
		}
		if t != nil {
			res.Tracks = append(res.Tracks, t)
		}
	}
	return res, err
}

// file probes an uploaded audio file and moves it to Artist/Album/NN Title.ext. Tags in set
// (ffmpeg names: artist, album_artist, album, title, date, track, disc, genre) are written into it first.
func (u *Uploads) file(tmp, name string, set map[string]string) (*Track, error) {
	if len(set) > 0 {
		out := filepath.Join(u.dir, "t"+randID()+strings.ToLower(filepath.Ext(name)))
		if err := retag(tmp, out, set); err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		os.Remove(tmp)
		tmp = out
	}
	p, err := ffprobe(tmp)
	if err != nil {
		return nil, fmt.Errorf("%s: can't read it as audio", name)
	}
	tags := map[string]string{}
	for k, v := range p.Format.Tags {
		tags[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			for k, v := range s.Tags {
				if _, ok := tags[strings.ToLower(k)]; !ok {
					tags[strings.ToLower(k)] = strings.TrimSpace(v)
				}
			}
			break
		}
	}
	ext := strings.ToLower(filepath.Ext(name))
	base := strings.TrimSuffix(name, filepath.Ext(name))
	artist := first(tags["album_artist"], tags["albumartist"], tags["artist"], "Unknown artist")
	album := first(tags["album"], "Singles")
	title := first(tags["title"], base)
	fname := safeName(title) + ext
	if n := leadingInt(first(tags["track"], tags["tracknumber"])); n > 0 {
		prefix := fmt.Sprintf("%02d ", n)
		if d := leadingInt(first(tags["disc"], tags["discnumber"])); d > 1 {
			prefix = fmt.Sprintf("%d-%02d ", d, n)
		}
		fname = prefix + fname
	}
	relDir := safeName(artist) + "/" + safeName(album)
	if err := os.MkdirAll(filepath.Join(u.lib.root, filepath.FromSlash(relDir)), 0o755); err != nil {
		return nil, err
	}
	rel := relDir + "/" + fname
	for i := 2; ; i++ { // never overwrite: "Song (2).flac"
		dst := filepath.Join(u.lib.root, filepath.FromSlash(rel))
		if _, err := os.Stat(dst); errors.Is(err, os.ErrNotExist) {
			break
		}
		if sameFile(tmp, dst) { // the same song uploaded again: keep the one we have
			os.Remove(tmp)
			if t := u.lib.Get(idOf(rel)); t != nil {
				return t, nil
			}
			return u.lib.Add(rel)
		}
		rel = relDir + "/" + strings.TrimSuffix(fname, ext) + fmt.Sprintf(" (%d)", i) + ext
	}
	if err := os.Rename(tmp, filepath.Join(u.lib.root, filepath.FromSlash(rel))); err != nil {
		return nil, err
	}
	t, err := u.lib.Add(rel)
	if err == nil {
		u.lib.ForgetCover(t.AlbumID)
	}
	return t, err
}

// uploadTags: the Upload page can file songs under an artist / album of your choice, whatever their tags say.
func uploadTags(q map[string][]string) map[string]string {
	set := map[string]string{}
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	if a := get("artist"); a != "" {
		set["artist"], set["album_artist"] = a, a
	}
	if a := get("album"); a != "" {
		set["album"] = a
	}
	if y := get("year"); y != "" {
		set["date"] = y
	}
	return set
}

func (u *Uploads) unzip(path string, res *UploadResult, set map[string]string) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return errors.New("can't open the .zip")
	}
	defer zr.Close()
	var cover *zip.File
	coverRank := 99
	dirs := map[string]bool{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasPrefix(filepath.Base(f.Name), ".") || strings.Contains(f.Name, "__MACOSX") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(f.Name))
		if imageExt[ext] {
			n := strings.ToLower(filepath.Base(f.Name))
			rank := 5
			for i, w := range []string{"cover", "folder", "front", "album"} {
				if strings.HasPrefix(n, w) {
					rank = i
					break
				}
			}
			if rank < coverRank {
				cover, coverRank = f, rank
			}
			continue
		}
		if !audioExt[ext] && !videoExt[ext] {
			continue
		}
		tmp, err := u.extract(f)
		if err != nil {
			res.Skip = append(res.Skip, filepath.Base(f.Name)+": "+err.Error())
			continue
		}
		var t *Track
		if videoExt[ext] {
			t, err = u.video(tmp, filepath.Base(f.Name), set)
		} else {
			t, err = u.file(tmp, filepath.Base(f.Name), set)
		}
		if err != nil {
			os.Remove(tmp)
			res.Skip = append(res.Skip, err.Error())
			continue
		}
		res.Tracks = append(res.Tracks, t)
		dirs[filepath.Dir(u.lib.Abs(t))] = true
	}
	if len(res.Tracks) == 0 {
		return errors.New("no audio files in the .zip")
	}
	if cover != nil {
		ext := strings.ToLower(filepath.Ext(cover.Name))
		for d := range dirs {
			dst := filepath.Join(d, "cover"+ext)
			if _, err := os.Stat(dst); err == nil {
				continue
			}
			if tmp, err := u.extract(cover); err == nil {
				if os.Rename(tmp, dst) != nil {
					os.Remove(tmp)
				}
			}
		}
		for _, t := range res.Tracks {
			u.lib.ForgetCover(t.AlbumID)
		}
	}
	return nil
}

func (u *Uploads) extract(f *zip.File) (string, error) {
	if f.UncompressedSize64 > maxFile {
		return "", errors.New("too big")
	}
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	tmp := filepath.Join(u.dir, "x"+randID())
	out, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, io.LimitReader(rc, maxFile))
	out.Close()
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

func randID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// safeName makes a tag usable as a folder / file name on the NTFS data drive.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r < 32, strings.ContainsRune(`<>:"/\|?*`, r):
			return '_'
		}
		return r
	}, s)
	s = strings.TrimRight(strings.TrimSpace(s), ". ")
	for len(s) > 120 {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	if s == "" || s == "." || s == ".." {
		s = "_"
	}
	return s
}

func sameFile(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	if err1 != nil || err2 != nil || fa.Size() != fb.Size() {
		return false
	}
	return fileHash(a) == fileHash(b)
}

func fileHash(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return p
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}
