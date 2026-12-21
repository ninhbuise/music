package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Track is one audio file in the library. Path is relative to the music folder.
type Track struct {
	ID          string  `json:"id"`
	Path        string  `json:"path"`
	Title       string  `json:"title"`
	Artist      string  `json:"artist"`
	AlbumArtist string  `json:"albumArtist"`
	Album       string  `json:"album"`
	AlbumID     string  `json:"albumId"`
	Disc        int     `json:"disc,omitempty"`
	No          int     `json:"no,omitempty"`
	Year        int     `json:"year,omitempty"`
	Genre       string  `json:"genre,omitempty"`
	Duration    float64 `json:"duration"`
	Codec       string  `json:"codec"`
	Rate        int     `json:"rate"`
	Bits        int     `json:"bits,omitempty"`
	Channels    int     `json:"channels"`
	Bitrate     int     `json:"bitrate,omitempty"` // kbps
	Lossless    bool    `json:"lossless"`
	Size        int64   `json:"size"`
	MTime       int64   `json:"mtime"`
	Added       int64   `json:"added"`
	Embedded    bool    `json:"embedded,omitempty"` // has an embedded picture
	Source      string  `json:"source,omitempty"`
	Auto        bool    `json:"auto,omitempty"` // a stream the server suggested (similar.go)
	Art         string  `json:"art,omitempty"`  // a stream's cover picture URL   // not a file: a yt-dlp URL or "ytsearch1:…" (Spotify / YouTube songs on the speaker)
}

var audioExt = map[string]bool{
	".flac": true, ".m4a": true, ".alac": true, ".wav": true, ".aif": true, ".aiff": true, ".ape": true,
	".wv": true, ".tta": true, ".dsf": true, ".dff": true, ".mp3": true, ".ogg": true, ".opus": true, ".aac": true,
}

var losslessCodec = map[string]bool{
	"flac": true, "alac": true, "wavpack": true, "ape": true, "tta": true, "mlp": true, "truehd": true,
	"dsd_lsbf": true, "dsd_msbf": true, "dsd_lsbf_planar": true, "dsd_msbf_planar": true,
}

type Library struct {
	root, data string
	mu         sync.RWMutex
	tracks     map[string]*Track
	scanMu     sync.Mutex
	scanning   bool
}

func NewLibrary(root, data string) (*Library, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(data, "covers"), 0o755); err != nil {
		return nil, err
	}
	l := &Library{root: root, data: data, tracks: map[string]*Track{}}
	if b, err := os.ReadFile(filepath.Join(data, "library.json")); err == nil {
		var list []*Track
		if json.Unmarshal(b, &list) == nil {
			for _, t := range list {
				l.tracks[t.ID] = t
			}
		}
	}
	return l, nil
}

func idOf(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:6])
}

func albumKey(t *Track) string {
	a := t.AlbumArtist
	if a == "" {
		a = t.Artist
	}
	return idOf(strings.ToLower(a + "\x00" + t.Album + "\x00" + filepath.Dir(t.Path)))
}

func (l *Library) Abs(t *Track) string { return filepath.Join(l.root, filepath.FromSlash(t.Path)) }

func (l *Library) Get(id string) *Track {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.tracks[id]
}

// All returns every track sorted by album artist, album, disc, number.
func (l *Library) All() []*Track {
	l.mu.RLock()
	out := make([]*Track, 0, len(l.tracks))
	for _, t := range l.tracks {
		out = append(out, t)
	}
	l.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := strings.ToLower(artistOf(a)), strings.ToLower(artistOf(b)); x != y {
			return x < y
		}
		if x, y := strings.ToLower(a.Album), strings.ToLower(b.Album); x != y {
			return x < y
		}
		if a.Disc != b.Disc {
			return a.Disc < b.Disc
		}
		if a.No != b.No {
			return a.No < b.No
		}
		return a.Path < b.Path
	})
	return out
}

func artistOf(t *Track) string {
	if t.AlbumArtist != "" {
		return t.AlbumArtist
	}
	return t.Artist
}

// Search matches every word of q against title, artist, album (accents ignored).
func (l *Library) Search(q string, limit int) []*Track {
	words := strings.Fields(fold(q))
	out := []*Track{}
	for _, t := range l.All() {
		hay := fold(t.Title + " " + t.Artist + " " + t.AlbumArtist + " " + t.Album)
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, t)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}

// Album returns the tracks of one album, in order.
func (l *Library) Album(id string) []*Track {
	out := []*Track{}
	for _, t := range l.All() {
		if t.AlbumID == id {
			out = append(out, t)
		}
	}
	return out
}

func (l *Library) save() {
	l.mu.RLock()
	list := make([]*Track, 0, len(l.tracks))
	for _, t := range l.tracks {
		list = append(list, t)
	}
	l.mu.RUnlock()
	b, _ := json.Marshal(list)
	tmp := filepath.Join(l.data, "library.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(l.data, "library.json"))
	}
}

// Scan walks the music folder: new or changed files are probed, missing ones dropped.
func (l *Library) Scan() (added, removed int, err error) {
	l.scanMu.Lock()
	defer l.scanMu.Unlock()
	l.mu.Lock()
	l.scanning = true
	l.mu.Unlock()
	defer func() { l.mu.Lock(); l.scanning = false; l.mu.Unlock() }()

	seen := map[string]bool{}
	type job struct {
		rel string
		fi  fs.FileInfo
	}
	var jobs []job
	err = filepath.WalkDir(l.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != l.root && (strings.HasPrefix(name, ".") || name == "$RECYCLE.BIN" || name == "System Volume Information") {
				return filepath.SkipDir
			}
			return nil
		}
		if !audioExt[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		rel, _ := filepath.Rel(l.root, p)
		rel = filepath.ToSlash(rel)
		id := idOf(rel)
		seen[id] = true
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if t := l.Get(id); t != nil && t.Size == fi.Size() && t.MTime == fi.ModTime().Unix() {
			return nil
		}
		jobs = append(jobs, job{rel, fi})
		return nil
	})
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func(j job) {
			defer wg.Done()
			defer func() { <-sem }()
			t, err := l.probe(j.rel)
			if err != nil {
				log.Printf("skip %s: %v", j.rel, err)
				return
			}
			l.mu.Lock()
			if old := l.tracks[t.ID]; old != nil {
				t.Added = old.Added
			} else {
				added++
			}
			l.tracks[t.ID] = t
			l.mu.Unlock()
		}(j)
	}
	wg.Wait()
	l.mu.Lock()
	for id := range l.tracks {
		if !seen[id] {
			delete(l.tracks, id)
			removed++
		}
	}
	l.mu.Unlock()
	l.save()
	return
}

// Add probes one file already inside the music folder and puts it in the library.
func (l *Library) Add(rel string) (*Track, error) {
	t, err := l.probe(rel)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	if old := l.tracks[t.ID]; old != nil {
		t.Added = old.Added
	}
	l.tracks[t.ID] = t
	l.mu.Unlock()
	l.save()
	return t, nil
}

func (l *Library) Remove(id string) error {
	t := l.Get(id)
	if t == nil {
		return errors.New("no such track")
	}
	abs := l.Abs(t)
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l.mu.Lock()
	delete(l.tracks, id)
	l.mu.Unlock()
	l.tidy(filepath.Dir(abs))
	l.save()
	return nil
}

// tidy removes album / artist folders left with no audio and no subfolders (a cover picture alone goes too).
func (l *Library) tidy(dir string) {
	for d := dir; d != l.root && strings.HasPrefix(d, l.root); d = filepath.Dir(d) {
		ents, _ := os.ReadDir(d)
		onlyArt := true
		for _, e := range ents {
			if e.IsDir() || audioExt[strings.ToLower(filepath.Ext(e.Name()))] {
				onlyArt = false
				break
			}
		}
		if !onlyArt {
			break
		}
		for _, e := range ents {
			os.Remove(filepath.Join(d, e.Name()))
		}
		if os.Remove(d) != nil {
			break
		}
	}
}

// drop forgets a track whose file has already been moved or replaced.
func (l *Library) drop(id string) {
	l.mu.Lock()
	delete(l.tracks, id)
	l.mu.Unlock()
}

type probeOut struct {
	Streams []struct {
		CodecType     string            `json:"codec_type"`
		CodecName     string            `json:"codec_name"`
		SampleRate    string            `json:"sample_rate"`
		Channels      int               `json:"channels"`
		BitsPerRaw    string            `json:"bits_per_raw_sample"`
		BitsPerSample int               `json:"bits_per_sample"`
		SampleFmt     string            `json:"sample_fmt"`
		BitRate       string            `json:"bit_rate"`
		Duration      string            `json:"duration"`
		Tags          map[string]string `json:"tags"`
		Disposition   map[string]int    `json:"disposition"`
	} `json:"streams"`
	Format struct {
		Duration string            `json:"duration"`
		BitRate  string            `json:"bit_rate"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
}

func ffprobe(abs string) (*probeOut, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "quiet", "-print_format", "json", "-show_format", "-show_streams", abs).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var p probeOut
	if err := json.Unmarshal(out, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (l *Library) probe(rel string) (*Track, error) {
	abs := filepath.Join(l.root, filepath.FromSlash(rel))
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	p, err := ffprobe(abs)
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for k, v := range p.Format.Tags {
		tags[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	t := &Track{ID: idOf(rel), Path: rel, Size: fi.Size(), MTime: fi.ModTime().Unix(), Added: time.Now().Unix()}
	found := false
	for _, s := range p.Streams {
		switch {
		case s.CodecType == "audio" && !found:
			found = true
			t.Codec = s.CodecName
			t.Rate, _ = strconv.Atoi(s.SampleRate)
			t.Channels = s.Channels
			if b, _ := strconv.Atoi(s.BitsPerRaw); b > 0 {
				t.Bits = b
			} else if s.BitsPerSample > 0 {
				t.Bits = s.BitsPerSample
			}
			if br, _ := strconv.Atoi(s.BitRate); br > 0 {
				t.Bitrate = br / 1000
			}
			if d, _ := strconv.ParseFloat(s.Duration, 64); d > 0 {
				t.Duration = d
			}
			for k, v := range s.Tags {
				if _, ok := tags[strings.ToLower(k)]; !ok {
					tags[strings.ToLower(k)] = strings.TrimSpace(v)
				}
			}
		case s.CodecType == "video" && s.Disposition["attached_pic"] == 1:
			t.Embedded = true
		}
	}
	if !found {
		return nil, errors.New("no audio stream")
	}
	if strings.HasPrefix(t.Codec, "pcm_") || losslessCodec[t.Codec] {
		t.Lossless = true
	}
	if !t.Lossless {
		t.Bits = 0
	}
	if t.Duration == 0 {
		t.Duration, _ = strconv.ParseFloat(p.Format.Duration, 64)
	}
	if t.Bitrate == 0 {
		if br, _ := strconv.Atoi(p.Format.BitRate); br > 0 {
			t.Bitrate = br / 1000
		}
	}
	t.Title = tags["title"]
	t.Artist = tags["artist"]
	t.AlbumArtist = first(tags["album_artist"], tags["albumartist"], tags["album artist"])
	t.Album = tags["album"]
	t.Genre = tags["genre"]
	t.No = leadingInt(first(tags["track"], tags["tracknumber"]))
	t.Disc = leadingInt(first(tags["disc"], tags["discnumber"]))
	t.Year = leadingInt(first(tags["date"], tags["year"], tags["originaldate"]))
	if t.Year < 1000 {
		t.Year = 0
	}
	// fall back to the folder layout Artist/Album/NN Title.ext
	parts := strings.Split(rel, "/")
	base := strings.TrimSuffix(parts[len(parts)-1], filepath.Ext(rel))
	if t.Title == "" {
		t.Title = base
		if n := leadingInt(base); n > 0 && t.No == 0 {
			t.No = n
			t.Title = strings.TrimLeft(strings.TrimLeft(base, "0123456789"), " .-_")
		}
	}
	if t.Album == "" && len(parts) >= 2 {
		t.Album = parts[len(parts)-2]
	}
	if t.Artist == "" {
		if len(parts) >= 3 {
			t.Artist = parts[len(parts)-3]
		} else {
			t.Artist = "Unknown artist"
		}
	}
	t.AlbumID = albumKey(t)
	return t, nil
}

func first(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func leadingInt(s string) int {
	s = strings.TrimSpace(s)
	n := 0
	for i, r := range s {
		if r < '0' || r > '9' {
			if i == 0 {
				return 0
			}
			break
		}
		n = n*10 + int(r-'0')
		if n > 1e6 {
			return 0
		}
	}
	return n
}

// fold lower-cases and strips Vietnamese / Latin accents for searching.
func fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if m, ok := accents[r]; ok {
			r = m
		}
		b.WriteRune(r)
	}
	return b.String()
}

var accents = func() map[rune]rune {
	m := map[rune]rune{}
	groups := map[rune]string{
		'a': "àáảãạăằắẳẵặâầấẩẫậäå",
		'e': "èéẻẽẹêềếểễệë",
		'i': "ìíỉĩịïî",
		'o': "òóỏõọôồốổỗộơờớởỡợöø",
		'u': "ùúủũụưừứửữựüû",
		'y': "ỳýỷỹỵÿ",
		'd': "đ",
		'n': "ñ",
		'c': "ç",
	}
	for base, list := range groups {
		for _, r := range list {
			m[r] = base
		}
	}
	return m
}()

// Cover returns a cached JPEG for the album of t: a picture in its folder, else the embedded one.
func (l *Library) Cover(t *Track) (string, error) {
	out := filepath.Join(l.data, "covers", t.AlbumID+".jpg")
	if fi, err := os.Stat(out); err == nil {
		if fi.Size() == 0 {
			return "", errors.New("no cover")
		}
		return out, nil
	}
	src := ""
	dir := filepath.Dir(l.Abs(t))
	if ents, err := os.ReadDir(dir); err == nil {
		best := 99
		for _, e := range ents {
			n := strings.ToLower(e.Name())
			ext := filepath.Ext(n)
			if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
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
	}
	args := []string{"-v", "error", "-y"}
	if src != "" {
		args = append(args, "-i", src)
	} else if t.Embedded {
		args = append(args, "-i", l.Abs(t), "-map", "0:v:0")
	} else {
		os.WriteFile(out, nil, 0o644) // remember: none
		return "", errors.New("no cover")
	}
	args = append(args, "-frames:v", "1", "-vf", "scale='min(640,iw)':-2", "-q:v", "3", "-f", "image2", "-c:v", "mjpeg", out+".tmp")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if b, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		os.Remove(out + ".tmp")
		os.WriteFile(out, nil, 0o644)
		return "", fmt.Errorf("cover: %v %s", err, b)
	}
	os.Rename(out+".tmp", out)
	return out, nil
}

// ForgetCover drops a cached cover so it is made again (after new files arrive in the folder).
func (l *Library) ForgetCover(albumID string) {
	os.Remove(filepath.Join(l.data, "covers", albumID+".jpg"))
}
