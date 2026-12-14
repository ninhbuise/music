package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Videos (a music video .mp4, a concert .mkv...) are uploaded as songs: their sound is taken out without
// re-encoding when its codec has a matching audio container (AAC/ALAC -> .m4a, MP3, Opus, Vorbis, FLAC),
// else turned into FLAC (still lossless from what's in the video). A frame from the video becomes the
// album cover when the album has no picture and the sound has none inside.
var videoExt = map[string]bool{".mp4": true, ".m4v": true, ".mov": true, ".mkv": true, ".webm": true}

func (u *Uploads) video(tmp, name string, set map[string]string) (*Track, error) {
	p, err := ffprobe(tmp)
	if err != nil {
		return nil, fmt.Errorf("%s: can't read this video", name)
	}
	codec := ""
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			codec = s.CodecName
			break
		}
	}
	if codec == "" {
		return nil, fmt.Errorf("%s: this video has no sound", name)
	}
	type target struct{ ext, format string }
	tg, copyOK := map[string]target{
		"aac": {".m4a", "mp4"}, "alac": {".m4a", "mp4"}, "mp3": {".mp3", "mp3"},
		"opus": {".opus", "opus"}, "vorbis": {".ogg", "ogg"}, "flac": {".flac", "flac"},
	}[codec]
	if !copyOK {
		tg = target{".flac", "flac"}
	}
	out := filepath.Join(u.dir, "v"+randID()+tg.ext)
	args := []string{"-nostdin", "-v", "error", "-y", "-i", tmp, "-map", "0:a:0", "-vn", "-map_metadata", "0"}
	if copyOK {
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-c:a", "flac")
	}
	args = append(args, "-f", tg.format, out)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if b, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
		os.Remove(out)
		return nil, fmt.Errorf("%s: could not take the sound out: %s", name, short(string(b)))
	}
	// a frame a tenth of the way in (past the black intro) for the cover
	pic := filepath.Join(u.dir, "v"+randID()+".jpg")
	at := 0.0
	if d, _ := strconv.ParseFloat(p.Format.Duration, 64); d > 0 {
		at = d / 10
	}
	exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-y", "-ss", strconv.FormatFloat(at, 'f', 2, 64), "-i", tmp,
		"-map", "0:V:0", "-frames:v", "1", "-vf", "scale='min(1000,iw)':-2", "-q:v", "2", "-f", "image2", "-c:v", "mjpeg", pic).Run()
	defer os.Remove(pic)
	os.Remove(tmp)

	base := strings.TrimSuffix(name, filepath.Ext(name)) + tg.ext
	t, err := u.file(out, base, set)
	if err != nil {
		os.Remove(out)
		return nil, err
	}
	if fi, err := os.Stat(pic); err == nil && fi.Size() > 0 && !t.Embedded {
		dir := filepath.Dir(u.lib.Abs(t))
		if folderPicture(dir) == "" {
			if os.Rename(pic, filepath.Join(dir, "cover.jpg")) == nil {
				u.lib.ForgetCover(t.AlbumID)
			}
		}
	}
	return t, nil
}

