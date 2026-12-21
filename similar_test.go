package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func found(ids ...string) []Found {
	var out []Found
	for _, id := range ids {
		out = append(out, Found{ID: id, Title: id, Source: "x", Duration: 200})
	}
	return out
}

// testSpeaker plays without sound: each song lasts 30 ms, or fails when its source is "broken".
func testSpeaker(t *testing.T, find func([]Seed, []string) ([]Found, error)) *Speaker {
	bin := t.TempDir()
	for name, sh := range map[string]string{
		"yt-dlp": `case "$*" in *broken*) exit 1;; esac; echo sound`,
		"ffmpeg": `read x || exit 1; sleep 0.03; printf 12345678`,
		"aplay":  `cat >/dev/null`,
	} {
		os.WriteFile(bin+"/"+name, []byte("#!/bin/sh\n"+sh+"\n"), 0o755)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	s := NewSpeaker(&Library{tracks: map[string]*Track{}}, "null", t.TempDir())
	s.find = func(ctx context.Context, seeds []Seed, have []string) ([]Found, error) { return find(seeds, have) }
	t.Cleanup(s.Close)
	return s
}

func until(t *testing.T, s *Speaker, what string, ok func(SpeakerState) bool) SpeakerState {
	t.Helper()
	for range 500 {
		if st := s.State(); ok(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s: %+v", what, s.State())
	return SpeakerState{}
}

func streams(ids ...string) (out []Stream) {
	for _, id := range ids {
		out = append(out, Stream{ID: id, Title: id, Source: strings.TrimPrefix(id, "yt:")})
	}
	return out
}

func TestSimilarFollowsTheQueue(t *testing.T) {
	calls := 0
	s := testSpeaker(t, func(seeds []Seed, have []string) ([]Found, error) {
		calls++
		if calls > 1 {
			for _, x := range seeds[:2] {
				if x.ID != "yt:a" && x.ID != "yt:b" {
					t.Errorf("round %d: seeds %v, want the picked songs first", calls, seeds)
				}
			}
			return nil, errors.New("enough")
		}
		return found("yt:b", "yt:c", "yt:d"), nil
	})
	s.Do(Command{Action: "play", Streams: streams("yt:a", "yt:b")})
	st := until(t, s, "end", func(st SpeakerState) bool { return st.Ended })
	if want := []string{"yt:a", "yt:b", "yt:c", "yt:d"}; !slices.Equal(st.Queue, want) || st.Index != 3 || !st.Ext["yt:c"].Auto || st.Ext["yt:a"].Auto {
		t.Errorf("got %v at %d", st.Queue, st.Index)
	}
	if st.Error != "enough" || st.Finding || calls != 3 { // ahead of time, then once more at the end
		t.Errorf("%q %v %d calls", st.Error, st.Finding, calls)
	}
}

func TestNoSimilar(t *testing.T) {
	s := testSpeaker(t, func([]Seed, []string) ([]Found, error) { t.Error("asked for similar songs"); return nil, nil })
	s.Do(Command{Action: "play", Streams: streams("yt:a"), Once: true}) // a cast
	until(t, s, "end", func(st SpeakerState) bool { return st.Ended && st.State == "stopped" })
	s.Do(Command{Action: "repeat", Mode: "all"})
	s.Do(Command{Action: "play", Streams: streams("yt:a", "yt:b")})
	until(t, s, "second song", func(st SpeakerState) bool { return st.Index == 1 })
	until(t, s, "first song again", func(st SpeakerState) bool { return st.Index == 0 && st.State == "playing" })
}

// songs that arrive after the end start by themselves, but not when someone stopped or cleared meanwhile
func TestSimilarLate(t *testing.T) {
	for _, action := range []string{"", "stop", "clear", "pause"} {
		gate := make(chan bool)
		s := testSpeaker(t, func([]Seed, []string) ([]Found, error) { <-gate; return found("yt:z"), nil })
		s.Do(Command{Action: "play", Streams: streams("yt:a")})
		until(t, s, "wait", func(st SpeakerState) bool { return st.Finding && st.State == "stopped" && !st.Ended })
		if action != "" {
			s.Do(Command{Action: action})
		}
		close(gate)
		if action == "" {
			until(t, s, "similar song", func(st SpeakerState) bool { return st.Track != nil && st.Track.ID == "yt:z" })
			s.Do(Command{Action: "stop"})
			continue
		}
		time.Sleep(60 * time.Millisecond)
		if st := s.State(); st.State != "stopped" || st.Finding || slices.Contains(st.Queue, "yt:z") {
			t.Errorf("%s: %+v", action, st)
		}
	}
}

func TestShuffleOnceEach(t *testing.T) {
	var ids []string
	for i := range 8 {
		ids = append(ids, fmt.Sprint("yt:", i))
	}
	s := testSpeaker(t, func([]Seed, []string) ([]Found, error) { return nil, errors.New("none") })
	s.queue, s.shuffle, s.index = ids, true, 3
	s.played[ids[3]] = true
	seen := map[int]bool{3: true}
	for range 7 {
		if !s.advanceLocked(false) || seen[s.index] {
			t.Fatalf("at %d after %v", s.index, seen)
		}
		seen[s.index] = true
		s.played[ids[s.index]] = true
	}
	if s.advanceLocked(false) || !s.lastLocked() {
		t.Error("every song has played: want the end")
	}
	if s.repeat = "all"; !s.advanceLocked(false) {
		t.Error("repeat: want another round")
	}
}

func TestBrokenLastSong(t *testing.T) {
	n := 0
	s := testSpeaker(t, func([]Seed, []string) ([]Found, error) {
		if n++; n > 1 {
			return nil, errors.New("enough")
		}
		return found("yt:c"), nil
	})
	s.Do(Command{Action: "play", Streams: streams("yt:a", "yt:broken")})
	st := until(t, s, "end", func(st SpeakerState) bool { return st.Ended })
	if st.Track.ID != "yt:c" {
		t.Errorf("ended on %v", st.Track)
	}
}

func TestAddBeforeSuggestions(t *testing.T) {
	s := testSpeaker(t, nil)
	s.queue, s.state = []string{"yt:a"}, "paused"
	s.ext["yt:a"] = streamTrack(Stream{ID: "yt:a", Source: "x"})
	s.addSimilarLocked(found("yt:s1", "yt:s2"))
	st, _ := s.Do(Command{Action: "add", Streams: streams("yt:b")})
	if want := []string{"yt:a", "yt:b", "yt:s1", "yt:s2"}; !slices.Equal(st.Queue, want) {
		t.Errorf("got %v", st.Queue)
	}
	for i := range 20 { // days of music: the queue stays short, and the picked songs stay
		var ids []string
		for k := range similarSongs {
			ids = append(ids, fmt.Sprintf("yt:%d-%d", i, k))
		}
		if at := s.addSimilarLocked(found(ids...)); s.queue[at] != ids[0] {
			t.Fatalf("starts at %d", at)
		}
	}
	if len(s.queue) != similarKept+2 || s.queue[0] != "yt:a" || s.queue[1] != "yt:b" {
		t.Errorf("%d songs, first %v", len(s.queue), s.queue[:3])
	}
}

func TestPickSimilar(t *testing.T) {
	a, long := found("yt:a", "yt:b", "yt:c"), found("yt:long")
	long[0].Duration = 7200
	got := pickSimilar([]Seed{{ID: "yt:a", Duration: 100}}, [][]Found{a, found("yt:c", "yt:d"), long, nil}, []string{"yt:a"})
	var ids []string
	for _, f := range got {
		ids = append(ids, f.ID)
	}
	slices.Sort(ids)
	if want := []string{"yt:b", "yt:c", "yt:d"}; !slices.Equal(ids, want) {
		t.Errorf("got %v", ids)
	}
	if got := pickSimilar([]Seed{{ID: "yt:x", Duration: 9000}}, [][]Found{long}, nil); len(got) != 1 {
		t.Error("a queue of long songs may get long ones")
	}
}

func TestReadSuggest(t *testing.T) {
	w, err := readSuggest(strings.NewReader(`["hà",["hà anh tuấn","hà nhi"],[],{"x":1}]`))
	if err != nil || !slices.Equal(w, []string{"hà anh tuấn", "hà nhi"}) {
		t.Errorf("%v %v", w, err)
	}
	for _, bad := range []string{"", "<html>", `["x"]`, `["x",5]`} {
		if _, err := readSuggest(strings.NewReader(bad)); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
