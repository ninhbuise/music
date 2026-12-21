package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// YouTube playlists for the queue: yt-dlp lists the videos (no download), and each one becomes a Stream.
// The speaker plays them like any other stream; a browser gets them from YouTubeStream.

const (
	ytMax    = 500 // songs taken from one playlist
	ytMaxMix = 50  // a YouTube Mix has no end
)

var (
	ytVideoID = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	ytListID  = regexp.MustCompile(`^[A-Za-z0-9_-]{2,80}$`)
)

// YouTubeList is what a link holds: a playlist's songs, or one song.
type YouTubeList struct {
	Title string  `json:"title"`
	Songs []Found `json:"songs"`
	Total int     `json:"total"` // songs in the whole playlist, when YouTube says so
	More  bool    `json:"more"`  // it is longer than what was taken
}

// parseYouTube takes the video and playlist ids out of a pasted link. Only these ids go to yt-dlp, never the link.
func parseYouTube(link string) (video, list string, err error) {
	bad := errors.New("paste a YouTube playlist or video link")
	link = strings.TrimSpace(link)
	if !strings.Contains(link, "://") {
		link = "https://" + link
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", "", bad
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch strings.ToLower(u.Hostname()) {
	case "youtu.be":
		video = parts[0]
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com":
		video = u.Query().Get("v")
		if len(parts) == 2 && (parts[0] == "shorts" || parts[0] == "live" || parts[0] == "embed") {
			video = parts[1]
		}
	default:
		return "", "", bad
	}
	list = u.Query().Get("list")
	if !ytVideoID.MatchString(video) {
		video = ""
	}
	if !ytListID.MatchString(list) {
		list = ""
	}
	if video == "" && list == "" {
		return "", "", bad
	}
	return video, list, nil
}

// ytCookies is the owner's YouTube sign-in (cookies.txt), if they connected their account: ytaccount.go.
var ytCookies = "data/youtube-cookies.txt"

// ytCmd is yt-dlp with the owner's account, if connected, and a JavaScript runtime: without one YouTube refuses about
// one download in four (403). yt-dlp writes its cookie file back when it ends and several run at once, so each gets
// its own copy; call the returned func when it has ended.
func ytCmd(ctx context.Context, args ...string) (*exec.Cmd, func()) {
	done := func() {}
	var pre []string
	if node := localBin("node"); fileExists(node) {
		pre = append(pre, "--js-runtimes", "node:"+node)
	}
	if b, err := os.ReadFile(ytCookies); err == nil {
		if f, err := os.CreateTemp("", "yt-*.txt"); err == nil { // mode 600
			f.Write(b)
			f.Close()
			pre = append(pre, "--cookies", f.Name())
			done = func() { os.Remove(f.Name()) }
		}
	}
	return exec.CommandContext(ctx, ytdlp(), append(pre, args...)...), done
}

// ytSound downloads a source's sound to stdout.
func ytSound(ctx context.Context, source string) (*exec.Cmd, func()) {
	return ytCmd(ctx, "-f", "bestaudio/best", "--no-playlist", "--no-warnings", "-q", "-o", "-", "--", source)
}

func ytWatch(id string) string { return "https://www.youtube.com/watch?v=" + id }

func youTubeList(ctx context.Context, link string) (*YouTubeList, error) {
	video, list, err := parseYouTube(link)
	if err != nil {
		return nil, err
	}
	if (list == "WL" || list == "LL" || list == "LM") && !fileExists(ytCookies) {
		return nil, errors.New("that playlist is private to your account: connect your YouTube account first, or use a public or unlisted one")
	}
	target, limit := ytWatch(video), 1
	if list != "" {
		target, limit = "https://www.youtube.com/playlist?list="+list, ytMax
		if strings.HasPrefix(list, "RD") && !strings.HasPrefix(list, "RDCLAK") {
			limit = ytMaxMix
			if video != "" { // a Mix only opens from its video
				target = ytWatch(video) + "&list=" + list
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd, done := ytCmd(ctx, "--flat-playlist", "--no-warnings", "-J", "--playlist-end", strconv.Itoa(limit+1), target)
	defer done()
	var stderr limitedBuf
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("YouTube took too long to answer, try again")
		}
		return nil, fmt.Errorf("YouTube: %s", first(short(strings.TrimPrefix(stderr.String(), "ERROR: ")), err.Error()))
	}
	return readYouTube(b, limit)
}

// youTubeSearch finds the first n videos for some words (fewer: channels and live videos among them are left out).
func youTubeSearch(ctx context.Context, q string, n int) (*YouTubeList, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd, done := ytCmd(ctx, "--flat-playlist", "--no-warnings", "-J", "--", "ytsearch"+strconv.Itoa(n)+":"+q)
	defer done()
	b, err := cmd.Output()
	if err != nil {
		return nil, errors.New("YouTube search did not work, try again")
	}
	l, err := readYouTube(b, n)
	if err != nil {
		return nil, errors.New("nothing found on YouTube")
	}
	for i := range l.Songs {
		l.Songs[i].Album = "" // it would be the search words
	}
	return l, nil
}

var ytHTTP = &http.Client{Timeout: 5 * time.Second}

// youTubeSuggest completes what is being typed, like YouTube's own search box.
func youTubeSuggest(ctx context.Context, q string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "https://suggestqueries.google.com/complete/search?client=firefox&ds=yt&oe=utf8&q="+url.QueryEscape(q), nil)
	if err != nil {
		return nil, err
	}
	res, err := ytHTTP.Do(req)
	if err != nil {
		return nil, errors.New("YouTube does not answer")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("YouTube suggestions: %s", res.Status)
	}
	return readSuggest(io.LimitReader(res.Body, 1<<20))
}

// readSuggest takes the words out of ["typed", ["one", "two"], …].
func readSuggest(r io.Reader) ([]string, error) {
	var parts []json.RawMessage
	words := []string{}
	if err := json.NewDecoder(r).Decode(&parts); err != nil || len(parts) < 2 || json.Unmarshal(parts[1], &words) != nil {
		return nil, errors.New("YouTube's suggestions can't be read")
	}
	return words[:min(len(words), 10)], nil
}

// ytQuery is what was typed: one line, not too long.
func ytQuery(r *http.Request) string {
	q := []rune(strings.Join(strings.Fields(r.URL.Query().Get("q")), " "))
	return string(q[:min(len(q), 150)])
}

func (a *App) YouTubeSearch(w http.ResponseWriter, r *http.Request) {
	q := ytQuery(r)
	if q == "" {
		http.Error(w, "type something to search for", 400)
		return
	}
	l, err := youTubeSearch(r.Context(), q, 15)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, l)
}

func (a *App) YouTubeSuggest(w http.ResponseWriter, r *http.Request) {
	words := []string{}
	if q := ytQuery(r); q != "" {
		var err error
		if words, err = youTubeSuggest(r.Context(), q); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	writeJSON(w, map[string]any{"words": words})
}

type ytEntry struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Channel  string    `json:"channel"`
	Uploader string    `json:"uploader"`
	Duration float64   `json:"duration"`
	Live     string    `json:"live_status"`
	Count    int       `json:"playlist_count"`
	Type     string    `json:"_type"`
	Entries  []ytEntry `json:"entries"`
}

// readYouTube turns yt-dlp's JSON into songs, without the videos that can't play (private, deleted, live).
func readYouTube(b []byte, limit int) (*YouTubeList, error) {
	var r ytEntry
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("yt-dlp: %w", err)
	}
	out := &YouTubeList{Title: r.Title, Songs: []Found{}, Total: r.Count}
	entries, album := r.Entries, r.Title
	if r.Type != "playlist" {
		entries, album = []ytEntry{r}, ""
	}
	if len(entries) > limit {
		entries, out.More = entries[:limit], true
	}
	for _, e := range entries {
		if !ytVideoID.MatchString(e.ID) || e.Title == "" || e.Title == "[Private video]" || e.Title == "[Deleted video]" || e.Live == "is_live" || e.Live == "is_upcoming" {
			continue
		}
		out.Songs = append(out.Songs, Found{
			ID: "yt:" + e.ID, Title: e.Title, Artist: strings.TrimSuffix(first(e.Channel, e.Uploader), " - Topic"), Album: album,
			Duration: e.Duration, Art: "https://i.ytimg.com/vi/" + e.ID + "/mqdefault.jpg", Source: ytWatch(e.ID),
		})
	}
	if len(out.Songs) == 0 {
		return nil, errors.New("no playable songs in that link")
	}
	return out, nil
}

// YouTubeStream sends one video's sound to a browser ("This device") as MP3, which every browser plays. ?t= starts later.
func (a *App) YouTubeStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !ytVideoID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	fetch, done := ytSound(r.Context(), ytWatch(id))
	defer done()
	var fetchErr limitedBuf
	fetch.Stderr = &fetchErr
	args := []string{"-v", "error"}
	if ss, _ := strconv.ParseFloat(r.URL.Query().Get("t"), 64); ss > 0 {
		args = append(args, "-ss", strconv.FormatFloat(ss, 'f', 2, 64))
	}
	args = append(args, "-i", "pipe:0", "-map", "0:a:0", "-c:a", "libmp3lame", "-b:a", "320k", "-f", "mp3", "-")
	enc := exec.CommandContext(r.Context(), "ffmpeg", args...)
	pipe, err := fetch.StdoutPipe()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	enc.Stdin = pipe
	out, err := enc.StdoutPipe()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if err := fetch.Start(); err != nil {
		http.Error(w, "yt-dlp: "+err.Error(), 500)
		return
	}
	defer func() {
		fetch.Process.Kill()
		fetch.Wait()
	}()
	if err := enc.Start(); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer enc.Wait()
	br := bufio.NewReader(out)
	if _, err := br.Peek(1); err != nil { // nothing came: say so, and the page skips the song
		http.Error(w, "YouTube: "+first(short(fetchErr.String()), "no sound"), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	br.WriteTo(w)
}
