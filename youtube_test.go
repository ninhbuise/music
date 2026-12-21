package main

import (
	"slices"
	"testing"
)

func TestParseYouTube(t *testing.T) {
	const v, l = "dQw4w9WgXcQ", "PLFgquLnL59alCl_2TQvOiD5Vgm1hCaGSI"
	for link, want := range map[string][2]string{
		"https://www.youtube.com/playlist?list=" + l:               {"", l},
		"https://www.youtube.com/watch?v=" + v + "&list=" + l:      {v, l},
		"music.youtube.com/playlist?list=" + l + "&si=x":           {"", l},
		"https://youtu.be/" + v + "?si=abc":                        {v, ""},
		" https://m.youtube.com/shorts/" + v:                       {v, ""},
		"https://example.com/playlist?list=" + l:                   {},
		"https://youtube.com.example.com/watch?v=" + v:             {},
		"file:///etc/passwd":                                       {},
		"https://www.youtube.com/playlist?list=--exec%20touch%20x": {},
		"https://www.youtube.com/playlist?list=WL":                 {"", "WL"},
		"": {},
	} {
		video, list, err := parseYouTube(link)
		if [2]string{video, list} != want || (err != nil) != (want == [2]string{}) {
			t.Errorf("%q: got %q %q %v, want %q", link, video, list, err, want)
		}
	}
}

func TestReadYouTube(t *testing.T) {
	js := `{"_type":"playlist","title":"Mine","playlist_count":5,"entries":[
		{"id":"aaaaaaaaaaa","title":"One","channel":"Singer - Topic","duration":61},
		{"id":"bbbbbbbbbbb","title":"[Private video]"},
		{"id":"ccccccccccc","title":"Radio","live_status":"is_live"},
		{"id":"ddddddddddd","title":"Two","uploader":"Band","duration":null},
		{"id":"eeeeeeeeeee","title":"Past the limit"}]}`
	l, err := readYouTube([]byte(js), 4)
	if err != nil || len(l.Songs) != 2 || !l.More || l.Total != 5 {
		t.Fatalf("got %+v %v", l, err)
	}
	if s := l.Songs[0]; s.ID != "yt:aaaaaaaaaaa" || s.Artist != "Singer" || s.Album != "Mine" || s.Duration != 61 {
		t.Errorf("song: %+v", s)
	}
}

// ids and streams together keep the order of ids (moving a mixed queue from the browser to the speaker)
func TestMixedQueueOrder(t *testing.T) {
	lib := &Library{tracks: map[string]*Track{"file1": {ID: "file1"}, "file2": {ID: "file2"}}}
	s := NewSpeaker(lib, "null", t.TempDir())
	s.queue, s.state = []string{"file1"}, "paused"
	yt := Stream{ID: "yt:aaaaaaaaaaa", Source: "x"}
	st, err := s.Do(Command{Action: "add", IDs: []string{yt.ID, "file2"}, Streams: []Stream{yt, {ID: "yt:bbbbbbbbbbb", Source: "y"}}})
	if want := []string{"file1", yt.ID, "file2", "yt:bbbbbbbbbbb"}; err != nil || !slices.Equal(st.Queue, want) {
		t.Errorf("got %v %v, want %v", st.Queue, err, want)
	}
}

func TestYouTubeOnly(t *testing.T) {
	in := "# Netscape HTTP Cookie File\n.google.com\tTRUE\t/\tTRUE\t1\tSID\tgoogle-secret\n#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t1\tLOGIN_INFO\ta\r\n.notyoutube.com\tTRUE\t/\tTRUE\t1\tX\tother\n.youtube.com\tTRUE\t/\tTRUE\t1\tPREF\tb\n"
	b, err := youTubeOnly([]byte(in))
	if want := "# Netscape HTTP Cookie File\n#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t1\tLOGIN_INFO\ta\n.youtube.com\tTRUE\t/\tTRUE\t1\tPREF\tb\n"; err != nil || string(b) != want {
		t.Errorf("got %q %v", b, err)
	}
	for _, bad := range []string{"", "hello", ".youtube.com\tTRUE\t/\tTRUE\t1\tPREF\tb\n"} {
		if _, err := youTubeOnly([]byte(bad)); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestDescribeAndEnded(t *testing.T) {
	s := NewSpeaker(&Library{tracks: map[string]*Track{}}, "null", t.TempDir())
	s.queue, s.state, s.once = []string{"yt:a"}, "paused", true // like a cast
	s.ext["yt:a"] = &Track{ID: "yt:a", Title: "?", Source: "x"}
	was := s.State().Rev
	st, err := s.Do(Command{Action: "describe", Streams: []Stream{{ID: "yt:a", Title: "Song", Duration: 9}, {ID: "yt:nope", Title: "No"}}})
	if err != nil || st.Track.Title != "Song" || st.Track.Duration != 9 || len(st.Queue) != 1 || st.State != "paused" || st.Rev == was {
		t.Errorf("describe: %+v %v", st, err)
	}
	if st, _ = s.Do(Command{Action: "next"}); st.State != "stopped" || !st.Ended {
		t.Errorf("next past the end: %+v", st)
	}
	if st, _ = s.Do(Command{Action: "stop"}); st.Ended {
		t.Error("stop is not an end")
	}
}
