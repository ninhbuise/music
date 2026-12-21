// music: a lossless music library for the home server. Files live in MUSIC_DIR (the data drive),
// the page is at /music (reached through home-lofi's rewrite, like /games), and the queue can play
// either on the server's own sound card (3.5 mm jack -> Marshall Stanmore IV) or in the browser.
// The Dapan Discord bot drives it with MUSIC_TOKEN.
package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const Base = "/music"

//go:embed web
var webFS embed.FS

type App struct {
	tor      *Torrents
	spotify  *Spotify
	lib      *Library
	spk      *Speaker
	up       *Uploads
	password string
	token    string
	key      []byte
	web      fs.FS
	access   *Access
	artists  *Artists
	castURL  string // the YouTube cast receiver (youtube-cast/)

	editMu sync.Mutex
	failMu sync.Mutex
	fails  map[string][]time.Time
}

func main() {
	loadEnv(".env")
	addr := env("MUSIC_ADDR", "127.0.0.1:8310")
	data := env("MUSIC_DATA", "data")
	root := env("MUSIC_DIR", "/mnt/data/music")
	device := env("MUSIC_ALSA_DEVICE", "default")
	app := &App{password: os.Getenv("MUSIC_PASSWORD"), token: os.Getenv("MUSIC_TOKEN"), fails: map[string][]time.Time{}}
	// home-lofi's Cloudflare Access settings: signed in to home-lofi = signed in here
	lofi := readKeys(env("MUSIC_ACCESS_ENV", os.ExpandEnv("$HOME/projects/home-lofi/.env")), "CF_ACCESS_TEAM", "CF_ACCESS_AUD", "HUB_EMAILS", "SPOTIFY_CLIENT_ID", "SPOTIFY_CLIENT_SECRET")
	app.spotify = &Spotify{id: first(os.Getenv("SPOTIFY_CLIENT_ID"), lofi["SPOTIFY_CLIENT_ID"]), secret: first(os.Getenv("SPOTIFY_CLIENT_SECRET"), lofi["SPOTIFY_CLIENT_SECRET"]), http: &http.Client{Timeout: 8 * time.Second}}
	app.access = NewAccess(first(os.Getenv("CF_ACCESS_TEAM"), lofi["CF_ACCESS_TEAM"]), first(os.Getenv("CF_ACCESS_AUD"), lofi["CF_ACCESS_AUD"]), first(os.Getenv("HUB_EMAILS"), lofi["HUB_EMAILS"]))
	if app.password != "" && len(app.password) < 8 {
		log.Fatal("MUSIC_PASSWORD must be 8+ characters (or empty: home-lofi login only)")
	}
	if app.password == "" && !app.access.On() {
		log.Fatal("no way to sign in: set MUSIC_PASSWORD, or CF_ACCESS_TEAM + CF_ACCESS_AUD (home-lofi's .env)")
	}
	lib, err := NewLibrary(root, data)
	if err != nil {
		log.Fatal(err)
	}
	app.lib = lib
	app.spk = NewSpeaker(lib, device, data)
	app.up = NewUploads(lib)
	app.artists = NewArtists(data)
	app.tor = NewTorrents(app.up, env("QBIT_URL", "http://127.0.0.1:8081"), env("MUSIC_TORRENT_DIR", "/mnt/data/Downloads/music"), data)
	app.key = sessionKey(data)
	app.castURL = env("MUSIC_CAST_URL", "http://127.0.0.1:8312")
	ytCookies = filepath.Join(data, "youtube-cookies.txt")
	if dev := os.Getenv("MUSIC_WEB"); dev != "" {
		app.web = os.DirFS(dev)
	} else if app.web, err = fs.Sub(webFS, "web"); err != nil {
		log.Fatal(err)
	}
	go func() {
		a, r, err := lib.Scan()
		log.Printf("scan: %d tracks, %d new, %d gone, err=%v", len(lib.All()), a, r, err)
	}()

	srv := &http.Server{Addr: addr, Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 16 << 10}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-stop
		app.spk.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
		srv.Close()
	}()
	log.Printf("music on http://%s%s (library %s, speaker %s)", addr, Base, root, device)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func (a *App) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST "+Base+"/api/login", a.login)
	m.HandleFunc("POST "+Base+"/api/logout", a.logout)
	m.HandleFunc("GET "+Base+"/api/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"authed": a.authed(r), "user": a.access.User(r), "access": a.access.On(), "password": a.password != ""})
	})
	priv := func(pattern string, h http.HandlerFunc) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !a.authed(r) {
				http.Error(w, "sign in first", http.StatusUnauthorized)
				return
			}
			// writes from a page need JSON or our own header: a form on another site can send neither without CORS
			if r.Method != "GET" && r.Header.Get("Authorization") == "" && r.Header.Get("X-Music") != "1" {
				http.Error(w, "missing X-Music header", http.StatusForbidden)
				return
			}
			h(w, r)
		})
	}
	// library songs and Spotify's for one query (home-lofi's Speaker tab); Spotify's play through yt-dlp
	priv("GET "+Base+"/api/find", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		found, err := a.spotify.Search(q, 8)
		res := map[string]any{"library": []*Track{}, "spotify": found}
		if strings.TrimSpace(q) != "" {
			res["library"] = a.lib.Search(q, 8)
		}
		if err != nil {
			res["error"] = err.Error()
		}
		writeJSON(w, res)
	})
	priv("GET "+Base+"/api/library", func(w http.ResponseWriter, r *http.Request) {
		a.lib.mu.RLock()
		scanning := a.lib.scanning
		a.lib.mu.RUnlock()
		writeJSON(w, map[string]any{"tracks": a.lib.All(), "scanning": scanning})
	})
	priv("GET "+Base+"/api/search", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 200 {
			limit = 25
		}
		writeJSON(w, a.lib.Search(r.URL.Query().Get("q"), limit))
	})
	priv("GET "+Base+"/api/albums", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.albums(r.URL.Query().Get("q"), 25))
	})
	priv("GET "+Base+"/api/album/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.lib.Album(r.PathValue("id")))
	})
	priv("GET "+Base+"/api/track/{id}", func(w http.ResponseWriter, r *http.Request) {
		t := a.lib.Get(r.PathValue("id"))
		if t == nil {
			http.NotFound(w, r)
			return
		}
		// the bot (same machine) plays the file itself in Discord voice
		writeJSON(w, map[string]any{"track": t, "file": a.lib.Abs(t)})
	})
	priv("GET "+Base+"/api/stream/{id}", a.stream)
	// a YouTube playlist (or video) as songs for the queue, and their sound for "This device": youtube.go
	priv("GET "+Base+"/api/youtube", func(w http.ResponseWriter, r *http.Request) {
		l, err := youTubeList(r.Context(), r.URL.Query().Get("url"))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, l)
	})
	priv("GET "+Base+"/api/youtube/search", a.YouTubeSearch)
	priv("GET "+Base+"/api/youtube/suggest", a.YouTubeSuggest)
	priv("GET "+Base+"/api/youtube/{id}", a.YouTubeStream)
	a.accountRoutes(priv)
	priv("GET "+Base+"/api/cover/{id}", func(w http.ResponseWriter, r *http.Request) {
		t := a.lib.Get(r.PathValue("id"))
		if t == nil {
			http.NotFound(w, r)
			return
		}
		p, err := a.lib.Cover(t)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, no-cache") // a cover set from the page shows at once
		http.ServeFile(w, r, p)
	})
	// editing: song tags (written into the files), album covers, artist pictures: edit.go
	priv("POST "+Base+"/api/edit", func(w http.ResponseWriter, r *http.Request) {
		var edits []Edit
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&edits); err != nil || len(edits) == 0 {
			http.Error(w, "bad request", 400)
			return
		}
		a.editMu.Lock()
		defer a.editMu.Unlock()
		res := map[string]any{}
		moved := map[string]string{}
		var errs []string
		for _, e := range edits {
			t, err := a.Apply(e)
			if err != nil {
				name := e.ID
				if o := a.lib.Get(e.ID); o != nil {
					name = o.Title
				}
				errs = append(errs, name+": "+err.Error())
				continue
			}
			moved[e.ID] = t.ID
		}
		res["moved"], res["errors"] = moved, errs
		writeJSON(w, res)
	})
	priv("POST "+Base+"/api/album/{id}/cover", func(w http.ResponseWriter, r *http.Request) {
		if err := a.SetAlbumCover(w, r); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	a.artistRoutes(priv)
	priv("GET "+Base+"/api/artist/image", a.ArtistImage)
	priv("POST "+Base+"/api/artist/image", func(w http.ResponseWriter, r *http.Request) {
		if err := a.SetArtistImage(w, r); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	priv("POST "+Base+"/api/upload", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		res, err := a.up.Chunk(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, res)
	})
	priv("POST "+Base+"/api/rescan", func(w http.ResponseWriter, r *http.Request) {
		added, removed, err := a.lib.Scan()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, map[string]int{"added": added, "removed": removed, "total": len(a.lib.All())})
	})
	// albums by torrent (magnet / .torrent link / .torrent file) through qBittorrent: torrent.go
	priv("GET "+Base+"/api/torrents", func(w http.ResponseWriter, r *http.Request) {
		rows, err := a.tor.List()
		res := map[string]any{"torrents": rows}
		if err != nil {
			res["error"] = err.Error()
		}
		writeJSON(w, res)
	})
	priv("POST "+Base+"/api/torrents", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Link, File, Filename string
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&b); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		if err := a.tor.Add(b.Link, b.File, b.Filename); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	priv("POST "+Base+"/api/torrents/remove", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Hash string }
		json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&b)
		if err := a.tor.Remove(b.Hash); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	priv("DELETE "+Base+"/api/track/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		a.spk.Forget(id)
		if err := a.lib.Remove(id); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	priv("POST "+Base+"/api/similar", func(w http.ResponseWriter, r *http.Request) { // what "This device" plays after its queue
		var b struct {
			Seeds []Seed
			Have  []string
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil || len(b.Seeds) == 0 {
			http.Error(w, "bad request", 400)
			return
		}
		songs, err := findSimilar(r.Context(), b.Seeds, b.Have)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]any{"songs": songs})
	})
	priv("GET "+Base+"/api/speaker", func(w http.ResponseWriter, r *http.Request) {
		st := a.spk.State()
		if st.Rev == r.URL.Query().Get("have") { // the page has this queue already: a long one is not sent every 1.5 s
			st.Queue, st.Ext = nil, nil
		}
		writeJSON(w, st)
	})
	priv("POST "+Base+"/api/speaker", func(w http.ResponseWriter, r *http.Request) {
		var c Command
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&c); err != nil {
			http.Error(w, "bad JSON", 400)
			return
		}
		if c.Action == "play-album" || c.Action == "add-album" { // the bot names an album, not its tracks
			for _, t := range a.lib.Album(c.Mode) {
				c.IDs = append(c.IDs, t.ID)
			}
			c.Action = strings.TrimSuffix(c.Action, "-album")
		}
		st, err := a.spk.Do(c)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "state": st})
			return
		}
		writeJSON(w, st)
	})

	static := http.StripPrefix(Base+"/", http.FileServerFS(a.web))
	m.HandleFunc("GET "+Base+"/", func(w http.ResponseWriter, r *http.Request) {
		// no-cache on every page file, not only the page: otherwise Cloudflare keeps an old style.css/app.js for hours
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob: https://i.ytimg.com https://i.scdn.co; media-src 'self' blob:; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com")
		static.ServeHTTP(w, r)
	})
	// home-lofi (Next.js) drops the trailing slash, so the page lives at /music itself (its links are absolute)
	m.HandleFunc("GET "+Base, func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = Base + "/"
		m.ServeHTTP(w, r2)
	})
	return m
}

type Album struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Year   int    `json:"year,omitempty"`
	Tracks int    `json:"tracks"`
	First  string `json:"first"` // a track id, for the cover
}

func (a *App) albums(q string, limit int) []Album {
	words := strings.Fields(fold(q))
	out := []Album{}
	idx := map[string]int{}
	for _, t := range a.lib.All() {
		if i, ok := idx[t.AlbumID]; ok {
			out[i].Tracks++
			continue
		}
		hay := fold(t.Album + " " + artistOf(t))
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
			}
		}
		if !ok || len(out) >= limit {
			continue
		}
		idx[t.AlbumID] = len(out)
		out = append(out, Album{ID: t.AlbumID, Title: t.Album, Artist: artistOf(t), Year: t.Year, Tracks: 1, First: t.ID})
	}
	return out
}

// stream sends the original file (with Range, so seeking works). ?flac=1 transcodes on the fly for
// formats the browser can't play (ALAC in Chrome, APE, WavPack, DSD...), still lossless.
func (a *App) stream(w http.ResponseWriter, r *http.Request) {
	t := a.lib.Get(r.PathValue("id"))
	if t == nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("flac") == "" {
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeFile(w, r, a.lib.Abs(t))
		return
	}
	args := []string{"-nostdin", "-v", "error"}
	if ss, _ := strconv.ParseFloat(r.URL.Query().Get("t"), 64); ss > 0 {
		args = append(args, "-ss", strconv.FormatFloat(ss, 'f', 2, 64))
	}
	args = append(args, "-i", a.lib.Abs(t), "-map", "0:a:0", "-c:a", "flac")
	if t.Rate > 192000 {
		args = append(args, "-ar", "192000", "-sample_fmt", "s32")
	}
	args = append(args, "-f", "flac", "-")
	cmd := exec.CommandContext(r.Context(), "ffmpeg", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if err := cmd.Start(); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "audio/flac")
	bufio.NewReader(out).WriteTo(w)
	cmd.Wait()
}

// --- auth: one shared password for the page (a signed cookie), MUSIC_TOKEN for the bot ---

const cookieName = "music_session"

func (a *App) authed(r *http.Request) bool {
	if a.access.User(r) != "" {
		return true
	}
	if a.token != "" {
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") &&
			subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(h, "Bearer ")), []byte(a.token)) == 1 {
			return true
		}
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	exp, sig, ok := strings.Cut(c.Value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(a.sign(exp))) {
		return false
	}
	n, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && time.Now().Unix() < n
}

func (a *App) sign(s string) string {
	h := hmac.New(sha256.New, a.key)
	h.Write([]byte(s))
	return hex.EncodeToString(h.Sum(nil))
}

func clientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	if ip := r.Header.Get("X-Forwarded-For"); ip != "" {
		return strings.TrimSpace(strings.Split(ip, ",")[0])
	}
	return r.RemoteAddr
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	a.failMu.Lock()
	var recent []time.Time
	for _, t := range a.fails[ip] {
		if time.Since(t) < 15*time.Minute {
			recent = append(recent, t)
		}
	}
	a.fails[ip] = recent
	a.failMu.Unlock()
	if len(recent) >= 10 {
		http.Error(w, "too many wrong passwords, try again in 15 minutes", http.StatusTooManyRequests)
		return
	}
	if a.password == "" {
		http.Error(w, "password sign-in is off: sign in to home-lofi", http.StatusUnauthorized)
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	if subtle.ConstantTimeCompare([]byte(body.Password), []byte(a.password)) != 1 {
		a.failMu.Lock()
		a.fails[ip] = append(a.fails[ip], time.Now())
		a.failMu.Unlock()
		time.Sleep(700 * time.Millisecond)
		http.Error(w, "wrong password", http.StatusUnauthorized)
		return
	}
	exp := strconv.FormatInt(time.Now().Add(180*24*time.Hour).Unix(), 10)
	secure := r.Header.Get("X-Forwarded-Proto") == "https" || r.Header.Get("CF-Visitor") != "" || r.TLS != nil
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: exp + "." + a.sign(exp), Path: Base, MaxAge: 180 * 24 * 3600,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
	writeJSON(w, map[string]bool{"authed": true})
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: Base, MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}

// sessionKey signs cookies; changing the password also logs every browser out.
func sessionKey(data string) []byte {
	p := filepath.Join(data, "session.key")
	b, err := os.ReadFile(p)
	if err != nil || len(b) < 32 {
		b = []byte(randID() + randID())
		os.WriteFile(p, b, 0o600)
	}
	h := sha256.Sum256(append(b, []byte(os.Getenv("MUSIC_PASSWORD"))...))
	return h[:]
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// loadEnv reads KEY=value lines into the environment (values already set win).
func loadEnv(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if os.Getenv(k) == "" {
			os.Setenv(k, v)
		}
	}
}

// readKeys reads only the named KEY=value lines of an env file.
func readKeys(path string, keys ...string) map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && slices.Contains(keys, strings.TrimSpace(k)) {
			out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return out
}
