package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Torrents downloads albums with the qBittorrent already on this server (the one media-admin uses; its Web API
// on QBIT_URL with "bypass authentication for clients on localhost" on). Each one is added under the "music"
// category into a staging folder on the same drive; when it completes, its audio files are taken out of
// qBittorrent (the torrent is removed, files kept) and moved into the library as Artist/Album/ like uploads,
// with the best picture in it as the cover. What happened to each is kept in data/torrents.json.
type Torrents struct {
	up   *Uploads
	qb   string
	dir  string
	file string
	http *http.Client
	mu   sync.Mutex
	done map[string]*Imported // by info hash
	busy map[string]bool
}

type Imported struct {
	Name   string   `json:"name"`
	At     int64    `json:"at"`
	Tracks int      `json:"tracks"`
	Skip   []string `json:"skipped,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// TorrentRow is one line of the page's list: a download in qBittorrent, or one already imported.
type TorrentRow struct {
	Hash     string    `json:"hash"`
	Name     string    `json:"name"`
	State    string    `json:"state"` // qBittorrent's, or "importing" / "imported" / "failed"
	Progress float64   `json:"progress"`
	Size     int64     `json:"size"`
	Speed    int64     `json:"speed"`
	ETA      int64     `json:"eta"`
	Seeds    int       `json:"seeds"`
	Added    int64     `json:"added"`
	Result   *Imported `json:"result,omitempty"`
}

const torrentCategory = "music"

var hashRe = regexp.MustCompile(`^[0-9a-fA-F]{40}$|^[0-9a-fA-F]{64}$`)

func NewTorrents(up *Uploads, qb, dir, dataDir string) *Torrents {
	t := &Torrents{up: up, qb: strings.TrimRight(qb, "/"), dir: dir, file: filepath.Join(dataDir, "torrents.json"),
		http: &http.Client{Timeout: 20 * time.Second}, done: map[string]*Imported{}, busy: map[string]bool{}}
	if b, err := os.ReadFile(t.file); err == nil {
		json.Unmarshal(b, &t.done)
	}
	os.MkdirAll(dir, 0o755)
	go t.watch()
	return t
}

func (t *Torrents) save() {
	b, _ := json.MarshalIndent(t.done, "", " ")
	os.WriteFile(t.file, b, 0o644)
}

// api calls qBittorrent's Web API: form fields, plus a .torrent file when given.
func (t *Torrents) api(path string, fields map[string]string, torrent []byte, name string) ([]byte, error) {
	var body bytes.Buffer
	ctype := "application/x-www-form-urlencoded"
	if torrent != nil {
		mw := multipart.NewWriter(&body)
		for k, v := range fields {
			mw.WriteField(k, v)
		}
		fw, _ := mw.CreateFormFile("torrents", name)
		fw.Write(torrent)
		mw.Close()
		ctype = mw.FormDataContentType()
	} else {
		v := url.Values{}
		for k, x := range fields {
			v.Set(k, x)
		}
		body.WriteString(v.Encode())
	}
	req, _ := http.NewRequest("POST", t.qb+"/api/v2"+path, &body)
	req.Header.Set("Content-Type", ctype)
	res, err := t.http.Do(req)
	if err != nil {
		return nil, errors.New("qBittorrent is not answering (is qbittorrent.service running?)")
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode == http.StatusForbidden {
		return nil, errors.New("qBittorrent refused: turn on \"Bypass authentication for clients on localhost\"")
	}
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("qBittorrent answered %s: %.200s", res.Status, b)
	}
	return b, nil
}

type qbTorrent struct {
	Hash        string  `json:"hash"`
	Name        string  `json:"name"`
	State       string  `json:"state"`
	Progress    float64 `json:"progress"`
	Size        int64   `json:"size"`
	Dlspeed     int64   `json:"dlspeed"`
	ETA         int64   `json:"eta"`
	NumSeeds    int     `json:"num_seeds"`
	AddedOn     int64   `json:"added_on"`
	ContentPath string  `json:"content_path"`
	SavePath    string  `json:"save_path"`
}

func (t *Torrents) mine() ([]qbTorrent, error) {
	b, err := t.api("/torrents/info", map[string]string{"category": torrentCategory}, nil, "")
	if err != nil {
		return nil, err
	}
	var list []qbTorrent
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// Add takes a magnet link, an http(s) link to a .torrent, or a .torrent file (base64).
func (t *Torrents) Add(link, fileB64, filename string) error {
	t.api("/torrents/createCategory", map[string]string{"category": torrentCategory, "savePath": t.dir}, nil, "") // exists already: fine
	fields := map[string]string{"savepath": t.dir, "category": torrentCategory, "root_folder": "true", "contentLayout": "Subfolder"}
	var file []byte
	link = strings.TrimSpace(link)
	switch {
	case link != "":
		var links []string
		for _, l := range strings.Split(link, "\n") {
			l = strings.TrimSpace(l)
			if l == "" {
				continue
			}
			if !strings.HasPrefix(l, "magnet:?") && !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") {
				return errors.New("paste a magnet link (magnet:?…) or a link to a .torrent file")
			}
			links = append(links, l)
		}
		if len(links) == 0 {
			return errors.New("paste a magnet link or a .torrent link")
		}
		fields["urls"] = strings.Join(links, "\n")
	case fileB64 != "":
		b, err := base64.StdEncoding.DecodeString(fileB64)
		if err != nil || !bytes.HasPrefix(b, []byte("d")) {
			return errors.New("that isn't a .torrent file")
		}
		file = b
		if filename == "" {
			filename = "music.torrent"
		}
	default:
		return errors.New("paste a magnet link or choose a .torrent file")
	}
	out, err := t.api("/torrents/add", fields, file, filename)
	if err != nil {
		return err
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(out))), "fail") {
		return errors.New("qBittorrent couldn't add it (already added, or not a valid torrent)")
	}
	return nil
}

// Remove cancels a download (its partial files go too), or forgets an imported one (the songs stay).
func (t *Torrents) Remove(hash string) error {
	if !hashRe.MatchString(hash) {
		return errors.New("no such torrent")
	}
	hash = strings.ToLower(hash)
	t.mu.Lock()
	if t.busy[hash] {
		t.mu.Unlock()
		return errors.New("it is being imported right now")
	}
	if _, ok := t.done[hash]; ok {
		delete(t.done, hash)
		t.save()
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()
	list, err := t.mine()
	if err != nil {
		return err
	}
	for _, q := range list { // only ever this server's own downloads
		if strings.EqualFold(q.Hash, hash) {
			_, err := t.api("/torrents/delete", map[string]string{"hashes": hash, "deleteFiles": "true"}, nil, "")
			return err
		}
	}
	return errors.New("no such torrent")
}

// List: downloads still in qBittorrent, then the imported ones, newest first.
func (t *Torrents) List() ([]TorrentRow, error) {
	list, err := t.mine()
	rows := []TorrentRow{}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, q := range list {
		h := strings.ToLower(q.Hash)
		if t.done[h] != nil {
			continue
		}
		st := q.State
		if t.busy[h] {
			st = "importing"
		}
		rows = append(rows, TorrentRow{Hash: h, Name: q.Name, State: st, Progress: q.Progress, Size: q.Size, Speed: q.Dlspeed, ETA: q.ETA, Seeds: q.NumSeeds, Added: q.AddedOn})
	}
	for h, d := range t.done {
		st := "imported"
		if d.Error != "" {
			st = "failed"
		}
		rows = append(rows, TorrentRow{Hash: h, Name: d.Name, State: st, Progress: 1, Added: d.At, Result: d})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Added > rows[j].Added })
	return rows, err
}

func (t *Torrents) watch() {
	for {
		time.Sleep(10 * time.Second)
		list, err := t.mine()
		if err != nil {
			continue
		}
		for _, q := range list {
			h := strings.ToLower(q.Hash)
			t.mu.Lock()
			skip := t.done[h] != nil || t.busy[h] || q.Progress < 1
			if !skip {
				t.busy[h] = true
			}
			t.mu.Unlock()
			if !skip {
				t.importOne(h, q)
			}
		}
	}
}

// importOne takes a finished download out of qBittorrent and files its songs into the library.
func (t *Torrents) importOne(hash string, q qbTorrent) {
	res := &Imported{Name: q.Name, At: time.Now().Unix()}
	defer func() {
		t.mu.Lock()
		delete(t.busy, hash)
		t.done[hash] = res
		t.save()
		t.mu.Unlock()
		log.Printf("torrent %q: %d songs imported %s", q.Name, res.Tracks, res.Error)
	}()
	src := q.ContentPath
	if src == "" || !within(t.dir, src) {
		res.Error = "the download is not in the music staging folder"
		return
	}
	// stop qBittorrent touching the files before they move (the torrent goes, the files stay)
	if _, err := t.api("/torrents/delete", map[string]string{"hashes": hash, "deleteFiles": "false"}, nil, ""); err != nil {
		res.Error = err.Error()
		return
	}
	time.Sleep(2 * time.Second)
	var cover string
	coverRank := 99
	dirs := map[string]bool{}
	var added []*Track
	filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if imageExt[ext] {
			n := strings.ToLower(d.Name())
			rank := 5
			for i, w := range []string{"cover", "folder", "front", "album"} {
				if strings.HasPrefix(n, w) {
					rank = i
					break
				}
			}
			if rank < coverRank {
				cover, coverRank = p, rank
			}
			return nil
		}
		if !audioExt[ext] {
			return nil
		}
		tr, err := t.up.file(p, d.Name(), nil) // moves it (same drive) to Artist/Album/
		if err != nil {
			res.Skip = append(res.Skip, err.Error())
			return nil
		}
		added = append(added, tr)
		dirs[filepath.Dir(t.up.lib.Abs(tr))] = true
		return nil
	})
	res.Tracks = len(added)
	if cover != "" {
		ext := strings.ToLower(filepath.Ext(cover))
		for d := range dirs {
			if dst := filepath.Join(d, "cover"+ext); !fileExists(dst) {
				if b, err := os.ReadFile(cover); err == nil {
					os.WriteFile(dst, b, 0o644)
				}
			}
		}
		for _, tr := range added {
			t.up.lib.ForgetCover(tr.AlbumID)
		}
	}
	if len(added) == 0 {
		res.Error = "no audio files in it"
		return // its files stay in the staging folder, to look at
	}
	os.RemoveAll(src) // what is left: logs, cue sheets, scans
}

func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}
