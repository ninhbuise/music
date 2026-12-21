package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Speaker plays the queue on the server's own sound card (the 3.5 mm jack to the Stanmore).
// ffmpeg decodes the original file to 32-bit PCM at its own sample rate, Go applies the volume
// (untouched at 100%), and aplay writes it to ALSA.
type Speaker struct {
	lib    *Library
	device string
	file   string // saved state

	mu      sync.Mutex
	queue   []string          // track ids
	ext     map[string]*Track // queued songs that are not library files (Track.Source set)
	index   int
	state   string // "playing", "paused", "stopped"
	pos     float64
	volume  int
	repeat  string // "off", "all", "one"
	shuffle bool
	errMsg  string
	ended   bool            // the queue played to its end (or was skipped past it), not stopped by someone
	skipped int             // streams in a row that would not play
	once    bool            // stop at the end of the queue: a cast from a phone brings its own next song
	played  map[string]bool // since the queue was set: shuffle plays each song once
	similar *similarJob     // what follows the queue: similar.go
	find    func(context.Context, []Seed, []string) ([]Found, error)

	gen     int           // bumped to stop the running playback
	done    chan struct{} // closed when the running playback goroutine ends
	started time.Time     // when playback (re)started, for the position
	startAt float64       // position at that moment
	frames  int64
	rate    int
}

type SpeakerState struct {
	State   string   `json:"state"`
	Queue   []string `json:"queue"`
	Rev     string   `json:"rev"` // changes with the queue: GET ?have=<rev> leaves out queue and ext
	Index   int      `json:"index"`
	Pos     float64  `json:"pos"`
	Volume  int      `json:"volume"`
	Repeat  string   `json:"repeat"`
	Shuffle bool     `json:"shuffle"`
	Error   string   `json:"error,omitempty"`
	Ended   bool     `json:"ended,omitempty"`   // stopped because the queue ran out
	Once    bool     `json:"once,omitempty"`    // no similar songs after this queue
	Finding bool     `json:"finding,omitempty"` // the queue ran out, similar songs are on their way
	Track   *Track   `json:"track,omitempty"`
	// Ext describes the queued ids that are streams, not library files.
	Ext map[string]*Track `json:"ext,omitempty"`
}

// Stream is a song from outside the library (Spotify / YouTube), played through yt-dlp.
type Stream struct {
	ID       string  `json:"id"` // e.g. "sp:<spotify id>"; must not clash with library ids
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Duration float64 `json:"duration"`
	Source   string  `json:"source"` // what yt-dlp gets: a URL or "ytsearch1:…"
	Art      string  `json:"art"`    // cover picture URL, if any
	Auto     bool    `json:"auto"`   // a suggestion, not picked by anyone
}

func streamTrack(x Stream) *Track {
	return &Track{ID: x.ID, Title: x.Title, Artist: x.Artist, Album: x.Album, Duration: x.Duration, Codec: "stream", Rate: 48000, Channels: 2, Source: x.Source, Art: x.Art, Auto: x.Auto}
}

func NewSpeaker(lib *Library, device, dataDir string) *Speaker {
	s := &Speaker{lib: lib, device: device, file: filepath.Join(dataDir, "speaker.json"), state: "stopped", volume: 60, repeat: "off", played: map[string]bool{}, find: findSimilar}
	if b, err := os.ReadFile(s.file); err == nil {
		var st SpeakerState
		if json.Unmarshal(b, &st) == nil {
			s.queue, s.index, s.pos, s.volume, s.repeat, s.shuffle = st.Queue, st.Index, st.Pos, st.Volume, st.Repeat, st.Shuffle
			s.ext, s.once = st.Ext, st.Once
			if s.repeat == "" {
				s.repeat = "off"
			}
			if s.pos > 0 && s.index < len(s.queue) {
				s.state = "paused" // never start making noise by itself after a restart
			}
		}
	}
	if s.ext == nil {
		s.ext = map[string]*Track{}
	}
	return s
}

// get finds a queued id: a stream, else a library track.
func (s *Speaker) get(id string) *Track {
	if t := s.ext[id]; t != nil {
		return t
	}
	return s.lib.Get(id)
}

func (s *Speaker) State() SpeakerState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stateLocked()
}

func (s *Speaker) stateLocked() SpeakerState {
	st := SpeakerState{State: s.state, Queue: append([]string{}, s.queue...), Index: s.index, Pos: s.curPos(), Volume: s.volume, Repeat: s.repeat, Shuffle: s.shuffle, Error: s.errMsg, Ended: s.ended, Once: s.once, Finding: s.similar != nil && s.similar.wait}
	if s.index >= 0 && s.index < len(s.queue) {
		st.Track = s.get(s.queue[s.index])
	}
	h := fnv.New64a()
	for _, id := range s.queue {
		io.WriteString(h, id+"\n")
		if t := s.ext[id]; t != nil {
			io.WriteString(h, t.Title+"\n") // "describe" may name it later
		}
	}
	st.Rev = strconv.FormatUint(h.Sum64(), 36)
	for _, id := range s.queue {
		if t := s.ext[id]; t != nil {
			if st.Ext == nil {
				st.Ext = map[string]*Track{}
			}
			st.Ext[id] = t
		}
	}
	return st
}

func (s *Speaker) curPos() float64 {
	if s.state != "playing" || s.rate == 0 {
		return s.pos
	}
	// frames handed to ALSA, minus what is still sitting in its buffer (about 0.25 s)
	p := s.startAt + float64(s.frames)/float64(s.rate) - 0.25
	if p < s.startAt {
		p = s.startAt
	}
	return p
}

func (s *Speaker) persist() {
	keep := map[string]bool{}
	for _, id := range s.queue {
		keep[id] = true
	}
	for id := range s.ext {
		if !keep[id] {
			delete(s.ext, id)
		}
	}
	st := s.stateLocked()
	st.Track = nil
	b, _ := json.Marshal(st)
	os.WriteFile(s.file, b, 0o644)
}

// stopLocked ends the running playback and waits for it. Must hold mu; it is released while waiting.
func (s *Speaker) stopLocked() {
	if s.state == "playing" {
		s.pos = s.curPos()
	}
	s.gen++
	if d := s.done; d != nil {
		s.done = nil
		s.mu.Unlock()
		<-d
		s.mu.Lock()
	}
}

func (s *Speaker) startLocked() {
	if s.index < 0 || s.index >= len(s.queue) {
		s.state = "stopped"
		s.pos = 0
		return
	}
	t := s.get(s.queue[s.index])
	if t == nil {
		s.errMsg = "track is gone from the library"
		s.state = "stopped"
		return
	}
	s.errMsg, s.ended = "", false
	s.state = "playing"
	s.played[t.ID] = true
	s.gen++
	gen := s.gen
	done := make(chan struct{})
	s.done = done
	s.startAt, s.frames, s.started = s.pos, 0, time.Now()
	s.rate = t.Rate
	if s.rate == 0 {
		s.rate = 44100
	}
	go s.run(gen, t, s.pos, done)
}

// run plays one track; when it ends by itself it moves to the next.
func (s *Speaker) run(gen int, t *Track, from float64, done chan struct{}) {
	defer close(done)
	err := s.play(gen, t, from)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return // stopped / replaced on purpose
	}
	s.done = nil
	if err != nil {
		log.Printf("speaker: %s%s: %v", t.Path, t.Source, err)
		// a video that is blocked or gone must not end a whole playlist; three in a row means YouTube itself fails
		if errors.Is(err, errStream) && s.skipped < 2 {
			if len(s.queue) > 1 && s.advanceLocked(true) {
				s.skipped++
				s.pos = 0
				s.startLocked()
				s.prepareLocked()
				s.persist()
				return
			}
			if s.lastLocked() {
				s.skipped++
				s.endLocked()
				s.persist()
				return
			}
		}
		s.skipped = 0
		s.errMsg = err.Error()
		s.state = "stopped"
		s.persist()
		return
	}
	s.pos, s.skipped = 0, 0
	if !s.advanceLocked(false) {
		s.endLocked()
		s.persist()
		return
	}
	s.startLocked()
	s.prepareLocked()
	s.persist()
}

// advanceLocked moves to the next track. user = pressed "next" (repeat-one is ignored then).
func (s *Speaker) advanceLocked(user bool) bool {
	if len(s.queue) == 0 {
		return false
	}
	if s.repeat == "one" && !user {
		return true
	}
	if s.shuffle && len(s.queue) > 1 {
		next := s.unplayedLocked()
		if len(next) == 0 && s.repeat != "off" { // another round
			clear(s.played)
			next = s.unplayedLocked()
		}
		if len(next) == 0 {
			return false
		}
		s.index = next[rand.IntN(len(next))]
		return true
	}
	if s.index+1 < len(s.queue) {
		s.index++
		return true
	}
	if s.repeat == "all" {
		s.index = 0
		return true
	}
	return false
}

func (s *Speaker) play(gen int, t *Track, from float64) error {
	ch := t.Channels
	if ch < 1 || ch > 2 {
		ch = 2
	}
	rate := t.Rate
	if rate == 0 {
		rate = 44100
	}
	if rate > 192000 { // DSD and friends: the sound card tops out at 192 kHz
		rate = 192000
	}
	input := s.lib.Abs(t)
	args := []string{"-v", "error"}
	// a stream: yt-dlp downloads it into ffmpeg's stdin (YouTube refuses ffmpeg fetching it directly)
	var fetch *exec.Cmd
	var fetchErr limitedBuf
	if t.Source != "" {
		input = "pipe:0"
		var done func()
		fetch, done = ytSound(context.Background(), t.Source)
		defer done()
		fetch.Stderr = &fetchErr
	} else {
		args = append(args, "-nostdin")
	}
	if from > 0.05 {
		args = append(args, "-ss", strconv.FormatFloat(from, 'f', 3, 64))
	}
	args = append(args, "-i", input, "-map", "0:a:0", "-ac", strconv.Itoa(ch), "-ar", strconv.Itoa(rate), "-f", "s32le", "-acodec", "pcm_s32le", "-")
	dec := exec.Command("ffmpeg", args...)
	out, err := dec.StdoutPipe()
	if err != nil {
		return err
	}
	if fetch != nil {
		pipe, err := fetch.StdoutPipe()
		if err != nil {
			return err
		}
		dec.Stdin = pipe
		if err := fetch.Start(); err != nil {
			return fmt.Errorf("yt-dlp: %w", err)
		}
		defer func() {
			fetch.Process.Kill()
			fetch.Wait()
		}()
	}
	var decErr limitedBuf
	dec.Stderr = &decErr
	sink := exec.Command("aplay", "-q", "-D", s.device, "-t", "raw", "-f", "S32_LE", "-r", strconv.Itoa(rate), "-c", strconv.Itoa(ch), "-B", "250000")
	in, err := sink.StdinPipe()
	if err != nil {
		return err
	}
	var sinkErr limitedBuf
	sink.Stderr = &sinkErr
	if err := dec.Start(); err != nil {
		return err
	}
	if err := sink.Start(); err != nil {
		dec.Process.Kill()
		dec.Wait()
		return fmt.Errorf("aplay: %w", err)
	}
	kill := func() {
		dec.Process.Kill()
		sink.Process.Kill()
	}
	frameBytes := 4 * ch
	buf := make([]byte, frameBytes*2048)
	var werr error
	for {
		s.mu.Lock()
		stale := s.gen != gen
		vol := s.volume
		s.mu.Unlock()
		if stale {
			kill()
			break
		}
		n, rerr := io.ReadFull(out, buf)
		n -= n % frameBytes
		if n > 0 {
			if vol < 100 {
				gain := gainOf(vol)
				for i := 0; i < n; i += 4 {
					v := int32(binary.LittleEndian.Uint32(buf[i:]))
					binary.LittleEndian.PutUint32(buf[i:], uint32(int32(float64(v)*gain)))
				}
			}
			if _, err := in.Write(buf[:n]); err != nil {
				werr = fmt.Errorf("aplay: %v %s", err, sinkErr.String())
				kill()
				break
			}
			s.mu.Lock()
			if s.gen == gen {
				s.frames += int64(n / frameBytes)
			}
			s.mu.Unlock()
		}
		if rerr != nil {
			break
		}
	}
	in.Close()
	derr := dec.Wait()
	sink.Wait()
	s.mu.Lock()
	stale := s.gen != gen
	s.mu.Unlock()
	if stale {
		return nil
	}
	if werr != nil {
		return werr
	}
	if derr != nil {
		if fetch != nil {
			return fmt.Errorf("%w: %s", errStream, short(first(fetchErr.String(), decErr.String(), derr.Error())))
		}
		return fmt.Errorf("ffmpeg: %v %s", derr, short(decErr.String()))
	}
	return nil
}

// errStream: a stream gave no sound (blocked, removed, YouTube down), so the queue may go on without it.
var errStream = errors.New("yt-dlp")

// short keeps an error readable (no 1 KB signed URLs in the UI).
func short(msg string) string {
	msg = strings.TrimSpace(msg)
	if i := strings.IndexByte(msg, '\n'); i > 0 {
		msg = msg[:i]
	}
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	return msg
}

func ytdlp() string { return localBin("yt-dlp") }

// localBin finds a program on PATH or in ~/.local/bin (not on a systemd unit's PATH).
func localBin(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	if h, err := os.UserHomeDir(); err == nil {
		if p := filepath.Join(h, ".local/bin", name); fileExists(p) {
			return p
		}
	}
	return name
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// gainOf maps 0-100 to a gain on a loudness-like curve (−50 dB .. 0 dB).
func gainOf(vol int) float64 {
	if vol <= 0 {
		return 0
	}
	return math.Pow(10, (float64(vol)-100)/2/20)
}

type limitedBuf struct {
	mu sync.Mutex
	b  []byte
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.b) < 2048 {
		l.b = append(l.b, p...)
	}
	return len(p), nil
}
func (l *limitedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return string(l.b) }

// Command is one control request (from the page or the bot).
type Command struct {
	Action  string   `json:"action"`
	IDs     []string `json:"ids"`     // play / add
	Streams []Stream `json:"streams"` // play / add: songs from outside the library: where ids names them, else after ids
	Start   int      `json:"start"`   // play: which of ids to start with
	Pos     float64  `json:"pos"`     // seek; play: where to start in the song
	Volume  *int     `json:"volume"`  // volume
	Delta   int      `json:"delta"`   // volume: relative
	Index   int      `json:"index"`   // jump / remove
	Mode    string   `json:"mode"`    // repeat
	On      *bool    `json:"on"`      // shuffle
	Once    bool     `json:"once"`    // play: nothing follows when the queue ends
}

func (s *Speaker) Do(c Command) (SpeakerState, error) {
	s.mu.Lock()
	defer func() { s.prepareLocked(); s.persist(); s.mu.Unlock() }()
	if c.Action == "describe" { // a playing stream's title or length, known only after it started
		for _, x := range c.Streams {
			if t := s.ext[x.ID]; t != nil {
				d := *t // others may be reading the old one
				d.Title, d.Artist, d.Duration = first(x.Title, d.Title), first(x.Artist, d.Artist), x.Duration
				s.ext[x.ID] = &d
			}
		}
		return s.stateLocked(), nil
	}
	named := slices.Clone(c.IDs)
	for _, x := range c.Streams {
		if x.ID == "" || x.Source == "" || s.lib.Get(x.ID) != nil {
			continue
		}
		s.ext[x.ID] = streamTrack(x)
		if !slices.Contains(named, x.ID) {
			c.IDs = append(c.IDs, x.ID)
		}
	}
	valid := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			if s.get(id) != nil {
				out = append(out, id)
			}
		}
		return out
	}
	switch c.Action {
	case "volume", "repeat", "shuffle", "remove", "next":
	default: // someone does something else than wait for similar songs
		if s.similar != nil {
			s.similar.wait = false
		}
	}
	switch c.Action {
	case "play": // replace the queue and start
		ids := valid(c.IDs)
		if len(ids) == 0 {
			return s.stateLocked(), fmt.Errorf("nothing to play")
		}
		s.stopLocked()
		s.dropSimilarLocked()
		clear(s.played)
		s.once = c.Once
		s.queue, s.index, s.pos = ids, 0, math.Max(0, c.Pos)
		if c.Start > 0 && c.Start < len(ids) {
			s.index = c.Start
		}
		s.startLocked()
	case "add", "next-up": // append, or insert right after the current track
		ids := valid(c.IDs)
		if len(ids) == 0 {
			return s.stateLocked(), fmt.Errorf("nothing to add")
		}
		at := len(s.queue)
		for at > s.index+1 && s.autoLocked(s.queue[at-1]) { // before the suggestions that are still to come
			at--
		}
		if c.Action == "next-up" && s.index < len(s.queue) {
			at = s.index + 1
		}
		s.queue = append(s.queue[:at:at], append(ids, s.queue[at:]...)...)
		if s.state == "stopped" {
			s.index, s.pos = at, 0
			s.startLocked()
		}
	case "pause":
		if s.state == "playing" {
			s.stopLocked()
			s.state = "paused"
		}
	case "resume":
		if s.state != "playing" {
			s.startLocked()
		}
	case "toggle":
		if s.state == "playing" {
			s.stopLocked()
			s.state = "paused"
		} else {
			s.startLocked()
		}
	case "stop":
		s.stopLocked()
		s.state, s.pos, s.ended = "stopped", 0, false
	case "next":
		s.stopLocked()
		s.pos = 0
		if s.advanceLocked(true) {
			s.startLocked()
		} else {
			s.endLocked()
		}
	case "prev":
		p := s.curPos()
		s.stopLocked()
		if p < 3 && s.index > 0 {
			s.index--
		}
		s.pos = 0
		s.startLocked()
	case "seek":
		was := s.state
		s.stopLocked()
		s.pos = math.Max(0, c.Pos)
		if was == "playing" {
			s.startLocked()
		} else if s.state == "stopped" {
			s.state = "paused"
		}
	case "jump":
		if c.Index < 0 || c.Index >= len(s.queue) {
			return s.stateLocked(), fmt.Errorf("no such position")
		}
		s.stopLocked()
		if len(s.unplayedLocked()) == 0 { // back into a queue that was played to its end
			clear(s.played)
		}
		s.index, s.pos = c.Index, 0
		s.startLocked()
	case "remove":
		if c.Index < 0 || c.Index >= len(s.queue) {
			return s.stateLocked(), fmt.Errorf("no such position")
		}
		if c.Index == s.index {
			was := s.state
			s.stopLocked()
			s.queue = append(s.queue[:c.Index], s.queue[c.Index+1:]...)
			s.pos = 0
			if s.index < len(s.queue) && was == "playing" {
				s.startLocked()
			} else if s.index >= len(s.queue) {
				s.state = "stopped"
				s.index = max(0, len(s.queue)-1)
			}
		} else {
			s.queue = append(s.queue[:c.Index], s.queue[c.Index+1:]...)
			if c.Index < s.index {
				s.index--
			}
		}
	case "clear":
		s.stopLocked()
		s.dropSimilarLocked()
		clear(s.played)
		s.queue, s.index, s.pos, s.state, s.ended = nil, 0, 0, "stopped", false
	case "volume":
		v := s.volume + c.Delta
		if c.Volume != nil {
			v = *c.Volume
		}
		s.volume = min(100, max(0, v))
	case "repeat":
		switch c.Mode {
		case "off", "all", "one":
			s.repeat = c.Mode
		default:
			s.repeat = map[string]string{"off": "all", "all": "one", "one": "off"}[s.repeat]
		}
	case "shuffle":
		if c.On != nil {
			s.shuffle = *c.On
		} else {
			s.shuffle = !s.shuffle
		}
	default:
		return s.stateLocked(), fmt.Errorf("unknown action %q", c.Action)
	}
	return s.stateLocked(), nil
}

// Forget drops a deleted track from the queue.
func (s *Speaker) Forget(id string) {
	s.mu.Lock()
	for i := len(s.queue) - 1; i >= 0; i-- {
		if s.queue[i] != id {
			continue
		}
		s.mu.Unlock()
		s.Do(Command{Action: "remove", Index: i})
		s.mu.Lock()
	}
	s.mu.Unlock()
}

func (s *Speaker) Close() {
	s.mu.Lock()
	was := s.state
	s.stopLocked()
	if was == "playing" {
		s.state = "paused"
	}
	s.persist()
	s.mu.Unlock()
}

// Rename follows a song whose file moved (an edit from the page): its new id takes the old one's place.
func (s *Speaker) Rename(old, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.queue {
		if s.queue[i] == old {
			s.queue[i] = id
		}
	}
	s.persist()
}
