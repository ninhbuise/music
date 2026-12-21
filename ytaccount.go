package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// The owner's YouTube: linking a phone's Cast button to the speaker (youtube-cast/), and signing yt-dlp in with the
// owner's account (cookies.txt) for private playlists and Premium sound. All behind the page's sign-in.

func (a *App) accountRoutes(priv func(string, http.HandlerFunc)) {
	// the receiver listens on loopback only and wants MUSIC_TOKEN; its link code is shown on this page and nowhere else
	cast := func(method, path string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, method, a.castURL+path, nil)
			req.Header.Set("Authorization", "Bearer "+a.token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				http.Error(w, "YouTube casting is not running on the server", http.StatusBadGateway)
				return
			}
			defer res.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(res.StatusCode)
			io.Copy(w, res.Body)
		}
	}
	priv("GET "+Base+"/api/cast", cast("GET", "/status"))
	priv("POST "+Base+"/api/cast/code", cast("POST", "/code"))
	priv("POST "+Base+"/api/cast/unlink", cast("POST", "/unlink"))

	priv("GET "+Base+"/api/youtube/account", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]bool{"on": fileExists(ytCookies)})
	})
	priv("POST "+Base+"/api/youtube/account", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err == nil {
			b, err = youTubeOnly(b)
		}
		if err == nil {
			err = connectYouTube(r.Context(), b)
		}
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, map[string]bool{"on": true})
	})
	priv("DELETE "+Base+"/api/youtube/account", func(w http.ResponseWriter, r *http.Request) {
		if err := os.Remove(ytCookies); err != nil && !errors.Is(err, os.ErrNotExist) {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// youTubeOnly keeps only youtube.com's lines of a cookies.txt: an export of the whole browser holds every site's
// sign-in, and this server has no business with those.
func youTubeOnly(b []byte) ([]byte, error) {
	out := []string{"# Netscape HTTP Cookie File"}
	signedIn := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			continue
		}
		domain := strings.TrimPrefix(strings.TrimPrefix(f[0], "#HttpOnly_"), ".")
		if domain != "youtube.com" && !strings.HasSuffix(domain, ".youtube.com") {
			continue
		}
		out = append(out, line)
		signedIn = signedIn || slices.Contains([]string{"LOGIN_INFO", "SAPISID", "__Secure-3PAPISID"}, f[5])
	}
	if len(out) == 1 {
		return nil, errors.New("that is not a cookies.txt file with YouTube in it")
	}
	if !signedIn {
		return nil, errors.New("those cookies are not signed in to YouTube: sign in first, then export them again")
	}
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

// connectYouTube saves the cookies if YouTube accepts them: Liked videos opens only for a signed-in account.
func connectYouTube(ctx context.Context, cookies []byte) error {
	f, err := os.CreateTemp("", "yt-check-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	f.Write(cookies)
	f.Close()
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd, done := ytCmd(ctx, "--cookies", f.Name(), "--flat-playlist", "--no-warnings", "-J", "--playlist-end", "1", "https://www.youtube.com/playlist?list=LL")
	defer done()
	var list struct {
		ID string `json:"id"`
	}
	if b, err := cmd.Output(); err != nil || json.Unmarshal(b, &list) != nil || list.ID != "LL" {
		return errors.New("YouTube did not accept that sign-in: export the cookies again from a private window, then close it")
	}
	tmp := ytCookies + ".new"
	if err := os.WriteFile(tmp, cookies, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, ytCookies)
}
