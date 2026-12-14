# music

Lossless music library for the home server. Files live in `/mnt/data/music/Artist/Album/` (data drive), the page is
`https://<home-lofi>/music` (home-lofi rewrites `/music` to this Go server on `127.0.0.1:8310`).

## Two ways to play

- **🔊 Speaker**: the server plays the queue on its own sound card: the 3.5 mm jack to the Marshall Stanmore IV.
  ffmpeg decodes the original file to 32-bit PCM at its own sample rate and aplay sends it to ALSA (`default`,
  shared with Dapan's announcements via dmix). The volume is applied in software and is untouched at 100%.
- **📱 This device**: the browser streams the original file (FLAC/ALAC/WAV as is; APE, WavPack, DSD and others are
  turned into FLAC on the fly). On a phone it goes to the Stanmore over Bluetooth.

When you switch outputs, the queue and the position go with it.

## Who can use it

Every `/music/api/*` route needs one of these:

1. **home-lofi's login** (Cloudflare Access, the same as `/hub`). The server reads `CF_ACCESS_TEAM`,
   `CF_ACCESS_AUD` and `HUB_EMAILS` from `~/projects/home-lofi/.env`. It checks the Cloudflare JWT itself, from the
   `Cf-Access-Jwt-Assertion` header or the `CF_Authorization` cookie: the signature against the team's keys, the
   AUD tag, the issuer, the expiry and the email.
2. **`MUSIC_TOKEN`** as `Authorization: Bearer …`: the Dapan bot's key. Dapan's commands only work for `OWNER_USER_ID`.
3. **`MUSIC_PASSWORD`** (optional, off when empty): a password sign-in that gives a signed cookie, with 10 tries
   per 15 min.

Being on the same machine (loopback) does not let anything in. Page writes need the `X-Music: 1` header, so forms on
other sites can't send commands.

## API (for scripts)

`GET api/library`, `GET api/search?q=`, `GET api/albums?q=`, `GET api/album/{id}`, `GET api/track/{id}`,
`GET api/stream/{id}[?flac=1&t=sec]`, `GET api/cover/{id}`, `POST api/upload?id=&name=&offset=&total=` (chunks),
`POST api/rescan`, `DELETE api/track/{id}`,
`POST api/edit [{id, title?, artist?, albumArtist?, album?, year?, no?, disc?, genre?}]` (writes the tags into the files with ffmpeg, streams copied, and re-files them under Artist/Album/; returns `moved` old id → new id),
`POST api/album/{id}/cover` (picture body → cover.jpg in the album's folders), `GET|POST api/artist/image?name=`, saved artists `GET api/artists`, `POST api/artists {name, bio?, old?}` (create / update / rename, data/artists.json), `DELETE api/artists?name=` (Spotify's picture, cached in data/artists, or one sent from the page),
upload extras `&artist=&album=&year=` (file everything under that artist / album), `GET api/speaker`,
`POST api/speaker {"action": play|add|next-up|play-album|add-album|pause|resume|toggle|stop|next|prev|seek|jump|remove|clear|volume|repeat|shuffle, ...}`.

## Run

```
cd ~/projects/music && ~/.local/go/bin/go build -o bin/music . && systemctl --user restart music
journalctl --user -u music -f
```

## Streams, Spotify search, torrents

- The speaker also plays songs that aren't files: `POST /api/speaker` with `streams: [{id, title, artist, album, duration, source, art}]`, where `source` is what yt-dlp fetches (a URL or `ytsearch1:…`). yt-dlp's output is piped into ffmpeg, because YouTube refuses direct fetches from ffmpeg.
- `GET /api/find?q=` returns library matches plus Spotify's (`SPOTIFY_CLIENT_ID/_SECRET`, from here or home-lofi's .env). home-lofi's Speaker tab uses it.
- Torrents (`torrent.go`): `GET/POST /api/torrents`, `POST /api/torrents/remove`. They're added to the local qBittorrent (`QBIT_URL`, default :8081, localhost auth bypass) under category `music` in `MUSIC_TORRENT_DIR` (default /mnt/data/Downloads/music). When one completes, the torrent is removed (files kept), its audio is filed like uploads, and the rest is deleted. The results are kept in data/torrents.json.

## Spotify Connect ("Marshall Stanmore IV")

The server is also a Spotify Connect speaker, through [Spotify Soloist](https://developer.spotify.com/documentation/soloist), Spotify's official headless client. librespot doesn't work: Spotify refuses its audio keys for newer accounts (`error audio key 0 1`). The files are in `spotify-connect/`:

- `soloist.service`: runs `~/.local/soloist/soloist` as "Marshall Stanmore IV", with the API key in `~/.config/soloist.env` (`SOLOIST_API_KEY=…`, mode 600, never committed) and local control on `127.0.0.1` (`soloist ctl now|play|pause|trace`).
- `spotify-pauses-music` + its service: Spotify starting pauses the speaker here, and the speaker starting pauses Spotify, so they never play over each other.

Soloist needs PipeWire (`pipewire pipewire-pulse wireplumber pipewire-alsa`). `pipewire-alsa` routes aplay's `default` through it too, so both share the jack. Its discovery port is random, so ufw allows TCP from the LAN (192.168.1.0/24). Soloist builds expire 90 days after they're built (exit code 10). To update, download a fresh one:

```
cd ~/.local/soloist && curl -fL https://soloist-builds.spotifycdn.com/soloist_release_x86_64.tar.gz | tar -xz soloist && systemctl --user restart soloist
```

To install: `cp spotify-connect/*.service ~/.config/systemd/user/ && install -m 755 spotify-connect/spotify-pauses-music ~/.local/bin/ && systemctl --user daemon-reload && systemctl --user enable --now soloist spotify-pauses-music`.
