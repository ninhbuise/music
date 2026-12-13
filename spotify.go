package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Spotify finds songs that are not in the library (client-credentials flow: names and covers only;
// the speaker gets their audio from YouTube through yt-dlp). Keys: SPOTIFY_CLIENT_ID / _SECRET,
// from this server's .env or home-lofi's.
type Spotify struct {
	id, secret string
	http       *http.Client

	mu    sync.Mutex
	token string
	exp   time.Time
}

// Found is one Spotify song, ready to become a speaker Stream.
type Found struct {
	ID       string  `json:"id"` // sp:<spotify id>
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Duration float64 `json:"duration"`
	Art      string  `json:"art,omitempty"`
	Source   string  `json:"source"`
}

func (s *Spotify) On() bool { return s != nil && s.id != "" && s.secret != "" }

func (s *Spotify) bearer() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Before(s.exp) {
		return s.token, nil
	}
	req, _ := http.NewRequest("POST", "https://accounts.spotify.com/api/token", strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth(s.id, s.secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := s.http.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("spotify token: %s", res.Status)
	}
	var t struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(res.Body).Decode(&t); err != nil {
		return "", err
	}
	s.token, s.exp = t.AccessToken, time.Now().Add(time.Duration(max(60, t.ExpiresIn-60))*time.Second)
	return s.token, nil
}

func (s *Spotify) Search(q string, limit int) ([]Found, error) {
	out := []Found{}
	if !s.On() || strings.TrimSpace(q) == "" {
		return out, nil
	}
	tok, err := s.bearer()
	if err != nil {
		return out, err
	}
	u := "https://api.spotify.com/v1/search?type=track&limit=" + strconv.Itoa(limit) + "&q=" + url.QueryEscape(q)
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := s.http.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return out, fmt.Errorf("spotify search: %s", res.Status)
	}
	var r struct {
		Tracks struct {
			Items []struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				DurationMs int    `json:"duration_ms"`
				Artists    []struct {
					Name string `json:"name"`
				} `json:"artists"`
				Album struct {
					Name   string `json:"name"`
					Images []struct {
						URL   string `json:"url"`
						Width int    `json:"width"`
					} `json:"images"`
				} `json:"album"`
			} `json:"items"`
		} `json:"tracks"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return out, err
	}
	for _, t := range r.Tracks.Items {
		var names []string
		for _, a := range t.Artists {
			names = append(names, a.Name)
		}
		artist := strings.Join(names, ", ")
		art := ""
		for _, im := range t.Album.Images { // the smallest that is still 300 px or so
			if art == "" || im.Width >= 280 {
				art = im.URL
			}
		}
		query := t.Name + " audio"
		if artist != "" {
			query = artist + " - " + t.Name + " audio"
		}
		out = append(out, Found{ID: "sp:" + t.ID, Title: t.Name, Artist: artist, Album: t.Album.Name, Duration: float64(t.DurationMs) / 1000, Art: art, Source: "ytsearch1:" + query})
	}
	return out, nil
}
