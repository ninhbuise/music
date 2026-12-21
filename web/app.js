'use strict'
// Music: a Spotify-style page for the home server's library. Two players: "Speaker" = the server's queue on
// its 3.5 mm jack (the Stanmore); "This device" = an <audio> element here (on a phone: Bluetooth to it).
// Songs, albums and artists can be edited here: the server writes the tags into the files and files them
// again under Artist/Album/ (edit.go).

const API = '/music/api/'
const $ = (s, el = document) => el.querySelector(s)
const $$ = (s, el = document) => [...el.querySelectorAll(s)]
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]))
const fmt = (s) => { s = Math.max(0, Math.floor(s || 0)); return s >= 3600 ? `${Math.floor(s / 3600)}:${String(Math.floor(s / 60) % 60).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}` : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}` }
const long = (s) => { s = Math.round(s || 0); const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60; return h ? `${h} hr ${m} min` : `${m} min ${s % 60} sec` }
const fold = (s) => String(s || '').toLowerCase().normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/g, 'd')
const bytes = (b) => b >= 1e9 ? `${(b / 1e9).toFixed(2)} GB` : b >= 1e6 ? `${(b / 1e6).toFixed(1)} MB` : `${Math.max(1, Math.round(b / 1e3))} KB`
const icon = (n) => `<svg><use href="#i-${n}"/></svg>`
const plural = (n, w) => `${n} ${w}${n === 1 ? '' : 's'}`
const TOR_STATE = { downloading: 'Downloading', forcedDL: 'Downloading', metaDL: 'Getting info', stalledDL: 'Waiting for peers', queuedDL: 'Queued', pausedDL: 'Paused', stoppedDL: 'Paused', checkingDL: 'Checking', checkingResumeData: 'Checking', allocating: 'Allocating', moving: 'Moving', error: 'Error', missingFiles: 'Files missing' }

let tracks = [], byId = {}, albums = new Map(), artists = new Map(), scanning = false
let out = localStorage.getItem('out') || 'speaker'
let spk = null, spkAt = 0
const dev = { queue: [], index: 0, repeat: 'off', shuffle: false, off: 0, transcoded: false, ext: {}, resume: 0, played: [] } // resume = where to go on after a reload; played: shuffle plays each song once
// a queued song: a library file, or a stream (YouTube / Spotify) that only the queue knows
const songOf = (id) => byId[id] || dev.ext[id] || spk?.ext?.[id]
const audio = $('#audio')
let dragging = false, coverV = 0

async function api(path, opts = {}) {
  const r = await fetch(API + path, { ...opts, headers: { 'X-Music': '1', ...(opts.body && typeof opts.body === 'string' ? { 'Content-Type': 'application/json' } : {}), ...(opts.headers || {}) } })
  if (r.status === 401) { showLogin(); throw new Error('sign in first') }
  if (!r.ok) {
    let msg = await r.text()
    try { msg = JSON.parse(msg).error || msg } catch {}
    throw new Error(msg.trim() || r.statusText)
  }
  return r.status === 204 ? null : r.json()
}
const post = (path, body) => api(path, { method: 'POST', body: JSON.stringify(body || {}) })

function toast(msg) {
  const t = $('#toast'); t.textContent = msg; t.classList.add('show')
  clearTimeout(toast.h); toast.h = setTimeout(() => t.classList.remove('show'), 2800)
}

// ---------- sign in ----------
let me = {}
function showLogin() { $('#lofiIn').hidden = !me.access; $('#pwBox').hidden = me.password === false; $('#login').hidden = false; $('#app').hidden = true; $('#bar').hidden = true; $('#tabs').hidden = true; if (!$('#pwBox').hidden) $('#pw').focus() }
$('#loginForm').onsubmit = async (e) => {
  e.preventDefault(); $('#loginErr').textContent = ''
  const r = await fetch(API + 'login', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Music': '1' }, body: JSON.stringify({ password: $('#pw').value }) })
  if (!r.ok) { $('#loginErr').textContent = (await r.text()).trim(); return }
  $('#pw').value = ''; start()
}

// ---------- library: albums and artists ----------
// "Imagine Dragons, Kendrick Lamar" / "A feat. B" / "A; B": a song shows under each of its artists
const splitArtists = (s) => String(s || '').split(/\s*(?:;|, |\s+feat\.?\s+|\s+ft\.?\s+|\s+featuring\s+)\s*/i).map((x) => x.trim()).filter(Boolean)
const artistOf = (t) => t.albumArtist || t.artist || 'Unknown artist'
const akey = (name) => fold(name).trim()

async function loadLibrary() {
  const [r, saved] = await Promise.all([api('library'), api('artists').catch(() => [])])
  tracks = r.tracks; scanning = r.scanning
  byId = Object.fromEntries(tracks.map((t) => [t.id, t]))
  albums = new Map(); artists = new Map()
  const artist = (name) => {
    const k = akey(name)
    let a = artists.get(k)
    if (!a) artists.set(k, a = { key: k, name, tracks: [], albums: [], appears: [], added: 0, duration: 0 })
    return a
  }
  for (const t of tracks) {
    let a = albums.get(t.albumId)
    if (!a) albums.set(t.albumId, a = { id: t.albumId, title: t.album, artist: artistOf(t), year: t.year, tracks: [], added: 0, duration: 0, size: 0 })
    a.tracks.push(t); a.added = Math.max(a.added, t.added); a.duration += t.duration; a.size += t.size
    if (!a.year && t.year) a.year = t.year
    const names = new Set([...splitArtists(t.artist), ...splitArtists(t.albumArtist)].map((n) => n))
    const seen = new Set()
    for (const n of names) {
      const ar = artist(n)
      if (seen.has(ar.key)) continue
      seen.add(ar.key)
      ar.tracks.push(t); ar.added = Math.max(ar.added, t.added); ar.duration += t.duration
    }
  }
  for (const a of albums.values()) {
    const own = new Set(splitArtists(a.artist).map(akey))
    for (const k of own) artist(splitArtists(a.artist).find((n) => akey(n) === k)).albums.push(a)
    // albums of other artists that this one sings on
    for (const t of a.tracks) for (const n of splitArtists(t.artist)) {
      const ar = artists.get(akey(n))
      if (ar && !own.has(ar.key) && !ar.appears.includes(a)) ar.appears.push(a)
    }
  }
  // saved artists (artists.go): listed even with no songs yet; their spelling wins
  for (const s of saved) { const ar = artist(s.name); ar.saved = true; ar.bio = s.bio || ''; ar.name = s.name }
  for (const ar of artists.values()) ar.albums.sort((x, y) => (y.year || 0) - (x.year || 0) || y.added - x.added)
}

const albumList = () => [...albums.values()].sort((a, b) => b.added - a.added)
const artistList = () => [...artists.values()].filter((a) => a.tracks.length || a.saved).sort((a, b) => a.name.localeCompare(b.name))
const findArtist = (name) => artists.get(akey(name))
const albumKind = (a) => a.tracks.length <= 3 ? 'Single' : a.tracks.length <= 6 ? 'EP' : 'Album'

function badge(t) {
  if (!t) return ''
  const codec = { flac: 'FLAC', alac: 'ALAC', wavpack: 'WV', ape: 'APE', tta: 'TTA', vorbis: 'OGG' }[t.codec] || (t.codec?.startsWith('pcm_') ? 'PCM' : t.codec?.startsWith('dsd') ? 'DSD' : String(t.codec || '').toUpperCase())
  if (!t.lossless) return `<span class="badge">${esc(codec)}${t.bitrate ? ' ' + t.bitrate : ''}</span>`
  const khz = (t.rate / 1000).toFixed(t.rate % 1000 ? 1 : 0)
  const hi = (t.bits || 16) > 16 || t.rate > 48000
  return `<span class="badge ${hi ? 'hi' : 'll'}">${esc(codec)} ${t.bits ? t.bits + '/' : ''}${khz}</span>`
}

// ---------- pictures ----------
const cover = (id) => id ? `${API}cover/${id}${coverV ? '?v=' + coverV : ''}` : ''
const ph = () => `<div class="ph">${icon('note')}</div>`
const coverImg = (id) => {
  const src = byId[id] ? cover(id) : id && songOf(id)?.art
  return src ? `<img class="cvimg" src="${esc(src)}" alt="" loading="lazy">` : ph()
}
const artistSrc = (name) => `${API}artist/image?name=${encodeURIComponent(name)}${coverV ? '&v=' + coverV : ''}`
const artistImg = (ar) => `<img class="cvimg" src="${artistSrc(ar.name)}" data-fb="${esc(ar.albums[0]?.tracks[0]?.id || ar.tracks[0]?.id || '')}" alt="" loading="lazy">`
// a missing picture: an artist falls back to one of their covers, then a ♪ (no inline handlers: the CSP forbids them)
document.addEventListener('error', (e) => {
  const el = e.target
  if (!el.classList?.contains('cvimg')) return
  if (el.dataset.fb) { const fb = el.dataset.fb; delete el.dataset.fb; el.src = cover(fb); return }
  el.replaceWith(Object.assign(document.createElement('div'), { className: 'ph', innerHTML: icon('note') }))
}, true)

// the average colour of a picture, darkened a little: the page header's gradient
const colors = new Map()
function tint(src) {
  if (!src) return Promise.resolve('#535353')
  if (colors.has(src)) return colors.get(src)
  const p = new Promise((res) => {
    const im = new Image()
    im.onload = () => {
      try {
        const c = document.createElement('canvas'); c.width = c.height = 12
        const x = c.getContext('2d', { willReadFrequently: true }); x.drawImage(im, 0, 0, 12, 12)
        const d = x.getImageData(0, 0, 12, 12).data
        let r = 0, g = 0, b = 0, n = 0
        for (let i = 0; i < d.length; i += 4) {
          const mx = Math.max(d[i], d[i + 1], d[i + 2]), mn = Math.min(d[i], d[i + 1], d[i + 2])
          const w = 1 + (mx - mn) / 32 // colourful pixels count more
          r += d[i] * w; g += d[i + 1] * w; b += d[i + 2] * w; n += w
        }
        r /= n; g /= n; b /= n
        const l = (0.3 * r + 0.59 * g + 0.11 * b) / 255, k = l > 0.45 ? 0.45 / l : 1
        res(`rgb(${Math.round(r * k)},${Math.round(g * k)},${Math.round(b * k)})`)
      } catch { res('#535353') }
    }
    im.onerror = () => res('#535353')
    im.src = src
  })
  colors.set(src, p)
  return p
}
function paint(el, src) { tint(src).then((c) => el.style.setProperty('--c', c)) }

// ---------- routing ----------
let view = { tab: 'home' }
function route() {
  const h = location.hash.replace(/^#\/?/, '')
  const i = h.indexOf('/')
  const tab = (i < 0 ? h : h.slice(0, i)) || 'home', arg = i < 0 ? '' : decodeURIComponent(h.slice(i + 1))
  const same = view.tab === tab && view.arg === arg
  view = { tab, arg, more: same ? view.more : '' }
  $('#menu').hidden = true
  if (!same) { sel.clear(); $('#main').scrollTop = 0 }
  $$('#tabs a').forEach((a) => a.classList.toggle('on', a.dataset.tab === tab))
  $('#homeBtn').classList.toggle('on', tab === 'home')
  const v = $('#view')
  if (tab === 'album') viewAlbum(v, arg)
  else if (tab === 'artist') viewArtist(v, arg)
  else if (tab === 'songs') viewSongs(v)
  else if (tab === 'queue') viewQueue(v)
  else if (tab === 'upload') viewUpload(v)
  else if (tab === 'search') viewSearch(v)
  else if (tab === 'library') viewLibrary(v)
  else viewHome(v)
  renderSide()
}
window.addEventListener('hashchange', route)
const go = (h) => { if (location.hash === h) route(); else location.hash = h }
const artistHref = (name) => `#/artist/${encodeURIComponent(name)}`
const albumHref = (id) => `#/album/${encodeURIComponent(id)}`
const artistLinks = (s) => splitArtists(s).map((n) => `<a href="${artistHref(n)}">${esc(n)}</a>`).join(', ') || 'Unknown artist'

$('#q').addEventListener('input', () => {
  clearTimeout(route.h)
  route.h = setTimeout(() => { if (view.tab !== 'search') location.hash = '#/search'; else route() }, 120)
})
$('#q').addEventListener('focus', () => { if (view.tab !== 'search' && $('#q').value) location.hash = '#/search' })

// ---------- sidebar: Your Library ----------
let libFilter = localStorage.getItem('libFilter') || ''
function renderSide(box = $('#libList'), chips = $('#libChips')) {
  chips.innerHTML = ['Artists', 'Albums'].map((c) => `<button class="chip${libFilter === c ? ' on' : ''}" data-c="${c}">${c}</button>`).join('')
  chips.querySelectorAll('[data-c]').forEach((b) => b.onclick = () => { libFilter = libFilter === b.dataset.c ? '' : b.dataset.c; localStorage.setItem('libFilter', libFilter); renderSide(box, chips) })
  const words = fold($('#libQ').value).split(/\s+/).filter(Boolean)
  const ok = (s) => words.every((w) => fold(s).includes(w))
  const cur = curTrack()
  const curArtists = new Set(cur ? [...splitArtists(cur.artist), ...splitArtists(cur.albumArtist)].map(akey) : [])
  let html = `<a class="li${view.tab === 'songs' ? ' on' : ''}" href="#/songs"><div class="im" style="background:linear-gradient(135deg,#450af5,#c4efd9);display:grid;place-items:center">${icon('note')}</div><div class="tx"><div class="t1">All songs</div><div class="t2">Playlist · ${plural(tracks.length, 'song')}</div></div></a>`
  if (libFilter !== 'Albums') html += artistList().filter((a) => ok(a.name)).map((a) => `<a class="li${view.tab === 'artist' && akey(view.arg) === a.key ? ' on' : ''}${curArtists.has(a.key) ? ' playing' : ''}" href="${artistHref(a.name)}"><div class="im rd">${artistImg(a)}</div><div class="tx"><div class="t1">${esc(a.name)}</div><div class="t2">Artist · ${plural(a.tracks.length, 'song')}</div></div></a>`).join('')
  if (libFilter !== 'Artists') html += albumList().filter((a) => ok(a.title + ' ' + a.artist)).map((a) => `<a class="li${view.tab === 'album' && view.arg === a.id ? ' on' : ''}${cur?.albumId === a.id ? ' playing' : ''}" href="${albumHref(a.id)}"><div class="im">${coverImg(a.tracks[0].id)}</div><div class="tx"><div class="t1">${esc(a.title)}</div><div class="t2">${albumKind(a)} · ${esc(a.artist)}</div></div></a>`).join('')
  box.innerHTML = html
}
$('#libQ').addEventListener('input', () => renderSide())

function viewLibrary(v) { // phones: the sidebar as a page
  v.innerHTML = `<div class="pad"><div class="sech" style="margin-top:8px"><h1 class="greet" style="margin:0">Your Library</h1><button class="btn" id="mNew">${icon('plus')}New artist</button></div><div class="chips" id="mChips" style="padding:0 0 10px"></div><div class="liblist" id="mList" style="padding:0;overflow:visible"></div></div>`
  renderSide($('#mList'), $('#mChips'))
  $('#mNew').onclick = () => newArtist()
}
$('#sideAdd').onclick = (e) => showMenu(e, [
  { label: 'New artist', icon: 'lib', fn: () => newArtist() },
  { label: 'Upload music', icon: 'upload', fn: () => go('#/upload') },
])

// ---------- cards ----------
const albumCard = (a, sub) => `<div class="card" data-href="${albumHref(a.id)}"><div class="cv">${coverImg(a.tracks[0].id)}<button class="hplay${playingIn(a.tracks) ? ' on' : ''}" data-play-album="${esc(a.id)}" aria-label="Play">${icon(playingIn(a.tracks) && player().playing() ? 'pause' : 'play')}</button></div><div class="t1">${esc(a.title)}</div><div class="t2">${sub ?? `${a.year ? a.year + ' • ' : ''}${esc(a.artist)}`}</div></div>`
const artistCard = (a) => `<div class="card" data-href="${artistHref(a.name)}"><div class="cv rd">${artistImg(a)}<button class="hplay${playingIn(a.tracks) ? ' on' : ''}" data-play-artist="${esc(a.name)}" aria-label="Play">${icon(playingIn(a.tracks) && player().playing() ? 'pause' : 'play')}</button></div><div class="t1">${esc(a.name)}</div><div class="t2">Artist</div></div>`
function bindCards(v) {
  v.querySelectorAll('[data-href]').forEach((c) => c.onclick = (e) => { if (!e.target.closest('button,a')) location.hash = c.dataset.href })
  v.querySelectorAll('[data-play-album]').forEach((b) => b.onclick = (e) => { e.stopPropagation(); const a = albums.get(b.dataset.playAlbum); if (a) playOrToggle(a.tracks) })
  v.querySelectorAll('[data-play-artist]').forEach((b) => b.onclick = (e) => { e.stopPropagation(); const a = findArtist(b.dataset.playArtist); if (a) playOrToggle(a.tracks) })
}
const playingIn = (list) => { const c = curTrack(); return !!c && list.some((t) => t.id === c.id) }
function playOrToggle(list, shuffle) {
  if (!list.length) return toast('No songs yet')
  if (playingIn(list) && !shuffle) return player().toggle()
  let ids = list.map((t) => t.id)
  if (shuffle) ids = ids.sort(() => Math.random() - 0.5)
  playList(ids, 0)
}

function emptyLibrary(v) {
  v.innerHTML = `<div class="empty"><h2>Your library is empty</h2><p>${scanning ? 'Scanning the music folder…' : 'Upload songs or whole album .zip files to get started.'}</p><a class="btn white" href="#/upload">Upload music</a></div>`
}

// ---------- home ----------
function viewHome(v) {
  if (!tracks.length) return emptyLibrary(v)
  const h = new Date().getHours()
  const recent = albumList()
  const short = [{ songs: true }, ...recent.slice(0, 7)]
  v.innerHTML = `<div class="grad" id="hg"></div><div class="pad" style="position:relative">
    <h1 class="greet">${h < 5 ? 'Good night' : h < 12 ? 'Good morning' : h < 18 ? 'Good afternoon' : 'Good evening'}</h1>
    <div class="shortcuts">${short.map((a) => a.songs
      ? `<div class="sc" data-href="#/songs"><div class="im" style="background:linear-gradient(135deg,#450af5,#c4efd9);display:grid;place-items:center">${icon('note')}</div><div class="t1">All songs</div><button class="hplay bigplay" data-play-all aria-label="Play">${icon('play')}</button></div>`
      : `<div class="sc" data-href="${albumHref(a.id)}" data-tint="${esc(a.tracks[0].id)}"><div class="im">${coverImg(a.tracks[0].id)}</div><div class="t1">${esc(a.title)}</div><button class="hplay bigplay" data-play-album="${esc(a.id)}" aria-label="Play">${icon(playingIn(a.tracks) && player().playing() ? 'pause' : 'play')}</button></div>`).join('')}</div>
    <div class="sec"><div class="sech"><h2>Your artists</h2><a href="#/search">Show all</a></div><div class="row">${artistList().sort((a, b) => b.tracks.length - a.tracks.length).slice(0, 12).map(artistCard).join('')}</div></div>
    <div class="sec"><div class="sech"><h2>Recently added</h2></div><div class="row">${recent.slice(0, 18).map((a) => albumCard(a)).join('')}</div></div>
  </div>`
  bindCards(v)
  $('[data-play-all]', v).onclick = (e) => { e.stopPropagation(); playOrToggle(tracks) }
  paint($('#hg'), cover(recent[0]?.tracks[0].id))
  v.querySelectorAll('.sc[data-tint]').forEach((s) => s.onmouseenter = () => paint($('#hg'), cover(s.dataset.tint)))
}

// ---------- search ----------
function viewSearch(v) {
  const q = $('#q').value.trim()
  const words = fold(q).split(/\s+/).filter(Boolean)
  if (!tracks.length) return emptyLibrary(v)
  if (!words.length) {
    v.innerHTML = `<div class="pad"><div class="sec" style="margin-top:8px"><div class="sech"><h2>Artists</h2></div><div class="row">${artistList().map(artistCard).join('')}</div></div>
      <div class="sec"><div class="sech"><h2>Albums</h2></div><div class="row">${[...albums.values()].sort((a, b) => a.artist.localeCompare(b.artist) || (a.year || 0) - (b.year || 0)).map((a) => albumCard(a)).join('')}</div></div></div>`
    bindCards(v); return
  }
  const has = (s) => words.every((w) => fold(s).includes(w))
  const ars = artistList().filter((a) => has(a.name))
  const als = albumList().filter((a) => has(a.title + ' ' + a.artist))
  const songs = tracks.filter((t) => has(`${t.title} ${t.artist} ${t.albumArtist} ${t.album}`))
  const starts = (s) => fold(s).startsWith(fold(q))
  const top = ars.find((a) => starts(a.name)) ? { ar: ars.find((a) => starts(a.name)) } : als.find((a) => starts(a.title)) ? { al: als.find((a) => starts(a.title)) } : songs[0] ? { t: songs[0] } : ars[0] ? { ar: ars[0] } : als[0] ? { al: als[0] } : null
  if (!top) { v.innerHTML = `<div class="empty"><h2>No results found for “${esc(q)}”</h2><p>Check the spelling, or try other words.</p></div>`; return }
  const topHtml = top.ar ? `<div class="topcard" data-href="${artistHref(top.ar.name)}"><div class="cv rd">${artistImg(top.ar)}</div><div class="t1">${esc(top.ar.name)}</div><div class="t2"><b>Artist</b></div><button class="hplay" data-play-artist="${esc(top.ar.name)}">${icon('play')}</button></div>`
    : top.al ? `<div class="topcard" data-href="${albumHref(top.al.id)}"><div class="cv">${coverImg(top.al.tracks[0].id)}</div><div class="t1">${esc(top.al.title)}</div><div class="t2">${esc(top.al.artist)} <b>${albumKind(top.al)}</b></div><button class="hplay" data-play-album="${esc(top.al.id)}">${icon('play')}</button></div>`
    : `<div class="topcard" data-song="${esc(top.t.id)}"><div class="cv">${coverImg(top.t.id)}</div><div class="t1">${esc(top.t.title)}</div><div class="t2">${esc(top.t.artist)} <b>Song</b></div><button class="hplay" data-play-song>${icon('play')}</button></div>`
  v.innerHTML = `<div class="pad">
    <div class="top-res"><div><div class="sech"><h2>Top result</h2></div>${topHtml}</div>
      <div><div class="sech"><h2>Songs</h2></div><div id="s4"></div></div></div>
    ${ars.length ? `<div class="sec"><div class="sech"><h2>Artists</h2></div><div class="row">${ars.slice(0, 12).map(artistCard).join('')}</div></div>` : ''}
    ${als.length ? `<div class="sec"><div class="sech"><h2>Albums</h2></div><div class="row">${als.slice(0, 18).map((a) => albumCard(a)).join('')}</div></div>` : ''}
    ${songs.length > 4 ? `<div class="sec"><div class="sech"><h2>All matching songs</h2></div><div id="sAll"></div></div>` : ''}
  </div>`
  bindCards(v)
  const ts = $('[data-song]', v)
  if (ts) ts.onclick = () => playList(songs.map((t) => t.id), 0)
  trackList($('#s4'), songs.slice(0, 4), { cover: true, head: false, noalb: true })
  if (songs.length > 4) trackList($('#sAll'), songs.slice(0, 500), { cover: true })
}

// ---------- album ----------
function viewAlbum(v, id) {
  const a = albums.get(id)
  if (!a) { v.innerHTML = '<div class="empty"><h2>Album not found</h2><p>It may have been edited or deleted.</p><a class="btn white" href="#/">Home</a></div>'; return }
  const ar = findArtist(splitArtists(a.artist)[0] || a.artist)
  const discs = new Set(a.tracks.map((t) => t.disc || 1)).size > 1
  v.innerHTML = `<div class="grad" id="ag" style="height:520px"></div>
    <div class="head"><div class="art">${coverImg(a.tracks[0].id)}<div class="edit" id="aCover">${icon('edit')}Choose photo</div></div>
      <div class="info"><div class="kind">${albumKind(a)}</div><h1 class="${a.title.length > 28 ? 'long' : ''}">${esc(a.title)}</h1>
        <div class="meta">${ar ? `<span class="av">${artistImg(ar)}</span>` : ''}<b>${artistLinks(a.artist)}</b>${a.year ? `<span class="dot">${a.year}</span>` : ''}<span class="dot">${plural(a.tracks.length, 'song')}, ${long(a.duration)}</span><span class="dot">${bytes(a.size)}</span><span class="dot">${badge(a.tracks[0])}</span></div></div></div>
    <div class="acts"><button class="bigplay" id="aPlay" aria-label="Play">${icon(playingIn(a.tracks) && player().playing() ? 'pause' : 'play')}</button>
      <button class="ic sm" id="aShuf" title="Shuffle play">${icon('shuffle')}</button>
      <button class="ic sm" id="aAdd" title="Add to queue">${icon('plus')}</button>
      <button class="ic sm" id="aEdit" title="Edit album">${icon('edit')}</button>
      <button class="ic" id="aMore" title="More options">${icon('more')}</button></div>
    <div class="body"><div id="aList"></div>
      <p class="hint">${a.tracks[0].path ? esc(a.tracks[0].path.split('/').slice(0, -1).join('/')) : ''} · Ctrl / Shift + click (or ⋯ › Select songs) to pick several songs, then edit or move them together.</p>
      ${ar && ar.albums.length > 1 ? `<div class="sec"><div class="sech"><h2>More by ${esc(ar.name)}</h2><a href="${artistHref(ar.name)}">Show discography</a></div><div class="row">${ar.albums.filter((x) => x !== a).slice(0, 12).map((x) => albumCard(x, `${x.year || ''}${x.year ? ' • ' : ''}${albumKind(x)}`)).join('')}</div></div>` : ''}
    </div>`
  paint($('#ag'), cover(a.tracks[0].id))
  bindCards(v)
  trackList($('#aList'), a.tracks, { noalb: true, numbers: 'no', discs })
  $('#aPlay').onclick = () => playOrToggle(a.tracks)
  $('#aShuf').onclick = () => playOrToggle(a.tracks, true)
  $('#aAdd').onclick = () => addList(a.tracks.map((t) => t.id))
  $('#aEdit').onclick = () => editAlbum(a)
  $('#aCover').onclick = () => pickPicture((f) => setAlbumCover(a, f))
  $('#aMore').onclick = (e) => showMenu(e, [
    { label: 'Add to queue', icon: 'queue', fn: () => addList(a.tracks.map((t) => t.id)) },
    { label: 'Edit album', icon: 'edit', fn: () => editAlbum(a) },
    { label: 'Choose cover photo', icon: 'upload', fn: () => pickPicture((f) => setAlbumCover(a, f)) },
    { label: 'Select songs', icon: 'edit', fn: () => { sel.mode = true; toast('Tap songs to select them') } },
    { label: 'Upload songs to this album', icon: 'plus', fn: () => { upPreset = { artist: a.artist, album: a.title }; go('#/upload') } },
    ar && { label: 'Go to artist', icon: 'lib', fn: () => go(artistHref(ar.name)) },
    '-',
    { label: 'Delete album', icon: 'x', danger: true, fn: () => deleteTracks(a.tracks, `the album “${a.title}” (${plural(a.tracks.length, 'song')})`) },
  ])
}

// ---------- artist ----------
function viewArtist(v, name) {
  const ar = findArtist(name)
  if (!ar || (!ar.tracks.length && !ar.saved)) { v.innerHTML = '<div class="empty"><h2>Artist not found</h2><p>They may have been renamed.</p><a class="btn white" href="#/">Home</a></div>'; return }
  const songs = [...ar.tracks].sort((a, b) => b.added - a.added)
  const expanded = view.more === ar.key
  v.innerHTML = `<div class="head artist" id="arHead" style="background-color:#333"><div class="info"><div class="kind">Artist</div><h1>${esc(ar.name)}</h1>
      <div class="meta" style="color:#fff">${ar.tracks.length ? `${plural(ar.tracks.length, 'song')}<span class="dot">${plural(ar.albums.length, 'release')}</span><span class="dot">${long(ar.duration)}</span>` : 'No songs yet'}</div></div></div>
    <div class="dark" id="arDark"><div class="acts"><button class="bigplay" id="arPlay" aria-label="Play">${icon(playingIn(ar.tracks) && player().playing() ? 'pause' : 'play')}</button>
      <button class="ic sm" id="arShuf" title="Shuffle play">${icon('shuffle')}</button>
      <button class="ic sm" id="arEdit" title="Edit artist">${icon('edit')}</button>
      <button class="ic" id="arMore" title="More options">${icon('more')}</button></div>
    <div class="body">${songs.length ? '<div class="sech"><h2>Songs</h2></div><div id="arList"></div>' : `<div class="empty" style="padding:24px 0 8px;text-align:left"><h2>No songs yet</h2><p>Upload songs for ${esc(ar.name)}, or pick them as the artist when you edit a song.</p><button class="btn white" id="arUp">${icon('upload')}Upload songs</button></div>`}
      ${songs.length > 10 ? `<button class="btn" id="arMoreSongs" style="margin-top:10px">${expanded ? 'Show less' : `See all ${songs.length}`}</button>` : ''}
      ${ar.albums.length ? `<div class="sec"><div class="sech"><h2>Discography</h2></div><div class="row">${ar.albums.map((x) => albumCard(x, `${x.year || 'Unknown year'} • ${albumKind(x)}`)).join('')}</div></div>` : ''}
      ${ar.appears.length ? `<div class="sec"><div class="sech"><h2>Appears on</h2></div><div class="row">${ar.appears.map((x) => albumCard(x)).join('')}</div></div>` : ''}
      <div class="sec"><div class="sech"><h2>About</h2><a href="#" id="arAbout">${ar.bio ? 'Edit' : 'Add'}</a></div>${ar.bio ? `<div class="about">${esc(ar.bio)}</div>` : `<p class="dim">Nothing written about ${esc(ar.name)} yet.</p>`}</div>
    </div></div>`
  // the artist's picture (Spotify's, or one set here) as the banner; else their newest cover
  const head = $('#arHead'), fbId = ar.albums[0]?.tracks[0].id || ar.tracks[0]?.id, fb = fbId ? cover(fbId) : ''
  const im = new Image()
  im.onload = () => { head.style.backgroundImage = `url("${im.src}")`; tint(im.src).then((c) => { head.style.backgroundColor = c; $('#arDark').style.background = `linear-gradient(${c.replace('rgb', 'rgba').replace(')', ',.35)')}, var(--panel) 260px)` }) }
  im.onerror = () => { if (fb && im.src !== new URL(fb, location.href).href) im.src = fb }
  im.src = artistSrc(ar.name)
  bindCards(v)
  if (songs.length) trackList($('#arList'), expanded ? songs : songs.slice(0, 10), { cover: true, numbers: 'index' })
  else $('#arUp').onclick = () => { upPreset = { artist: ar.name }; go('#/upload') }
  $('#arAbout').onclick = (e) => { e.preventDefault(); editArtist(ar) }
  if ($('#arMoreSongs')) $('#arMoreSongs').onclick = () => { view.more = expanded ? '' : ar.key; viewArtist(v, name) }
  $('#arPlay').onclick = () => playOrToggle(songs)
  $('#arShuf').onclick = () => playOrToggle(songs, true)
  $('#arEdit').onclick = () => editArtist(ar)
  $('#arMore').onclick = (e) => showMenu(e, [
    { label: 'Add all to queue', icon: 'queue', fn: () => addList(songs.map((t) => t.id)) },
    { label: 'Edit artist (name, about, photo)', icon: 'edit', fn: () => editArtist(ar) },
    { label: 'Select songs', icon: 'edit', fn: () => { sel.mode = true; view.more = ar.key; viewArtist(v, name); toast('Tap songs to select them') } },
    { label: 'Choose artist photo', icon: 'upload', fn: () => pickPicture((f) => setArtistPicture(ar, f)) },
    { label: 'Upload songs for this artist', icon: 'plus', fn: () => { upPreset = { artist: ar.name }; go('#/upload') } },
    !ar.tracks.length && '-',
    !ar.tracks.length && { label: 'Remove artist', icon: 'x', danger: true, fn: async () => { try { await api('artists?name=' + encodeURIComponent(ar.name), { method: 'DELETE' }); await loadLibrary(); go('#/') } catch (e) { toast(e.message) } } },
  ])
}

// ---------- all songs ----------
function viewSongs(v) {
  if (!tracks.length) return emptyLibrary(v)
  const list = [...tracks].sort((a, b) => b.added - a.added)
  const dur = list.reduce((s, t) => s + t.duration, 0)
  v.innerHTML = `<div class="grad" style="--c:#5038a0;height:520px"></div>
    <div class="head liked"><div class="art">${icon('note')}</div><div class="info"><div class="kind">Playlist</div><h1>All songs</h1>
      <div class="meta"><b>Your library</b><span class="dot">${plural(list.length, 'song')}, ${long(dur)}</span></div></div></div>
    <div class="acts"><button class="bigplay" id="sPlay" aria-label="Play">${icon(playingIn(list) && player().playing() ? 'pause' : 'play')}</button>
      <button class="ic sm" id="sShuf" title="Shuffle play">${icon('shuffle')}</button>
      <button class="btn" id="sSel">Select songs</button></div>
    <div class="body"><div id="sList"></div><p class="hint">Ctrl / Shift + click (or “Select songs”) to pick several, then edit their artist or album together.</p></div>`
  trackList($('#sList'), list, { cover: true, numbers: 'index' })
  $('#sPlay').onclick = () => playOrToggle(list)
  $('#sShuf').onclick = () => playOrToggle(list, true)
  $('#sSel').onclick = () => { sel.mode = !sel.mode; $('#sSel').textContent = sel.mode ? 'Done selecting' : 'Select songs'; if (!sel.mode) sel.clear() }
}

// ---------- queue ----------
function viewQueue(v) {
  const q = out === 'speaker' ? (spk?.queue || []) : dev.queue
  const idx = out === 'speaker' ? spk?.index ?? 0 : dev.index
  const cur = q[idx] && songOf(q[idx])
  const next = q.slice(idx + 1).map((id, i) => ({ t: songOf(id), i: idx + 1 + i })).filter((x) => x.t)
  v.innerHTML = `<div class="pad"><div class="sech" style="margin-top:8px"><h2 style="font-size:32px">Queue</h2><div class="qbtns"><button class="btn" id="qYt">${icon('plus')}Add from YouTube</button>${q.length ? '<button class="btn" id="qClear">Clear queue</button>' : ''}</div></div>
    <p class="dim" style="margin-top:-4px">Playing on ${out === 'speaker' ? 'the Speaker (Stanmore)' : 'this device'}</p>
    ${cur ? `<h3 class="dim" style="margin:22px 0 8px">Now playing</h3><div id="qNow"></div>` : '<div class="empty"><h2>The queue is empty</h2><p>Pick an album or a song, or add a YouTube playlist.</p></div>'}
    ${next.length ? `<h3 class="dim" style="margin:26px 0 8px">Next up</h3><div id="qNext"></div>` : ''}
    ${cur && (out === 'speaker' ? spk?.repeat === 'off' && !spk.once : dev.repeat === 'off') ? '<p class="hint" style="margin-top:22px">When the queue ends, similar songs from YouTube play. Turn on repeat to hear the queue again instead.</p>' : ''}</div>`
  $('#qYt').onclick = addYouTube
  if (q.length) $('#qClear').onclick = () => player().clear()
  if (cur) trackList($('#qNow'), [cur], { cover: true, head: false, queue: [idx] })
  if (next.length) trackList($('#qNext'), next.map((x) => x.t), { cover: true, head: false, queue: next.map((x) => x.i) })
}

// songs from YouTube go to the end of the queue; they start playing when nothing else is. Type to search, with
// YouTube's suggestions on the way, or paste a link: a whole playlist or one video.
function addYouTube() {
  const isLink = (s) => /^(https?:\/\/|((www|m|music)\.)?youtube\.com\/|youtu\.be\/)/i.test(s)
  const typed = () => $('#f_yt')?.value.trim() || ''
  let rows = [], act = -1, seq = 0, wait
  // the list under the box: suggestions while typing, then the songs that were found
  const show = (items) => {
    const box = $('#ytList')
    if (!box) return
    rows = items; act = -1; box.hidden = !items.length; box.scrollTop = 0
    box.innerHTML = items.map((x, i) => `<div class="opt" data-i="${i}">${x.words ? `<span class="im plus">${icon('search')}</span><span><b>${esc(x.words)}</b></span>`
      : `<span class="im wide"><img src="${esc(x.song.art)}" alt="" loading="lazy"></span><span class="grow"><b>${esc(x.song.title)}</b><small>${esc(x.song.artist)}${x.song.duration ? ' · ' + fmt(x.song.duration) : ''}</small></span><span class="add">${x.added ? 'Added' : icon('plus')}</span>`}</div>`).join('')
  }
  const suggest = async () => {
    const q = typed(), n = ++seq
    if (!q || isLink(q)) return show([])
    try { const { words } = await api('youtube/suggest?q=' + encodeURIComponent(q)); if (n === seq) show(words.map((w) => ({ words: w }))) } catch {} // Search still works without them
  }
  const search = async () => {
    clearTimeout(wait)
    const n = ++seq, r = await api('youtube/search?q=' + encodeURIComponent(typed()))
    if (n === seq) show(r.songs.map((song) => ({ song })))
  }
  const pick = async (x) => {
    if (!x) return
    if (x.words) { $('#f_yt').value = x.words; return $('#dlgForm').requestSubmit() }
    if (x.added) return
    x.added = true
    const el = $('#ytList').children[rows.indexOf(x)].querySelector('.add')
    el.textContent = 'Added'
    if (!await player().add([x.song.id], [x.song])) { x.added = false; el.innerHTML = icon('plus') } // the player said why
  }
  dialog('Add from YouTube', `${field('yt', 'Search, or paste a playlist or video link', '', { ph: 'Song, artist, or https://www.youtube.com/playlist?list=…' })}
    <div class="combo inline" id="ytList" hidden></div>
    <p class="hint">Links work for public and unlisted YouTube and YouTube Music playlists. For private ones, connect your account under Devices → YouTube.</p>`, async () => {
    const q = typed()
    if (!q) throw new Error('Type a song or paste a link first')
    if (!isLink(q)) { await search(); return false }
    const r = await api('youtube?url=' + encodeURIComponent(q))
    $('#dlg').close() // first: an open dialog keeps the page from redrawing
    if (!await player().add(r.songs.map((s) => s.id), r.songs)) return // the player said why
    toast(r.more ? `Added the first ${r.songs.length}${r.total > r.songs.length ? ` of ${r.total}` : ''} songs of “${r.title}”` : r.songs.length > 1 ? `Added ${plural(r.songs.length, 'song')} from “${r.title}”` : `Added “${r.songs[0].title}”`)
  }, { saveLabel: () => isLink(typed()) ? 'Add to queue' : 'Search', busy: () => isLink(typed()) ? 'Getting the songs…' : 'Searching…' })
  $('#dlgForm .dfoot [data-close]').textContent = 'Close'
  $('#dlg').addEventListener('close', () => { clearTimeout(wait); seq++; render(true) }, { once: true }) // the songs added meanwhile
  const input = $('#f_yt')
  input.enterKeyHint = 'search'
  input.addEventListener('input', () => { if (!$('#dSave').disabled) $('#dSave').textContent = isLink(typed()) ? 'Add to queue' : 'Search'; $('#dErr').textContent = ''; clearTimeout(wait); seq++; wait = setTimeout(suggest, 180) })
  input.addEventListener('keydown', (e) => {
    if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && rows.length) {
      e.preventDefault()
      act = act < 0 && e.key === 'ArrowUp' ? rows.length - 1 : (act + (e.key === 'ArrowDown' ? 1 : -1) + rows.length) % rows.length
      ;[...$('#ytList').children].forEach((o, i) => { o.classList.toggle('on', i === act); if (i === act) o.scrollIntoView({ block: 'nearest' }) })
    } else if (e.key === 'Enter' && act >= 0) { e.preventDefault(); pick(rows[act]) }
  })
  $('#ytList').onclick = (e) => { const o = e.target.closest('.opt'); if (o) pick(rows[+o.dataset.i]) }
}

// the owner's YouTube: a phone linked by code casts to the speaker (youtube-cast/), and an account (cookies.txt)
// gives private playlists and Premium sound (ytaccount.go)
function youTubeSetup() {
  closeMenu()
  dialog('YouTube', `<h4 class="yth">Cast from your phone</h4>
    <p class="hint" id="ytCast">Checking…</p>
    <div class="ytcode" id="ytCode" hidden></div>
    <div class="ytrow"><button type="button" class="btn" id="ytLink">Show a link code</button><button type="button" class="btn" id="ytUnlink">Unlink all phones</button></div>
    <h4 class="yth">Your account (optional)</h4>
    <p class="hint" id="ytAcc">Checking…</p>
    <div class="ytrow"><button type="button" class="btn" id="ytPick">Choose cookies.txt</button><button type="button" class="btn" id="ytOff" hidden>Disconnect</button><input type="file" id="ytFile" accept=".txt,text/plain" hidden></div>`, () => {}, { saveLabel: 'Done' })
  const on = (id, busy, fn) => { const b = $(id); b.onclick = async () => { const was = b.textContent; b.disabled = true; b.textContent = busy; $('#dErr').textContent = ''; try { await fn() } catch (e) { if ($('#dErr')) $('#dErr').textContent = e.message } b.disabled = false; b.textContent = was } }
  const cast = () => api('cast').then((c) => { if ($('#ytCast')) $('#ytCast').textContent = c.phones.length ? `Connected now: ${c.phones.join(', ')}.` : `Link your phone once, then “${c.name}” is in the YouTube app's Cast list. Only phones linked with a code from this page can use it.` }).catch((e) => { if ($('#ytCast')) $('#ytCast').textContent = e.message })
  const account = () => api('youtube/account').then((a) => {
    if (!$('#ytAcc')) return
    $('#ytAcc').textContent = a.on ? 'Connected: private playlists open, and Premium sound is used when YouTube offers it.' : 'For private playlists and Premium sound. In a private window, sign in to YouTube, export its cookies.txt, then close the window. YouTube may limit or ban an account used this way.'
    $('#ytOff').hidden = !a.on
  }).catch((e) => { if ($('#ytAcc')) $('#ytAcc').textContent = e.message })
  on('#ytLink', 'Getting a code…', async () => {
    const { code } = await post('cast/code')
    $('#ytCode').hidden = false
    $('#ytCode').innerHTML = `<b>${esc(code.replace(/\D/g, '').replace(/(\d{3})(?=\d)/g, '$1 '))}</b><span>YouTube app → profile picture → Settings → General → Watch on TV → Enter TV code. It works for about 5 minutes.</span>`
  })
  on('#ytUnlink', 'Unlinking…', async () => {
    if (!confirm('Unlink every phone? Each one needs a new code to cast again.')) return
    await post('cast/unlink'); $('#ytCode').hidden = true; toast('Every phone is unlinked')
  })
  on('#ytOff', 'Disconnecting…', async () => { await api('youtube/account', { method: 'DELETE' }); await account() })
  $('#ytPick').onclick = () => $('#ytFile').click()
  $('#ytFile').onchange = async (e) => {
    const f = e.target.files[0]; e.target.value = ''
    if (!f) return
    $('#dErr').textContent = ''; $('#ytAcc').textContent = 'Checking the sign-in with YouTube…'
    try { await api('youtube/account', { method: 'POST', body: f }); toast('YouTube account connected') } catch (err) { if ($('#dErr')) $('#dErr').textContent = err.message }
    account()
  }
  cast(); account()
}
$('#bYt').onclick = youTubeSetup

// ---------- track lists ----------
// selection: Ctrl/Cmd click toggles, Shift click extends, then the blue bar edits / queues / deletes them together
const sel = { ids: new Set(), last: -1, mode: false, clear() { this.ids.clear(); this.last = -1; this.mode = false; $$('.tr.sel').forEach((r) => r.classList.remove('sel')); $('#selbar')?.remove() } }

function trackList(box, list, o = {}) {
  const cur = curTrack()?.id, playing = player().playing()
  const head = o.head !== false
  box.innerHTML = `<div class="tl${o.noalb ? ' noalb' : ''}">${head ? `<div class="tr th"><div class="n">#</div><div>Title</div>${o.noalb ? '' : '<div>Album</div>'}<div class="d">${icon('clock')}<span style="width:28px"></span></div></div>` : ''}
    ${list.map((t, i) => {
      const disc = o.discs && (i === 0 || (list[i - 1].disc || 1) !== (t.disc || 1)) ? `<div class="discno">${icon('note')} Disc ${t.disc || 1}</div>` : ''
      const isCur = t.id === cur && (!o.queue || i === 0 && box.id === 'qNow')
      const n = isCur && playing ? '<span class="eq"><i></i><i></i><i></i></span>' : (o.numbers === 'no' ? t.no || i + 1 : i + 1)
      return `${disc}<div class="tr${isCur ? ' cur' : ''}${sel.ids.has(t.id) ? ' sel' : ''}" data-i="${i}">
        <div class="n"><span class="no">${n}</span><span class="pl">${icon(isCur && playing ? 'pause' : 'play')}</span></div>
        <div class="tc">${o.cover ? `<div class="im">${coverImg(t.id)}</div>` : ''}<div class="tx"><div class="t1">${esc(t.title)}</div><div class="t2">${byId[t.id] ? artistLinks(t.artist) : esc(t.artist)}</div></div></div>
        ${o.noalb ? '' : `<div class="alb">${byId[t.id] ? `<a href="${albumHref(t.albumId)}">${esc(t.album)}</a>` : esc(t.album)}</div>`}
        <div class="d">${badge(t)}<span class="dur">${fmt(t.duration)}</span><button class="ic" data-more aria-label="More options for ${esc(t.title)}">${icon('more')}</button></div></div>`
    }).join('')}</div>`
  box.querySelectorAll('.tr[data-i]').forEach((row) => row.onclick = (e) => {
    const i = +row.dataset.i, t = list[i]
    if (e.target.closest('a')) return
    if (e.target.closest('[data-more]')) return trackMenu(e, t, list, o.queue?.[i])
    if (e.ctrlKey || e.metaKey || e.shiftKey || sel.mode || (sel.ids.size && !e.target.closest('.n'))) {
      if (e.shiftKey && sel.last >= 0) { const [a, b] = [Math.min(sel.last, i), Math.max(sel.last, i)]; for (let k = a; k <= b; k++) sel.ids.add(list[k].id) }
      else if (sel.ids.has(t.id)) sel.ids.delete(t.id); else sel.ids.add(t.id)
      sel.last = i
      box.querySelectorAll('.tr[data-i]').forEach((r) => r.classList.toggle('sel', sel.ids.has(list[+r.dataset.i].id)))
      return selBar(box, list)
    }
    if (o.queue) return player().jump(o.queue[i])
    if (t.id === cur && e.target.closest('.n')) return player().toggle()
    playList(list.map((x) => x.id), i)
  })
  box.querySelectorAll('.tr[data-i]').forEach((row) => row.oncontextmenu = (e) => { e.preventDefault(); const i = +row.dataset.i; trackMenu(e, list[i], list, o.queue?.[i]) })
  if (sel.ids.size) selBar(box, list)
}

function selBar(box, list) {
  let bar = $('#selbar')
  const files = () => tracks.filter((t) => sel.ids.has(t.id))
  const chosen = () => [...files(), ...[...sel.ids].filter((id) => !byId[id]).map(songOf).filter(Boolean)]
  if (!sel.ids.size) { bar?.remove(); return }
  if (!bar) { bar = document.createElement('div'); bar.id = 'selbar'; bar.className = 'selbar'; box.prepend(bar) }
  bar.innerHTML = `<span class="grow">${plural(sel.ids.size, 'song')} selected</span><button class="btn" data-a="play">${icon('play')}Play</button><button class="btn" data-a="queue">${icon('queue')}Add to queue</button><button class="btn" data-a="edit">${icon('edit')}Edit / move</button><button class="btn" data-a="del">Delete</button><button class="ic" data-a="x" style="color:#fff" title="Clear selection">${icon('x')}</button>`
  bar.querySelectorAll('[data-a]').forEach((b) => b.onclick = () => {
    const c = chosen()
    if (b.dataset.a === 'play') playList(c.map((t) => t.id), 0)
    if (b.dataset.a === 'queue') addList(c.map((t) => t.id))
    // streams are not files: nothing to edit or delete
    if (b.dataset.a === 'edit' || b.dataset.a === 'del') {
      const own = files()
      if (!own.length) return toast('Only songs in your library can be edited or deleted')
      if (b.dataset.a === 'edit') editSongs(own); else deleteTracks(own, plural(own.length, 'song'))
    }
    if (b.dataset.a === 'x') sel.clear()
  })
}

function trackMenu(e, t, list, qi) {
  const lib = !!byId[t.id]
  showMenu(e, [
    { label: 'Play', icon: 'play', fn: () => qi != null ? player().jump(qi) : playList(list.map((x) => x.id), list.indexOf(t)) },
    { label: 'Play next', icon: 'next', fn: () => { player().nextUp([t.id]); toast(`Plays next: ${t.title}`) } },
    qi == null && { label: 'Add to queue', icon: 'queue', fn: () => addList([t.id]) },
    qi != null && { label: 'Remove from queue', icon: 'x', fn: () => player().remove(qi) },
    '-',
    lib && { label: 'Edit song info', icon: 'edit', fn: () => editSongs([t]) },
    lib && { label: 'Go to artist', icon: 'lib', fn: () => go(artistHref(splitArtists(t.artist)[0] || artistOf(t))) },
    lib && { label: 'Go to album', icon: 'note', fn: () => go(albumHref(t.albumId)) },
    lib && '-',
    lib && { label: 'Delete file', icon: 'x', danger: true, fn: () => deleteTracks([t], `“${t.title}”`) },
  ])
}

// ---------- menus & dialogs ----------
function showMenu(e, items) {
  e.stopPropagation()
  const m = $('#menu')
  items = items.filter(Boolean)
  m.innerHTML = items.map((it, i) => it === '-' ? '<hr>' : `<button data-i="${i}" class="${it.danger ? 'danger' : ''}">${icon(it.icon || 'note')}${esc(it.label)}</button>`).join('')
  m.querySelectorAll('[data-i]').forEach((b) => b.onclick = () => { closeMenu(); items[+b.dataset.i].fn() })
  m.hidden = false
  const r = m.getBoundingClientRect(), x = e.clientX ?? e.target.getBoundingClientRect().left, y = e.clientY ?? e.target.getBoundingClientRect().bottom
  m.style.left = Math.max(8, Math.min(x - (x > innerWidth / 2 ? r.width : 0), innerWidth - r.width - 8)) + 'px'
  m.style.top = Math.max(8, Math.min(y, innerHeight - r.height - 8)) + 'px'
}
function closeMenu() { $('#menu').hidden = true; $('#devMenu').hidden = true }
document.addEventListener('click', (e) => { if (!e.target.closest('.menu') && !e.target.closest('#bDev') && !e.target.closest('#connect')) closeMenu() })
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') { closeMenu(); sel.clear() } })
$('#main').addEventListener('scroll', () => { $('#menu').hidden = true }, { passive: true })

function dialog(title, body, onSave, { danger, saveLabel = 'Save', busy = 'Saving…' } = {}) {
  const d = $('#dlg'), f = $('#dlgForm'), say = (x) => typeof x === 'function' ? x() : x // a label may follow what is typed
  f.innerHTML = `<div class="dh"><h3>${esc(title)}</h3><button type="button" class="iconbtn" data-close aria-label="Close">${icon('x')}</button></div>${body}
    <div class="dfoot"><span class="grow err" id="dErr"></span><button type="button" class="btn" data-close>Cancel</button><button type="submit" class="btn ${danger ? 'danger' : 'white'}" id="dSave"></button></div>`
  $('#dSave').textContent = say(saveLabel)
  f.querySelectorAll('[data-close]').forEach((b) => b.onclick = () => d.close())
  wireCombos(f)
  f.onsubmit = async (e) => {
    e.preventDefault()
    $('#dSave').disabled = true; $('#dErr').textContent = ''; $('#dSave').textContent = say(busy)
    try { if (await onSave(f) !== false) d.close() } catch (err) { $('#dErr').textContent = err.message }
    $('#dSave').disabled = false; $('#dSave').textContent = say(saveLabel)
  }
  d.showModal()
  f.querySelector('input')?.focus()
}
const field = (name, label, value, o = {}) => `<div class="field${o.wide ? ' w' : ''}"><label for="f_${name}">${esc(label)}</label>${o.type === 'textarea'
  ? `<textarea id="f_${name}" name="${name}" rows="6" placeholder="${esc(o.ph || '')}">${esc(value ?? '')}</textarea>`
  : `<input id="f_${name}" name="${name}" type="${o.type || 'text'}" value="${esc(value ?? '')}" placeholder="${esc(o.ph || '')}" ${o.combo ? `data-combo="${o.combo}"` : ''} autocomplete="off" ${o.type === 'number' ? 'min="0" max="9999"' : ''}>`}</div>`
const datalists = () => ''

// ---------- dropdowns: pick a saved artist / an album, or make a new one ----------
// An input with data-combo="artist" lists the artists (with photos); "album" lists the albums of the artist
// typed in the same form. Artists can be several ("A, B"): the list works on the last name.
async function saveArtist(name, bio) {
  const x = await post('artists', bio == null ? { name } : { name, bio })
  const k = akey(x.name)
  const ar = artists.get(k) || { key: k, name: x.name, tracks: [], albums: [], appears: [], added: 0, duration: 0 }
  Object.assign(ar, { saved: true, name: x.name, bio: x.bio || '' }); artists.set(k, ar)
  renderSide()
  return ar
}
function wireCombos(root) {
  root.querySelectorAll('input[data-combo]').forEach((input) => {
    const kind = input.dataset.combo, wrap = input.parentElement
    const box = Object.assign(document.createElement('div'), { className: 'combo', hidden: true })
    const caret = Object.assign(document.createElement('button'), { type: 'button', className: 'caret', tabIndex: -1, innerHTML: icon('down'), title: 'Show the list' })
    wrap.classList.add('hascombo'); wrap.append(caret, box)
    let items = [], act = -1
    const last = () => kind === 'artist' ? input.value.split(/,\s*/).pop().trim() : input.value.trim()
    const options = (all) => {
      const q = all ? '' : fold(last())
      if (kind === 'artist') {
        const list = artistList().filter((a) => !q || fold(a.name).includes(q)).sort((a, b) => fold(a.name).startsWith(q) === fold(b.name).startsWith(q) ? 0 : fold(a.name).startsWith(q) ? -1 : 1).slice(0, 60)
          .map((a) => ({ value: a.name, html: `<span class="im rd">${artistImg(a)}</span><span><b>${esc(a.name)}</b><small>${a.tracks.length ? plural(a.tracks.length, 'song') : 'No songs yet'}${a.saved ? '' : ' · from tags'}</small></span>` }))
        const p = last()
        if (p && !artistList().some((a) => akey(a.name) === akey(p))) list.push({ create: p, html: `<span class="im plus">${icon('plus')}</span><span><b>New artist “${esc(p)}”</b><small>Saved to your artists</small></span>` })
        return list
      }
      const form = input.form || root
      const who = (form.querySelector('[name=albumArtist]')?.value || form.querySelector('[name=artist],[name=upArtist]')?.value || '').split(/,\s*/)[0].trim()
      const mine = who ? albumList().filter((a) => splitArtists(a.artist).some((n) => akey(n) === akey(who))) : albumList()
      const list = mine.filter((a) => !q || fold(a.title).includes(q)).slice(0, 60)
        .map((a) => ({ value: a.title, html: `<span class="im">${coverImg(a.tracks[0].id)}</span><span><b>${esc(a.title)}</b><small>${albumKind(a)} · ${esc(a.artist)}${a.year ? ' · ' + a.year : ''}</small></span>` }))
      const p = last()
      if (p && !mine.some((a) => akey(a.title) === akey(p))) list.push({ value: p, html: `<span class="im plus">${icon('plus')}</span><span><b>New album “${esc(p)}”</b><small>Made when you save${who ? ' · by ' + esc(who) : ''}</small></span>` })
      if (!list.length) return [{ none: true, html: `<span><small>${who ? `No albums by ${esc(who)} yet: type a name for a new one` : 'Type an album name'}</small></span>` }]
      return list
    }
    const place = () => {
      const r = input.getBoundingClientRect(), below = innerHeight - r.bottom
      box.style.left = r.left + 'px'; box.style.width = r.width + 'px'
      if (below < 240 && r.top > below) { box.style.top = ''; box.style.bottom = (innerHeight - r.top + 4) + 'px'; box.style.maxHeight = Math.min(300, r.top - 12) + 'px' }
      else { box.style.bottom = ''; box.style.top = (r.bottom + 4) + 'px'; box.style.maxHeight = Math.min(300, below - 12) + 'px' }
    }
    const show = (all) => {
      items = options(all); act = -1
      box.innerHTML = items.map((it, i) => `<div class="opt${it.none ? ' none' : ''}" data-i="${i}">${it.html}</div>`).join('')
      box.hidden = !items.length; place()
    }
    const hide = () => { box.hidden = true; act = -1 }
    const mark = () => box.querySelectorAll('.opt').forEach((o, i) => { o.classList.toggle('on', i === act); if (i === act) o.scrollIntoView({ block: 'nearest' }) })
    const pick = async (it) => {
      if (!it || it.none) return
      let value = it.value
      if (it.create) { try { value = (await saveArtist(it.create)).name; toast(`Saved artist ${value}: add a photo and an about text on their page`) } catch (e) { return toast(e.message) } }
      if (kind === 'artist') { const parts = input.value.split(/,\s*/); parts[parts.length - 1] = value; input.value = parts.join(', ') } else input.value = value
      hide(); input.dispatchEvent(new Event('change', { bubbles: true })); input.focus()
    }
    input.addEventListener('mousedown', () => { if (box.hidden) setTimeout(() => show(true)) })
    input.addEventListener('input', () => show(false))
    input.addEventListener('blur', () => setTimeout(hide, 120))
    input.addEventListener('keydown', (e) => {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault()
        if (box.hidden) return show(true)
        act = (act + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length; mark()
      } else if (e.key === 'Enter' && !box.hidden && act >= 0) { e.preventDefault(); pick(items[act]) }
      else if (e.key === 'Escape' && !box.hidden) { e.preventDefault(); e.stopPropagation(); hide() }
    })
    caret.onmousedown = (e) => e.preventDefault()
    caret.onclick = () => { if (box.hidden) { input.focus(); show(true) } else hide() }
    box.onmousedown = (e) => e.preventDefault()
    box.onclick = (e) => { const o = e.target.closest('.opt'); if (o) pick(items[+o.dataset.i]) }
  })
}

// sends edits; songs that moved get new ids, so queues and the open page follow them
async function saveEdits(edits) {
  if (!edits.length) return {}
  const r = await post('edit', edits)
  const moved = r.moved || {}
  dev.queue = dev.queue.map((id) => moved[id] || id)
  device.save()
  coverV++
  await loadLibrary()
  await pollSpeaker()
  if (r.errors?.length) toast(r.errors.join(' · '))
  else toast(edits.length === 1 ? 'Saved' : `Saved ${edits.length} songs`)
  return moved
}

function editSongs(list) {
  const one = list.length === 1 ? list[0] : null
  const same = (k) => list.every((t) => (t[k] || '') === (list[0][k] || '')) ? list[0][k] || '' : ''
  const keep = one ? '' : 'Keep as is'
  const body = one ? `<div class="fields">
      ${field('title', 'Title', one.title, { wide: true })}
      ${field('artist', 'Artist', one.artist, { combo: 'artist', ph: 'Choose or type an artist' })}
      ${field('albumArtist', 'Album artist', one.albumArtist, { combo: 'artist', ph: 'Same as artist' })}
      ${field('album', 'Album', one.album, { combo: 'album', wide: true, ph: 'Night Visions' })}
      ${field('no', 'Track number', one.no || '', { type: 'number' })}
      ${field('disc', 'Disc', one.disc || '', { type: 'number' })}
      ${field('year', 'Year', one.year || '', { type: 'number' })}
      ${field('genre', 'Genre', one.genre)}</div>${datalists(artistOf(one))}
      <p class="dnote">Saved into the file's tags. The file moves to <code>Artist/Album/</code> on the server, so a new album name moves the song to that album (an existing one with that name and artist, or a new one).</p>`
    : `<div class="fields">
      ${field('artist', 'Artist', same('artist'), { combo: 'artist', ph: keep })}
      ${field('albumArtist', 'Album artist', same('albumArtist'), { combo: 'artist', ph: keep })}
      ${field('album', 'Album', same('album'), { combo: 'album', wide: true, ph: keep })}
      ${field('year', 'Year', same('year') || '', { type: 'number', ph: keep })}
      ${field('genre', 'Genre', same('genre'), { ph: keep })}</div>${datalists()}
      <label class="check"><input type="checkbox" name="renumber"> Number the tracks 1, 2, 3… in the order selected</label>
      <p class="dnote">Fields left empty stay as they are on each song. Use this to put loose songs under one artist (e.g. “Imagine Dragons”) or into an album (e.g. “Night Visions”).</p>`
  dialog(one ? 'Edit song info' : `Edit ${list.length} songs`, body, async (f) => {
    const val = (n) => f.elements[n]?.value.trim()
    const edits = list.map((t, i) => {
      const e = { id: t.id }
      for (const k of ['title', 'artist', 'albumArtist', 'album', 'genre']) {
        const v = val(k)
        if (v == null) continue
        if (one ? v !== (t[k] || '') : v !== '' && v !== (t[k] || '')) e[k] = v
      }
      for (const k of ['no', 'disc', 'year']) {
        const v = val(k)
        if (v == null || (!one && v === '')) continue
        const n = parseInt(v, 10) || 0
        if (n !== (t[k] || 0)) e[k] = n
      }
      if (!one && f.elements.renumber?.checked && (t.no || 0) !== i + 1) e.no = i + 1
      return e
    }).filter((e) => Object.keys(e).length > 1)
    if (!edits.length) return
    const moved = await saveEdits(edits)
    sel.clear()
    followMoved(moved)
  })
  // the album artist follows the artist when it was the same
  if (one) {
    const ar = $('#f_artist'), aa = $('#f_albumArtist')
    let prev = ar.value
    ar.addEventListener('change', () => { if (aa.value && akey(aa.value) === akey(prev)) aa.value = splitArtists(ar.value)[0] || ar.value; prev = ar.value })
  }
}

// after an edit the album page's id may be gone: open where the songs went
function followMoved(moved) {
  if (view.tab === 'album' && !albums.get(view.arg)) {
    const nid = Object.values(moved).map((id) => byId[id]).find(Boolean)
    if (nid) return go(albumHref(nid.albumId))
  }
  route(); render(true)
}

function editAlbum(a) {
  dialog('Edit album', `<div class="fields">
      ${field('title', 'Album name', a.title, { wide: true })}
      ${field('artist', 'Album artist', a.artist, { combo: 'artist' })}
      ${field('year', 'Year', a.year || '', { type: 'number' })}</div>${datalists()}
      <label class="check"><input type="checkbox" name="songArtist" checked> Songs by “${esc(a.artist)}” get the new artist too</label>
      <p class="dnote">Applies to all ${plural(a.tracks.length, 'song')}. Giving it the name and artist of another album merges the two.</p>
      <p style="margin:14px 0 0"><button type="button" class="btn" id="dCover">${icon('upload')}Choose cover photo</button></p>`, async (f) => {
    const title = f.elements.title.value.trim(), artist = f.elements.artist.value.trim(), year = parseInt(f.elements.year.value, 10) || 0
    if (!title) throw new Error('The album needs a name')
    const edits = a.tracks.map((t) => {
      const e = { id: t.id }
      if (title !== t.album) e.album = title
      if (artist !== a.artist) {
        e.albumArtist = artist
        if (f.elements.songArtist.checked && akey(t.artist) === akey(a.artist)) e.artist = artist
      }
      if (year !== (t.year || 0)) e.year = year
      return e
    }).filter((e) => Object.keys(e).length > 1)
    const moved = await saveEdits(edits)
    const nt = byId[moved[a.tracks[0].id] || a.tracks[0].id]
    if (nt) go(albumHref(nt.albumId)); else route()
  })
  $('#dCover').onclick = () => pickPicture((file) => setAlbumCover(a, file))
}

function editArtist(ar) {
  dialog('Edit artist', `<div class="fields">${field('name', 'Name', ar.name, { wide: true })}
    <div class="w">${field('bio', 'About', ar.bio || '', { type: 'textarea', ph: `Who ${ar.name} are, where they're from, members…` })}</div></div>
    <p class="dnote">${ar.tracks.length ? `A new name is written into all ${plural(ar.tracks.length, 'song')} (artist and album artist tags). The name of another artist merges the two, e.g. to fix “imagine dragons”.` : 'No songs yet: upload some, or choose this artist when you edit a song.'}</p>
    <p style="margin:14px 0 0"><button type="button" class="btn" id="dPic">${icon('upload')}Choose artist photo</button></p>`, async (f) => {
    const name = f.elements.name.value.trim(), bio = f.elements.bio.value
    if (!name) throw new Error('The artist needs a name')
    await post('artists', { old: ar.name, name, bio })
    const swap = (s) => splitArtists(s).length > 1
      ? String(s).split(new RegExp(`(?<![\\p{L}\\p{N}])${ar.name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?![\\p{L}\\p{N}])`, 'giu')).join(name)
      : akey(s) === ar.key ? name : s
    const edits = name === ar.name ? [] : ar.tracks.map((t) => {
      const e = { id: t.id }
      const na = swap(t.artist), nb = t.albumArtist ? swap(t.albumArtist) : ''
      if (na !== t.artist) e.artist = na
      if (nb !== (t.albumArtist || '')) e.albumArtist = nb
      return e
    }).filter((e) => Object.keys(e).length > 1)
    if (edits.length) await saveEdits(edits); else { await loadLibrary(); toast('Saved') }
    go(artistHref(name))
  })
  $('#dPic').onclick = () => pickPicture((file) => setArtistPicture(ar, file))
}

// a new artist, before any of their songs: name, about, photo
function newArtist(name = '') {
  let photo = null
  dialog('New artist', `<div class="fields">${field('name', 'Name', name, { wide: true, ph: 'Imagine Dragons' })}
    <div class="w">${field('bio', 'About', '', { type: 'textarea', ph: 'Optional' })}</div></div>
    <p style="margin:14px 0 0"><button type="button" class="btn" id="dPic">${icon('upload')}Choose photo</button> <span class="dim" id="dPicName">Optional: else their Spotify photo is used</span></p>`, async (f) => {
    const n = f.elements.name.value.trim()
    if (!n) throw new Error('The artist needs a name')
    if (artistList().some((a) => akey(a.name) === akey(n)) && !confirm(`${n} is already in your artists. Update them?`)) return false
    const ar = await saveArtist(n, f.elements.bio.value)
    if (photo) await api(`artist/image?name=${encodeURIComponent(ar.name)}`, { method: 'POST', body: photo }).catch((e) => toast(e.message))
    coverV++; await loadLibrary(); go(artistHref(ar.name)); toast(`Saved ${ar.name}`)
  }, { saveLabel: 'Create' })
  $('#dPic').onclick = () => pickPicture((file) => { photo = file; $('#dPicName').textContent = file.name })
}

function pickPicture(cb) {
  const i = Object.assign(document.createElement('input'), { type: 'file', accept: 'image/*' })
  i.onchange = () => i.files[0] && cb(i.files[0])
  i.click()
}
async function setAlbumCover(a, file) {
  try { await api(`album/${a.id}/cover`, { method: 'POST', body: file }); coverV++; colors.clear(); toast('Cover changed'); route(); render(true) } catch (e) { toast(e.message) }
}
async function setArtistPicture(ar, file) {
  try { await api(`artist/image?name=${encodeURIComponent(ar.name)}`, { method: 'POST', body: file }); coverV++; colors.clear(); toast('Photo changed'); route() } catch (e) { toast(e.message) }
}

function deleteTracks(list, what) {
  dialog('Delete from the server?', `<p style="margin:0">This deletes ${esc(what)} from the music folder for good.</p>`, async () => {
    let n = 0
    for (const t of list) { try { await api('track/' + t.id, { method: 'DELETE' }); n++ } catch (e) { toast(e.message) } }
    sel.clear(); await loadLibrary(); await pollSpeaker(); route(); toast(`Deleted ${plural(n, 'song')}`)
  }, { danger: true, saveLabel: 'Delete' })
}

// ---------- upload ----------
const CHUNK = 8 << 20
let upQueue = [], uploading = false, upPreset = null
function viewUpload(v) {
  const pre = upPreset || {}; upPreset = null
  v.innerHTML = `<div class="pad"><h1 class="greet">Upload</h1>
    <div class="drop" id="drop">${icon('upload').replace('<svg>', '<svg class="big">')}Drop songs (FLAC, ALAC, WAV, AIFF, APE, WV, DSD, MP3…), music videos (<b>.mp4</b>, MKV, WebM, MOV: the sound is kept) or whole album <b>.zip</b> files here
      <div><button class="btn white" id="pick">Choose files</button></div>
      <input type="file" id="files" multiple hidden accept=".flac,.m4a,.alac,.wav,.aif,.aiff,.ape,.wv,.tta,.dsf,.dff,.mp3,.ogg,.opus,.aac,.mp4,.m4v,.mov,.mkv,.webm,.zip">
    </div>
    <div class="fileas"><h3>File under</h3><p>Optional. Leave empty to use each file's own tags. Set an artist to put everything you upload under them (e.g. <b>Imagine Dragons</b>), and an album to put it in one (e.g. <b>Night Visions</b>).</p>
      <div class="fields">${field('upArtist', 'Artist', pre.artist, { combo: 'artist', ph: 'From the tags' })}${field('upAlbum', 'Album', pre.album, { combo: 'album', ph: 'From the tags (else “Singles”)' })}${field('upYear', 'Year', '', { type: 'number', ph: 'From the tags' })}</div>${datalists(pre.artist)}</div>
    <div class="ups" id="ups"></div>
    <p class="note">Files are sorted into <code>Artist/Album/</code> on the server. A picture inside an album .zip (cover.jpg, folder.jpg…) becomes its cover; otherwise the picture inside the files is used. You can fix names, move songs between albums and set covers later from any album or artist page.<br>
    Files copied straight into the music folder on the server show up after a <button class="linkbtn" id="rescan">rescan</button>.</p>
    <div class="sec"><div class="sech"><h2>From a torrent</h2></div>
    <div class="tor-add">
      <textarea id="torLink" rows="2" placeholder="magnet:?xt=urn:btih:…  or a https://… link to a .torrent (one per line)"></textarea>
      <div><button class="btn white" id="torGo">Download</button><button class="btn" id="torPick">Choose .torrent file</button>
      <input type="file" id="torFile" hidden accept=".torrent,application/x-bittorrent"></div>
    </div>
    <div class="ups" id="tors"></div>
    <p class="note">Downloaded with the server's qBittorrent. When a torrent finishes, its audio files are moved into the library (sorted by tags, like uploads, with its cover picture) and the torrent is removed from qBittorrent. Other files in it (logs, scans, video) are deleted.</p></div></div>`
  const drop = $('#drop'), input = $('#files')
  $('#pick').onclick = () => input.click()
  input.onchange = () => { enqueueUploads([...input.files]); input.value = '' }
  drop.ondragover = (e) => { e.preventDefault(); drop.classList.add('over') }
  drop.ondragleave = () => drop.classList.remove('over')
  drop.ondrop = (e) => { e.preventDefault(); drop.classList.remove('over'); enqueueUploads([...e.dataTransfer.files]) }
  wireCombos(v)
  $('#rescan').onclick = async () => {
    toast('Scanning…')
    try { const r = await post('rescan'); await loadLibrary(); renderSide(); toast(`${r.total} songs (${r.added} new, ${r.removed} gone)`) } catch (e) { toast(e.message) }
  }
  for (const u of upQueue) $('#ups').append(u.el)
  const addTor = async (body) => {
    try { await post('torrents', body); toast('Downloading…'); $('#torLink').value = ''; loadTorrents() } catch (e) { toast(e.message) }
  }
  $('#torGo').onclick = () => { const link = $('#torLink').value.trim(); if (link) addTor({ link }); else toast('Paste a magnet link first') }
  $('#torPick').onclick = () => $('#torFile').click()
  $('#torFile').onchange = async () => {
    const f = $('#torFile').files[0]; $('#torFile').value = ''
    if (!f) return
    const b = new Uint8Array(await f.arrayBuffer()); let bin = ''
    for (let i = 0; i < b.length; i += 0x8000) bin += String.fromCharCode(...b.subarray(i, i + 0x8000))
    addTor({ file: btoa(bin), filename: f.name })
  }
  loadTorrents()
}

// the torrents list: refreshed every 3 s while the Upload view is open; a finished import reloads the library
let torTimer = null, torImported = null
async function loadTorrents() {
  clearTimeout(torTimer)
  const box = $('#tors')
  if (!box) return
  try {
    const r = await api('torrents')
    const imported = r.torrents.filter((t) => t.state === 'imported').length
    if (torImported != null && imported > torImported) { await loadLibrary(); renderSide(); toast('Torrent imported into the library') }
    torImported = imported
    box.innerHTML = (r.error ? `<p class="dim">${esc(r.error)}</p>` : '') + r.torrents.map((t) => {
      const pct = Math.round(t.progress * 100)
      const res = t.result
      const msg = t.state === 'imported' ? `Added ${plural(res.tracks, 'song')}${res.skipped?.length ? ` · skipped ${res.skipped.length}` : ''}`
        : t.state === 'failed' ? esc(res?.error || 'failed')
        : t.state === 'importing' ? 'Moving into the library…'
        : `${pct}% · ${esc(TOR_STATE[t.state] || t.state)}${t.speed ? ` · ${bytes(t.speed)}/s` : ''}${t.seeds ? ` · ${t.seeds} seeds` : ''}${t.eta > 0 && t.eta < 8640000 ? ` · ${fmt(t.eta)} left` : ''}${t.size ? ` · ${bytes(t.size)}` : ''}`
      const cls = t.state === 'imported' ? 'ok' : t.state === 'failed' ? 'bad' : ''
      const btn = t.state === 'importing' ? '' : `<button class="iconbtn" data-rm="${t.hash}" title="${t.progress < 1 ? 'Cancel and delete the download' : 'Clear from this list (songs stay)'}">${icon('x')}</button>`
      return `<div class="up ${cls}"><div class="tor-row"><span>${esc(t.name)}</span>${btn}</div><div class="bar"><i style="width:${pct}%"></i></div><div class="msg">${msg}</div></div>`
    }).join('')
    box.querySelectorAll('[data-rm]').forEach((b) => b.onclick = async () => {
      try { await post('torrents/remove', { hash: b.dataset.rm }); loadTorrents() } catch (e) { toast(e.message) }
    })
  } catch (e) { box.innerHTML = `<p class="dim">${esc(e.message)}</p>` }
  if (location.hash.startsWith('#/upload')) torTimer = setTimeout(loadTorrents, 3000)
}

function enqueueUploads(files) {
  // the "File under" choice is taken when the files are added
  const tags = { artist: $('#f_upArtist')?.value.trim() || '', album: $('#f_upAlbum')?.value.trim() || '', year: $('#f_upYear')?.value.trim() || '' }
  for (const f of files) {
    const el = document.createElement('div'); el.className = 'up'
    const as = [tags.artist, tags.album].filter(Boolean).join(' / ')
    el.innerHTML = `<div>${esc(f.name)} <span class="dim">${(f.size / 1e6).toFixed(1)} MB${as ? ' → ' + esc(as) : ''}</span></div><div class="bar"><i></i></div><div class="msg">Waiting…</div>`
    upQueue.push({ file: f, el, tags }); $('#ups')?.append(el)
  }
  if (!uploading) runUploads()
}

async function runUploads() {
  uploading = true
  let added = 0
  for (const u of upQueue) {
    if (u.done) continue
    const msg = $('.msg', u.el), bar = $('.bar i', u.el)
    const id = Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, '0')).join('')
    const extra = Object.entries(u.tags).filter(([, v]) => v).map(([k, v]) => `&${k}=${encodeURIComponent(v)}`).join('')
    let off = 0, tries = 0
    try {
      while (true) {
        const end = Math.min(off + CHUNK, u.file.size)
        msg.textContent = `Uploading… ${Math.round(off / u.file.size * 100)}%`
        let r
        try {
          r = await api(`upload?id=${id}&name=${encodeURIComponent(u.file.name)}&offset=${off}&total=${u.file.size}${extra}`, { method: 'POST', body: u.file.slice(off, end) })
        } catch (e) {
          if (++tries > 4 || /not an audio|bad upload|can.t|no audio|no sound|send the picture|ffmpeg|could not/.test(e.message)) throw e
          await new Promise((res) => setTimeout(res, 1500 * tries)); continue
        }
        tries = 0
        off = r.got; bar.style.width = (off / u.file.size * 100) + '%'
        if (r.done) {
          added += r.tracks?.length || 0
          const t0 = r.tracks?.[0]
          msg.innerHTML = `Added ${plural(r.tracks?.length || 0, 'song')}${t0 ? `: <a class="linkbtn" href="${albumHref(t0.albumId)}">${esc(artistOf(t0))} – ${esc(t0.album)}</a>` : ''}${r.skipped?.length ? ` · skipped ${r.skipped.length}: ${esc(r.skipped.join('; '))}` : ''}`
          u.el.classList.add('ok'); break
        }
      }
    } catch (e) { msg.textContent = e.message; u.el.classList.add('bad') }
    u.done = true
  }
  uploading = false
  if (added) { await loadLibrary(); renderSide(); if (!location.hash.startsWith('#/upload')) route(); toast(`${plural(added, 'song')} added`) }
}

// ---------- players ----------
const curTrack = () => out === 'speaker' ? spk?.track : songOf(dev.queue[dev.index])

const speaker = {
  async cmd(body) { try { spk = await post('speaker', body); spkAt = performance.now(); render(); return true } catch (e) { toast(e.message); pollSpeaker(); return false } },
  play(ids, start, streams) { return this.cmd({ action: 'play', ids, start, streams }) },
  add(ids, streams) { return this.cmd({ action: 'add', ids, streams }) },
  nextUp(ids) { return this.cmd({ action: 'next-up', ids }) },
  toggle() { return this.cmd({ action: 'toggle' }) },
  next() { return this.cmd({ action: 'next' }) },
  prev() { return this.cmd({ action: 'prev' }) },
  seek(pos) { return this.cmd({ action: 'seek', pos }) },
  jump(index) { return this.cmd({ action: 'jump', index }) },
  remove(index) { return this.cmd({ action: 'remove', index }) },
  clear() { return this.cmd({ action: 'clear' }) },
  volume(v) { clearTimeout(this.vh); this.vh = setTimeout(() => this.cmd({ action: 'volume', volume: v }), 150) },
  repeat() { return this.cmd({ action: 'repeat' }) },
  shuffle() { return this.cmd({ action: 'shuffle' }) },
  pos() { if (!spk) return 0; return spk.state === 'playing' ? spk.pos + (performance.now() - spkAt) / 1000 : spk.pos },
  playing() { return spk?.state === 'playing' },
}

function canPlay(t) {
  if (t.source) return false
  const ext = t.path.split('.').pop().toLowerCase()
  const mime = t.codec === 'flac' ? 'audio/flac' : t.codec === 'alac' ? 'audio/mp4; codecs="alac"' : t.codec === 'mp3' ? 'audio/mpeg'
    : t.codec === 'aac' ? 'audio/mp4; codecs="mp4a.40.2"' : t.codec === 'vorbis' ? 'audio/ogg; codecs="vorbis"' : t.codec === 'opus' ? 'audio/ogg; codecs="opus"'
    : t.codec.startsWith('pcm_') && ext === 'wav' ? 'audio/wav' : t.codec.startsWith('pcm_') ? 'audio/aiff' : ''
  return mime && audio.canPlayType(mime) !== ''
}

const device = {
  load(at = 0, autoplay = true) {
    const t = songOf(dev.queue[dev.index])
    if (!t) { audio.removeAttribute('src'); audio.load(); render(); return }
    dev.resume = 0; this.wait = null
    if (!dev.played.includes(t.id)) dev.played.push(t.id)
    dev.transcoded = !canPlay(t)
    dev.off = dev.transcoded ? at : 0
    audio.src = t.source ? `${API}youtube/${t.id.slice(3)}${at > 0 ? '?t=' + at.toFixed(2) : ''}` : `${API}stream/${t.id}${dev.transcoded ? '?flac=1' + (at > 0 ? '&t=' + at.toFixed(2) : '') : ''}`
    if (!dev.transcoded && at > 0) audio.addEventListener('loadedmetadata', () => { audio.currentTime = at }, { once: true })
    // a song that fails to load is reported by the 'error' event; AbortError = another song was picked meanwhile
    if (autoplay) audio.play().catch((e) => { if (!['NotSupportedError', 'AbortError'].includes(e.name)) toast(e.message) })
    this.save()
    mediaSession(t); render()
  },
  save() {
    dev.ext = Object.fromEntries(dev.queue.filter((id) => !byId[id] && songOf(id)).map((id) => [id, songOf(id)]))
    try { localStorage.setItem('dev', JSON.stringify({ queue: dev.queue, index: dev.index, repeat: dev.repeat, shuffle: dev.shuffle, ext: dev.ext, played: dev.played })) } catch {}
  },
  play(ids, start) { dev.queue = ids.slice(); dev.index = start || 0; dev.played = []; this.sim = null; this.load() },
  add(ids, streams = []) {
    for (const s of streams) dev.ext[s.id] = { ...s, codec: 'stream', rate: 48000 }
    const empty = !dev.queue.length
    let at = dev.queue.length
    while (at > dev.index + 1 && dev.ext[dev.queue[at - 1]]?.auto) at-- // before the suggestions that are still to come
    dev.queue.splice(at, 0, ...ids)
    if (empty) { dev.index = 0; this.load() } else { this.save(); render(true) }
    return true
  },
  nextUp(ids) { if (!dev.queue.length) return this.play(ids, 0); dev.queue.splice(dev.index + 1, 0, ...ids); render(true) },
  toggle() { this.wait = null; if (!audio.src && dev.queue.length) return this.load(dev.resume); audio.paused ? audio.play().catch((e) => toast(e.message)) : audio.pause() },
  advance(user) {
    if (!dev.queue.length) return false
    if (dev.repeat === 'one' && !user) return true
    if (dev.shuffle && dev.queue.length > 1) {
      let next = this.unplayed()
      if (!next.length && dev.repeat !== 'off') { dev.played = []; next = this.unplayed() } // another round
      if (!next.length) return false
      dev.index = next[Math.floor(Math.random() * next.length)]; return true
    }
    if (dev.index + 1 < dev.queue.length) { dev.index++; return true }
    if (dev.repeat === 'all') { dev.index = 0; return true }
    return false
  },
  next() { if (this.advance(true)) this.load(); else this.more() },
  unplayed() { return dev.queue.map((id, i) => i).filter((i) => i !== dev.index && !dev.played.includes(dev.queue[i])) },
  // nothing follows this song, so similar songs do (the speaker does the same on the server: similar.go)
  last() { return dev.repeat === 'off' && !!dev.queue.length && (dev.shuffle && dev.queue.length > 1 ? !this.unplayed().length : dev.index + 1 >= dev.queue.length) },
  find() {
    const mix = (l) => l.map((x) => [Math.random(), x]).sort((a, b) => a[0] - b[0]).map((x) => x[1])
    const songs = mix(dev.queue.map(songOf).filter(Boolean)), auto = songs.filter((t) => t.auto)
    const seeds = [...songs.filter((t) => !t.auto).slice(0, auto.length ? 2 : 3), ...auto].slice(0, 3).map(({ id, title, artist, duration }) => ({ id, title, artist, duration: duration || 0 }))
    const job = this.sim = {}
    job.done = post('similar', { seeds, have: dev.queue }).then((r) => { job.songs = r.songs }, (e) => { job.err = e.message })
  },
  async more() {
    if (!this.last()) return render()
    if (!this.sim || this.sim.err) this.find()
    const job = this.wait = this.sim
    render()
    await job.done
    if (this.wait !== job) return // something else was picked meanwhile
    this.wait = this.sim = null
    const add = (job.songs || []).filter((s) => !dev.queue.includes(s.id))
    if (!add.length || !this.last()) { if (!add.length) toast(job.err || 'YouTube has no new similar songs'); return render() }
    let old = dev.queue.filter((id) => dev.ext[id]?.auto).length + add.length - 100 // so it can play for days
    dev.queue = dev.queue.filter((id) => !(old > 0 && dev.ext[id]?.auto && old--))
    for (const s of add) dev.ext[s.id] = { ...s, codec: 'stream', rate: 48000, auto: true }
    dev.index = dev.queue.length; dev.queue.push(...add.map((s) => s.id))
    this.load()
  },
  prev() { if (this.pos() > 3 || dev.index === 0) return this.seek(0); dev.index--; this.load() },
  seek(pos) { if (!audio.src) { dev.resume = pos; this.savePos(); tick() } else if (dev.transcoded) this.load(pos, true); else audio.currentTime = pos },
  jump(i) { if (!this.unplayed().length) dev.played = []; dev.index = i; this.load() },
  remove(i) { const cur = i === dev.index; dev.queue.splice(i, 1); if (i < dev.index) dev.index--; if (cur) { if (dev.index >= dev.queue.length) { dev.index = Math.max(0, dev.queue.length - 1); audio.pause() } else this.load() } render(true) },
  clear() { dev.queue = []; dev.index = 0; dev.resume = 0; dev.played = []; this.sim = this.wait = null; audio.pause(); audio.removeAttribute('src'); render(true) },
  volume(v) { audio.volume = Math.pow(v / 100, 2); localStorage.setItem('devVol', v) },
  repeat() { dev.repeat = { off: 'all', all: 'one', one: 'off' }[dev.repeat]; render() },
  shuffle() { dev.shuffle = !dev.shuffle; render() },
  pos() { return audio.src ? dev.off + (audio.currentTime || 0) : dev.resume },
  // the position is kept with the song it belongs to, so a reload goes on from there
  savePos() {
    if (audio.src && !audio.readyState) return // still loading: it would say 0
    try { localStorage.setItem('devPos', JSON.stringify({ id: dev.queue[dev.index], pos: this.pos() })) } catch {}
  },
  playing() { return !audio.paused && !!audio.src },
}
audio.addEventListener('ended', () => { if (device.advance(false)) device.load(); else device.more() })
audio.addEventListener('play', () => render())
audio.addEventListener('pause', () => { device.savePos(); render() })
audio.addEventListener('timeupdate', () => {
  if (Math.abs(device.pos() - (device.saved || 0)) < 5) return
  device.saved = device.pos(); device.savePos()
  if (!device.sim && device.playing() && device.last()) device.find() // ahead of time: no gap after the last song
})
window.addEventListener('pagehide', () => { if (audio.src) device.savePos() })
// a blocked or removed video must not end a playlist: go on to the next song, but give up after three in a row
let devSkipped = 0
audio.addEventListener('playing', () => { devSkipped = 0 })
audio.addEventListener('error', () => {
  if (!audio.getAttribute('src')) return
  const t = curTrack()
  if (t?.source && devSkipped < 2 && dev.queue.length > 1 && device.advance(true)) { devSkipped++; toast(`Skipped “${t.title}”: YouTube did not play it`); return device.load() }
  if (t?.source && devSkipped < 2 && device.last()) { devSkipped++; return device.more() }
  devSkipped = 0
  toast(t?.source ? 'YouTube did not play that song' : 'This device cannot play that file')
})

const player = () => out === 'speaker' ? speaker : device
function playList(ids, start) { player().play(ids, start) }
function addList(ids) { player().add(ids); toast(`Added ${plural(ids.length, 'song')} to the queue`) }

function mediaSession(t) {
  if (!('mediaSession' in navigator) || !t) return
  navigator.mediaSession.metadata = new MediaMetadata({ title: t.title, artist: t.artist, album: t.album, artwork: [t.source ? { src: t.art, type: 'image/jpeg' } : { src: new URL(cover(t.id), location.href).href, sizes: '640x640', type: 'image/jpeg' }].filter((x) => x.src) })
  const h = { play: () => device.toggle(), pause: () => device.toggle(), nexttrack: () => device.next(), previoustrack: () => device.prev(), seekto: (d) => device.seek(d.seekTime) }
  for (const [k, f] of Object.entries(h)) try { navigator.mediaSession.setActionHandler(k, f) } catch {}
}

// Switching output hands the queue and position over, so the song carries on where it was.
async function setOut(o) {
  closeMenu()
  if (o === out) return
  device.sim = device.wait = null
  const wasPlaying = player().playing(), pos = player().pos()
  if (o === 'device' && spk?.queue?.length) {
    dev.queue = spk.queue.filter((id) => byId[id] || id.startsWith('yt:')); for (const id of dev.queue) if (!byId[id] && spk.ext?.[id]) dev.ext[id] = spk.ext[id]
    dev.index = Math.max(0, dev.queue.indexOf(spk.queue[spk.index])); dev.repeat = spk.repeat; dev.shuffle = spk.shuffle; dev.played = []
    if (wasPlaying) await speaker.cmd({ action: 'pause' })
    out = o; localStorage.setItem('out', o)
    if (wasPlaying) device.load(pos, true); else render(true)
  } else if (o === 'speaker' && dev.queue.length && wasPlaying) {
    audio.pause()
    out = o; localStorage.setItem('out', o)
    await speaker.play(dev.queue, dev.index, dev.queue.filter((id) => !byId[id]).map(songOf).filter(Boolean))
    if (pos > 2) await speaker.seek(pos)
  } else {
    if (o === 'speaker') audio.pause()
    out = o; localStorage.setItem('out', o)
  }
  if (o === 'speaker') pollSpeaker()
  $('#vol').value = o === 'speaker' ? (spk?.volume ?? 60) : (localStorage.getItem('devVol') ?? 80); fill($('#vol'))
  toast(o === 'speaker' ? 'Playing on the Speaker' : 'Playing on this device')
  render(true)
}
$('#bDev').onclick = (e) => { e.stopPropagation(); const m = $('#devMenu'); $('#menu').hidden = true; m.hidden = !m.hidden }
$('#connect').onclick = (e) => { e.stopPropagation(); $('#devMenu').hidden = false }
$$('#devMenu [data-out]').forEach((b) => b.onclick = () => setOut(b.dataset.out))

// ---------- bar ----------
$('#bPlay').onclick = () => player().toggle()
$('#bNext').onclick = () => player().next()
$('#bPrev').onclick = () => player().prev()
$('#bRepeat').onclick = () => player().repeat()
$('#bShuffle').onclick = () => player().shuffle()
const fill = (r) => r.style.setProperty('--p', (r.value / r.max * 100) + '%')
$('#vol').oninput = (e) => { fill(e.target); player().volume(+e.target.value) }
const seek = $('#seek')
seek.addEventListener('input', () => { dragging = true; fill(seek); const t = curTrack(); if (t) $('#tCur').textContent = fmt(seek.value / 1000 * t.duration) })
seek.addEventListener('change', () => { dragging = false; const t = curTrack(); if (t) player().seek(seek.value / 1000 * t.duration) })
let npOpen = localStorage.getItem('np') !== '0'
$('#bNp').onclick = () => { npOpen = !npOpen; localStorage.setItem('np', npOpen ? '1' : '0'); render(true) }

// keys: space plays / pauses, ctrl+arrows skip
document.addEventListener('keydown', (e) => {
  if (e.target.closest('input,textarea,dialog,button,a') || $('#app').hidden) return
  if (e.code === 'Space') { e.preventDefault(); player().toggle() }
  else if ((e.ctrlKey || e.metaKey) && e.key === 'ArrowRight') player().next()
  else if ((e.ctrlKey || e.metaKey) && e.key === 'ArrowLeft') player().prev()
})

let last = { id: null, playing: null, q: '', note: '' }
// render updates the bar, the Now playing panel, and the open page when the song, the play state or the queue changed
function render(force) {
  const t = curTrack(), p = player(), playing = p.playing()
  $$('#devMenu [data-out]').forEach((b) => b.classList.toggle('on', b.dataset.out === out))
  $('#bDev').classList.toggle('on', out === 'speaker')
  document.body.classList.toggle('conn', out === 'speaker')
  $('#connect').hidden = out !== 'speaker'
  $('#bPlay use').setAttribute('href', playing ? '#i-pause' : '#i-play')
  $('#bPlay').title = playing ? 'Pause' : 'Play'
  const rep = out === 'speaker' ? spk?.repeat : dev.repeat, shuf = out === 'speaker' ? spk?.shuffle : dev.shuffle
  $('#bRepeat').classList.toggle('act', !!rep && rep !== 'off'); $('#bRepeat').classList.toggle('one', rep === 'one')
  $('#bShuffle').classList.toggle('act', !!shuf)
  $('#bNp').classList.toggle('act', npOpen)
  $('#bQueue').classList.toggle('act', view.tab === 'queue')
  const q = (out === 'speaker' ? spk?.queue || [] : dev.queue).join(',') + '|' + (out === 'speaker' ? spk?.index : dev.index)
  const note = (out === 'speaker' ? spk?.finding : device.wait) ? 'Finding similar songs…' : out === 'speaker' && spk?.error ? '⚠ ' + spk.error : ''
  if (note !== last.note) force = true // a new one shows, an old one goes away
  const changed = force || (t?.id || null) !== last.id || playing !== last.playing || q !== last.q
  if ((t?.id || null) !== last.id || force) {
    const lib = t && byId[t.id]
    $('#nowTitle').textContent = t ? t.title : 'Nothing playing'
    $('#nowTitle').href = lib ? albumHref(t.albumId) : '#/queue'
    $('#nowSub').innerHTML = t ? `<span>${lib ? artistLinks(t.artist) : esc(t.artist)}</span>${badge(t)}` : `<span>${out === 'speaker' ? 'Plays on the Marshall Stanmore IV' : 'Plays here'}</span>`
    const c = $('#nowCover'); if (lib) c.src = cover(t.id); else if (t?.art) c.src = t.art; else c.removeAttribute('src')
    document.title = t ? `${t.title} • ${t.artist}` : 'Music'
  }
  if (note) $('#nowSub').innerHTML = `<span${note[0] === '⚠' ? ' class="warn"' : ''}>${esc(note)}</span>`
  if (changed) {
    last = { id: t?.id || null, playing, q, note }
    renderNp(t)
    // redraw the open page (play buttons, the playing row) unless the person is typing or has a dialog open
    if (!$('#dlg').open && !location.hash.startsWith('#/upload') && document.activeElement?.tagName !== 'INPUT') {
      const st = $('#main').scrollTop
      route(); $('#main').scrollTop = st
    } else renderSide()
  }
  tick()
}
function tick() {
  const t = curTrack(), pos = player().pos(), dur = t?.duration || 0
  if (!dragging) { seek.value = dur ? Math.min(1000, pos / dur * 1000) : 0; $('#tCur').textContent = fmt(Math.min(pos, dur || pos)); fill(seek) }
  $('#tDur').textContent = fmt(dur)
}
setInterval(tick, 500)

// the right-hand panel, like Spotify's Now playing view
function renderNp(t) {
  const box = $('#np')
  box.hidden = !npOpen || !t
  if (box.hidden) return
  const lib = byId[t.id]
  const a = lib && albums.get(t.albumId)
  const ar = lib && findArtist(splitArtists(t.artist)[0] || artistOf(t))
  const q = out === 'speaker' ? spk?.queue || [] : dev.queue, idx = out === 'speaker' ? spk?.index ?? 0 : dev.index
  const nextT = q[idx + 1] && songOf(q[idx + 1])
  const khz = t.rate ? `${(t.rate / 1000).toFixed(t.rate % 1000 ? 1 : 0)} kHz` : ''
  $('#npBody').innerHTML = `<div class="nph">${a ? `<a href="${albumHref(a.id)}">${esc(a.title)}</a>` : '<span>Now playing</span>'}<button class="iconbtn" id="npX" aria-label="Hide Now playing view">${icon('x')}</button></div>
    <div class="npcover">${coverImg(t.id)}</div>
    <div class="npt">${lib ? `<a href="${albumHref(t.albumId)}">${esc(t.title)}</a>` : esc(t.title)}</div>
    <div class="npa">${lib ? artistLinks(t.artist) : esc(t.artist)}</div>
    ${ar ? `<div class="npcard"><div class="npart" id="npArt"><span>About the artist</span></div><div class="cb" style="padding-top:12px"><div style="font-weight:700;font-size:16px"><a href="${artistHref(ar.name)}">${esc(ar.name)}</a></div><div class="dim">${plural(ar.tracks.length, 'song')} · ${plural(ar.albums.length, 'release')} in your library</div>${ar.bio ? `<p class="npbio">${esc(ar.bio)}</p>` : ''}</div></div>` : ''}
    <div class="npcard"><div class="cardh">Credits${lib ? `<a href="#" id="npEdit">Edit</a>` : ''}</div><div class="cb">
      ${t.album ? `<div class="cred"><span>Album</span><span>${esc(t.album)}${t.year ? ' (' + t.year + ')' : ''}</span></div>` : ''}
      ${t.albumArtist && t.albumArtist !== t.artist ? `<div class="cred"><span>Album artist</span><span>${esc(t.albumArtist)}</span></div>` : ''}
      ${t.no ? `<div class="cred"><span>Track</span><span>${t.disc > 1 ? t.disc + '-' : ''}${t.no}</span></div>` : ''}
      ${t.genre ? `<div class="cred"><span>Genre</span><span>${esc(t.genre)}</span></div>` : ''}
      ${t.codec ? `<div class="cred"><span>Format</span><span>${badge(t)}</span></div><div class="cred"><span>Quality</span><span>${[t.bits ? t.bits + '-bit' : '', khz, t.bitrate ? t.bitrate + ' kbps' : ''].filter(Boolean).join(' · ')}</span></div>` : ''}
      ${t.size ? `<div class="cred"><span>Size</span><span>${bytes(t.size)}</span></div>` : ''}
      ${t.path ? `<div class="cred"><span>File</span><span style="font-size:12px">${esc(t.path)}</span></div>` : ''}
    </div></div>
    ${nextT ? `<div class="npcard"><div class="cardh">Next in queue<a href="#/queue">Open queue</a></div><div class="cb"><div class="nq" id="npNext"><div class="im">${coverImg(nextT.id)}</div><div><div class="t1">${esc(nextT.title)}</div><div class="t2">${esc(nextT.artist)}</div></div></div></div></div>` : ''}`
  $('#npX').onclick = () => { npOpen = false; localStorage.setItem('np', '0'); render(true) }
  if ($('#npEdit')) $('#npEdit').onclick = (e) => { e.preventDefault(); editSongs([lib]) }
  if ($('#npNext')) $('#npNext').onclick = () => player().jump(idx + 1)
  if (ar) {
    const el = $('#npArt'), fb = cover(ar.albums[0]?.tracks[0].id || t.id), im = new Image()
    im.onload = () => { el.style.backgroundImage = `url("${im.src}")` }
    im.onerror = () => { if (im.src !== new URL(fb, location.href).href) im.src = fb }
    im.src = artistSrc(ar.name)
  }
}

async function pollSpeaker() {
  try {
    const s = await api('speaker' + (spk?.rev ? '?have=' + spk.rev : ''))
    if (!s.queue) { // unchanged: the server left it out
      if (s.rev !== spk?.rev) return pollSpeaker()
      s.queue = spk.queue; s.ext = spk.ext
    }
    spk = s; spkAt = performance.now()
    if (out === 'speaker') { if (document.activeElement !== $('#vol')) { $('#vol').value = s.volume; fill($('#vol')) } render() }
  } catch {}
}
setInterval(() => { if (out === 'speaker' && !document.hidden && !$('#app').hidden) pollSpeaker() }, 1500)
document.addEventListener('visibilitychange', () => { if (!document.hidden && out === 'speaker') pollSpeaker() })

// ---------- start ----------
async function start() {
  $('#login').hidden = true; $('#app').hidden = false; $('#bar').hidden = false; $('#tabs').hidden = false
  try { Object.assign(dev, JSON.parse(localStorage.getItem('dev') || '{}')) } catch {}
  await Promise.all([loadLibrary(), pollSpeaker()])
  dev.queue = dev.queue.filter((id) => songOf(id)); if (dev.index >= dev.queue.length) dev.index = 0
  try { const p = JSON.parse(localStorage.getItem('devPos')); if (p && p.id === dev.queue[dev.index] && !audio.src) dev.resume = p.pos || 0 } catch {}
  device.volume(+(localStorage.getItem('devVol') ?? 80))
  $('#vol').value = out === 'speaker' ? (spk?.volume ?? 60) : (localStorage.getItem('devVol') ?? 80); fill($('#vol'))
  if (out === 'device' && dev.queue.length) mediaSession(songOf(dev.queue[dev.index]))
  route(); render(true)
  if (scanning) setTimeout(async function again() { await loadLibrary(); route(); if (scanning) setTimeout(again, 3000) }, 3000)
}

fetch(API + 'me').then((r) => r.json()).then((m) => { me = m; m.authed ? start() : showLogin() }).catch(showLogin)
