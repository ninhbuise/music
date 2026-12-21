package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
)

// When a queue ends with repeat off, songs like it follow: YouTube's Mixes of a few of its songs, picked at random.
// The speaker does it by itself (speaker.go), "This device" asks for them with POST /api/similar.

const (
	similarSeeds = 3   // songs whose Mix is read, at the same time
	similarSongs = 15  // songs added at a time
	similarKept  = 100 // suggested songs kept in the queue; older ones drop out, so it can play for days
	similarLong  = 900 // seconds: no hour-long compilations, unless the queue has such long songs itself
)

// Seed is a song to find similar ones for.
type Seed struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Duration float64 `json:"duration"`
}

// findSimilar returns random songs from the Mixes of the seeds, without those in have. One Mix that opens is enough.
func findSimilar(ctx context.Context, seeds []Seed, have []string) ([]Found, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if len(seeds) > similarSeeds {
		seeds = seeds[:similarSeeds]
	}
	mixes, errs := make([][]Found, len(seeds)), make([]error, len(seeds))
	var wg sync.WaitGroup
	for i, s := range seeds {
		wg.Go(func() { mixes[i], errs[i] = youTubeMix(ctx, s) })
	}
	wg.Wait()
	if out := pickSimilar(seeds, mixes, have); len(out) > 0 {
		return out, nil
	}
	if err := errors.Join(errs...); err != nil {
		return nil, errors.New("no similar songs: " + short(err.Error()))
	}
	return nil, errors.New("YouTube has no new similar songs")
}

func pickSimilar(seeds []Seed, mixes [][]Found, have []string) []Found {
	long := float64(similarLong)
	for _, s := range seeds {
		long = max(long, s.Duration)
	}
	seen := map[string]bool{}
	for _, id := range have {
		seen[id] = true
	}
	var out []Found
	for _, f := range slices.Concat(mixes...) {
		if !seen[f.ID] && f.Duration <= long {
			seen[f.ID] = true
			f.Album = "Suggested"
			out = append(out, f)
		}
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out[:min(len(out), similarSongs)]
}

// youTubeMix is YouTube's endless playlist for one song. A library or Spotify song is looked up by name first.
func youTubeMix(ctx context.Context, s Seed) ([]Found, error) {
	id, ok := strings.CutPrefix(s.ID, "yt:")
	var own []Found
	if !ok {
		l, err := youTubeSearch(ctx, strings.TrimSpace(s.Artist+" "+s.Title), 5) // the first may be a channel
		if err != nil {
			return nil, err
		}
		id, own = strings.TrimPrefix(l.Songs[0].ID, "yt:"), l.Songs[:1]
	}
	if !ytVideoID.MatchString(id) {
		return nil, errors.New("not a YouTube song")
	}
	l, err := youTubeList(ctx, ytWatch(id)+"&list=RD"+id)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(l.Songs, func(f Found) bool { return len(own) > 0 && f.ID == own[0].ID }), nil // not the same song again
}

// similarJob is one search for similar songs, started while the last song plays so there is no gap after it.
type similarJob struct {
	cancel context.CancelFunc
	done   bool
	songs  []Found
	err    error
	wait   bool // the queue has ended: play them as soon as they are here
}

// lastLocked: nothing follows the current song, and similar songs may.
func (s *Speaker) lastLocked() bool {
	if s.repeat != "off" || s.once || len(s.queue) == 0 {
		return false
	}
	if s.shuffle && len(s.queue) > 1 {
		return len(s.unplayedLocked()) == 0
	}
	return s.index+1 >= len(s.queue)
}

// prepareLocked looks for similar songs once the last song plays.
func (s *Speaker) prepareLocked() {
	if s.similar == nil && s.state == "playing" && s.lastLocked() {
		s.findLocked()
	}
}

func (s *Speaker) dropSimilarLocked() {
	if s.similar != nil {
		s.similar.cancel()
		s.similar = nil
	}
}

func (s *Speaker) findLocked() {
	s.dropSimilarLocked()
	var own, auto []Seed
	for _, id := range s.queue {
		if t := s.get(id); t != nil {
			seed := Seed{ID: id, Title: t.Title, Artist: t.Artist, Duration: t.Duration}
			if t.Auto {
				auto = append(auto, seed)
			} else {
				own = append(own, seed)
			}
		}
	}
	for _, l := range [][]Seed{own, auto} {
		rand.Shuffle(len(l), func(i, j int) { l[i], l[j] = l[j], l[i] })
	}
	// mostly the songs someone picked, so it does not drift away from them; one suggested song brings in new ones
	n := similarSeeds
	if len(auto) > 0 {
		n--
	}
	seeds := append(own[:min(len(own), n)], auto...)
	seeds = seeds[:min(len(seeds), similarSeeds)]
	have := slices.Clone(s.queue)
	ctx, cancel := context.WithCancel(context.Background())
	job := &similarJob{cancel: cancel}
	s.similar = job
	go func() {
		defer cancel()
		songs, err := s.find(ctx, seeds, have)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.similar != job {
			return // the queue was replaced meanwhile
		}
		job.done, job.songs, job.err = true, songs, err
		if job.wait {
			s.endLocked()
			s.persist()
		}
	}()
}

// endLocked: the queue has run out. Similar songs go on from here, unless repeat is on (then it was "next" on repeat-one).
func (s *Speaker) endLocked() {
	s.state, s.pos = "stopped", 0
	if !s.lastLocked() {
		s.ended = true
		return
	}
	if s.similar == nil || s.similar.done && s.similar.err != nil && !s.similar.wait { // it failed while the song played: once more
		s.findLocked()
	}
	job := s.similar
	job.wait = true
	if !job.done {
		return
	}
	s.similar = nil
	at := s.addSimilarLocked(job.songs)
	if at < 0 {
		s.ended = true
		if s.errMsg = "YouTube has no new similar songs"; job.err != nil {
			s.errMsg = job.err.Error()
		}
		return
	}
	s.index = at
	s.startLocked()
}

// addSimilarLocked puts the songs at the end of the queue and returns where they start, or -1.
func (s *Speaker) addSimilarLocked(songs []Found) int {
	var add []string
	for _, f := range songs {
		if !slices.Contains(s.queue, f.ID) && !slices.Contains(add, f.ID) {
			add = append(add, f.ID)
			s.ext[f.ID] = streamTrack(Stream{ID: f.ID, Title: f.Title, Artist: f.Artist, Album: f.Album, Duration: f.Duration, Source: f.Source, Art: f.Art, Auto: true})
		}
	}
	if len(add) == 0 {
		return -1
	}
	auto := 0
	for _, id := range s.queue {
		if s.autoLocked(id) {
			auto++
		}
	}
	s.queue = slices.DeleteFunc(s.queue, func(id string) bool {
		if auto+len(add) > similarKept && s.autoLocked(id) {
			auto--
			return true
		}
		return false
	})
	at := len(s.queue)
	s.queue = append(s.queue, add...)
	return at
}

func (s *Speaker) autoLocked(id string) bool { t := s.ext[id]; return t != nil && t.Auto }

// unplayedLocked: where shuffle can still go.
func (s *Speaker) unplayedLocked() []int {
	var out []int
	for i, id := range s.queue {
		if i != s.index && !s.played[id] {
			out = append(out, i)
		}
	}
	return out
}
