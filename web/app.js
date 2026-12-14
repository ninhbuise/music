'use strict'
// Music: library + two players. "Speaker" = the server's queue, played on its 3.5 mm jack (the Stanmore);
// "This device" = an <audio> element here (on a phone: Bluetooth to the Stanmore).

// 812 KB, 9.4 MB, 1.21 GB
const bytes = (b) => b >= 1e9 ? `${(b / 1e9).toFixed(2)} GB` : b >= 1e6 ? `${(b / 1e6).toFixed(1)} MB` : `${Math.max(1, Math.round(b / 1e3))} KB`
const TOR_STATE = { downloading: 'Downloading', forcedDL: 'Downloading', metaDL: 'Getting info', stalledDL: 'Waiting for peers', queuedDL: 'Queued', pausedDL: 'Paused', stoppedDL: 'Paused', checkingDL: 'Checking', checkingResumeData: 'Checking', allocating: 'Allocating', moving: 'Moving', error: 'Error', missingFiles: 'Files missing' }

const API = '/music/api/'
const $ = (s, el = document) => el.querySelector(s)
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]))
const fmt = (s) => { s = Math.max(0, Math.floor(s || 0)); return s >= 3600 ? `${Math.floor(s / 3600)}:${String(Math.floor(s / 60) % 60).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}` : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}` }
const fold = (s) => String(s || '').toLowerCase().normalize('NFD').replace(/[̀-ͯ]/g, '').replace(/đ/g, 'd')

let tracks = [], byId = {}, albums = [], scanning = false
let out = localStorage.getItem('out') || 'speaker'
let spk = null, spkAt = 0
const dev = { queue: [], index: 0, repeat: 'off', shuffle: false, off: 0, transcoded: false }
const audio = $('#audio')
let dragging = false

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
  clearTimeout(toast.h); toast.h = setTimeout(() => t.classList.remove('show'), 2600)
}

// ---------- sign in ----------
let me = {}
function showLogin() { $('#lofiIn').hidden = !me.access; $('#pwBox').hidden = me.password === false; $('#login').hidden = false; $('#app').hidden = true; $('#bar').hidden = true; if (!$('#pwBox').hidden) $('#pw').focus() }
$('#loginForm').onsubmit = async (e) => {
  e.preventDefault(); $('#loginErr').textContent = ''
  const r = await fetch(API + 'login', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Music': '1' }, body: JSON.stringify({ password: $('#pw').value }) })
  if (!r.ok) { $('#loginErr').textContent = (await r.text()).trim(); return }
  $('#pw').value = ''; start()
}

// ---------- library ----------
async function loadLibrary() {
  const r = await api('library')
  tracks = r.tracks; scanning = r.scanning
  byId = Object.fromEntries(tracks.map((t) => [t.id, t]))
  const m = new Map()
  for (const t of tracks) {
    let a = m.get(t.albumId)
    if (!a) m.set(t.albumId, a = { id: t.albumId, title: t.album, artist: t.albumArtist || t.artist, year: t.year, tracks: [], added: 0 })
    a.tracks.push(t); a.added = Math.max(a.added, t.added)
  }
  albums = [...m.values()]
}

function badge(t) {
  if (!t) return ''
  const codec = { flac: 'FLAC', alac: 'ALAC', wavpack: 'WV', ape: 'APE', tta: 'TTA' }[t.codec] || (t.codec.startsWith('pcm_') ? 'PCM' : t.codec.startsWith('dsd') ? 'DSD' : t.codec.toUpperCase())
  if (!t.lossless) return `<span class="badge lossy">${esc(codec)}${t.bitrate ? ' ' + t.bitrate : ''}</span>`
  const khz = (t.rate / 1000).toFixed(t.rate % 1000 ? 1 : 0)
  const hi = (t.bits || 16) > 16 || t.rate > 48000
  return `<span class="badge${hi ? ' hi' : ''}">${esc(codec)} ${t.bits ? t.bits + '/' : ''}${khz}</span>`
}
const cover = (id) => id ? `${API}cover/${id}` : ''
const coverImg = (id) => `<img class="cvimg" src="${cover(id)}" alt="" loading="lazy">`
// an album without a picture gets a ♪ placeholder (no inline handlers: the page's CSP forbids them)
document.addEventListener('error', (e) => {
  if (e.target.classList?.contains('cvimg')) e.target.replaceWith(Object.assign(document.createElement('div'), { className: 'ph', textContent: '♪' }))
}, true)

// ---------- views ----------
function route() {
  const h = location.hash.replace(/^#\/?/, '')
  const [tab, arg] = h.split('/')
  document.querySelectorAll('nav a').forEach((a) => a.classList.toggle('on', a.dataset.tab === (tab || 'albums') || (tab === 'album' && a.dataset.tab === 'albums')))
  const v = $('#view')
  if (tab === 'album') return viewAlbum(v, decodeURIComponent(arg || ''))
  if (tab === 'songs') return viewSongs(v)
  if (tab === 'queue') return viewQueue(v)
  if (tab === 'upload') return viewUpload(v)
  return viewAlbums(v)
}
window.addEventListener('hashchange', route)
$('#q').addEventListener('input', () => { clearTimeout(route.h); route.h = setTimeout(route, 120) })

function matches(t, words) {
  const hay = fold(`${t.title} ${t.artist} ${t.albumArtist} ${t.album}`)
  return words.every((w) => hay.includes(w))
}

function viewAlbums(v) {
  const words = fold($('#q').value).split(/\s+/).filter(Boolean)
  if (!tracks.length) {
    v.innerHTML = `<h2>Your library is empty</h2><p class="dim">${scanning ? 'Scanning the music folder…' : 'Upload some FLAC files or album .zip files to get started.'}</p><p><a href="#/upload"><button class="primary">Upload music</button></a></p>`
    return
  }
  let list = [...albums].sort((a, b) => b.added - a.added)
  let songs = []
  if (words.length) {
    list = list.filter((a) => words.every((w) => fold(`${a.title} ${a.artist}`).includes(w)))
    songs = tracks.filter((t) => matches(t, words)).slice(0, 50)
  }
  v.innerHTML = `<h2>${words.length ? 'Albums' : 'Recently added'}</h2>
    <div class="grid">${list.map((a) => `<a class="album" href="#/album/${encodeURIComponent(a.id)}"><div class="cv">${coverImg(a.tracks[0].id)}</div><div class="ttl">${esc(a.title)}</div><div class="art">${esc(a.artist)}${a.year ? ' · ' + a.year : ''}</div></a>`).join('') || '<p class="dim">No albums match.</p>'}</div>
    ${words.length ? `<h2 style="margin-top:28px">Songs</h2>${trackTable(songs, { album: true })}` : ''}`
  bindTable(v, songs)
}

function viewAlbum(v, id) {
  const a = albums.find((x) => x.id === id)
  if (!a) { v.innerHTML = '<p class="dim">Album not found.</p>'; return }
  const total = a.tracks.reduce((s, t) => s + t.duration, 0)
  const size = a.tracks.reduce((s, t) => s + t.size, 0)
  v.innerHTML = `<div class="ahead"><div class="cover">${coverImg(a.tracks[0].id)}</div><div>
      <h1>${esc(a.title)}</h1><div>${esc(a.artist)}${a.year ? ' · ' + a.year : ''}</div>
      <div class="dim" style="margin-top:4px">${a.tracks.length} songs · ${fmt(total)} · ${bytes(size)} · ${badge(a.tracks[0])}</div>
      <div class="btns"><button class="primary" id="aPlay">▶ Play</button><button id="aShuf">⤮ Shuffle</button><button id="aAdd">+ Queue</button></div>
    </div></div>${trackTable(a.tracks, { del: true })}`
  $('#aPlay').onclick = () => playList(a.tracks.map((t) => t.id), 0)
  $('#aShuf').onclick = () => { const ids = a.tracks.map((t) => t.id).sort(() => Math.random() - 0.5); playList(ids, 0) }
  $('#aAdd').onclick = () => addList(a.tracks.map((t) => t.id))
  bindTable(v, a.tracks)
}

function viewSongs(v) {
  const words = fold($('#q').value).split(/\s+/).filter(Boolean)
  const list = words.length ? tracks.filter((t) => matches(t, words)) : tracks
  v.innerHTML = `<h2>Songs <span class="dim" style="font-size:14px;font-weight:400">${list.length}</span></h2>${trackTable(list.slice(0, 1500), { album: true, del: true })}`
  bindTable(v, list.slice(0, 1500))
}

function viewQueue(v) {
  const q = out === 'speaker' ? (spk?.queue || []) : dev.queue
  const idx = out === 'speaker' ? spk?.index : dev.index
  const list = q.map((id) => byId[id] || spk?.ext?.[id]).filter(Boolean)
  v.innerHTML = `<h2>Queue · ${out === 'speaker' ? '🔊 Speaker' : '📱 This device'}</h2>
    ${list.length ? `<p><button id="qClear">Clear queue</button></p>` : '<p class="dim">The queue is empty. Pick an album or a song.</p>'}
    <table class="tracks">${list.map((t, i) => `<tr data-i="${i}" class="${i === idx ? 'cur' : ''}"><td class="n">${i === idx ? '♪' : i + 1}</td><td class="t"><div>${esc(t.title)}</div><div class="sub">${esc(t.artist)} · ${esc(t.album)}</div></td><td class="f">${badge(t)}</td><td class="d">${fmt(t.duration)}</td><td class="a"><button data-rm="${i}" title="Remove">✕</button></td></tr>`).join('')}</table>`
  if (list.length) $('#qClear').onclick = () => player().clear()
  v.querySelectorAll('tr[data-i]').forEach((tr) => tr.onclick = (e) => {
    const rm = e.target.closest('[data-rm]')
    if (rm) player().remove(+rm.dataset.rm); else player().jump(+tr.dataset.i)
  })
}

function trackTable(list, o = {}) {
  const cur = curTrack()?.id
  return `<table class="tracks">${list.map((t, i) => `<tr data-i="${i}" class="${t.id === cur ? 'cur' : ''}">
    <td class="n">${t.id === cur ? '♪' : (o.album ? i + 1 : t.no || i + 1)}</td>
    <td class="t"><div>${esc(t.title)}</div><div class="sub">${esc(t.artist)}${o.album ? ' · ' + esc(t.album) : ''}</div></td>
    <td class="f">${badge(t)}</td><td class="d">${fmt(t.duration)}</td>
    <td class="a"><button data-add title="Play next">⤵</button>${o.del ? '<button data-del title="Delete file">🗑</button>' : ''}</td></tr>`).join('')}</table>`
}

function bindTable(v, list) {
  v.querySelectorAll('table.tracks tr[data-i]').forEach((tr) => tr.onclick = async (e) => {
    const t = list[+tr.dataset.i]
    if (e.target.closest('[data-add]')) { player().nextUp([t.id]); toast(`Plays next: ${t.title}`); return }
    if (e.target.closest('[data-del]')) {
      if (!confirm(`Delete "${t.title}" from the server? The file is removed for good.`)) return
      try { await api('track/' + t.id, { method: 'DELETE' }); await loadLibrary(); route(); toast('Deleted') } catch (err) { toast(err.message) }
      return
    }
    playList(list.map((x) => x.id), +tr.dataset.i)
  })
}

// ---------- upload ----------
const CHUNK = 8 << 20
let upQueue = [], uploading = false
function viewUpload(v) {
  v.innerHTML = `<h2>Upload</h2>
    <div class="drop" id="drop">Drop FLAC / ALAC / WAV / AIFF / APE / WV / DSD files or whole album <b>.zip</b> files here
      <div><button class="primary" id="pick">Choose files</button></div>
      <input type="file" id="files" multiple hidden accept=".flac,.m4a,.alac,.wav,.aif,.aiff,.ape,.wv,.tta,.dsf,.dff,.mp3,.ogg,.opus,.aac,.zip">
    </div>
    <div class="ups" id="ups"></div>
    <p class="note">Files are sorted into <code>Artist/Album/</code> by their tags. A picture inside an album .zip (cover.jpg, folder.jpg…) becomes the album cover; otherwise the picture embedded in the files is used.<br>
    Files copied straight into the music folder on the server show up after <button id="rescan">Rescan folder</button></p>
    <h2>From a torrent</h2>
    <div class="tor-add">
      <textarea id="torLink" rows="2" placeholder="magnet:?xt=urn:btih:…  or a https://… link to a .torrent (one per line)"></textarea>
      <div><button class="primary" id="torGo">Download</button> <button id="torPick">Choose .torrent file</button>
      <input type="file" id="torFile" hidden accept=".torrent,application/x-bittorrent"></div>
    </div>
    <div class="ups" id="tors"></div>
    <p class="note">Downloaded with the server's qBittorrent. When a torrent finishes, its audio files are moved into the library (sorted by tags, like uploads, with its cover picture) and the torrent is removed from qBittorrent. Other files in it (logs, scans, video) are deleted.</p>`
  const drop = $('#drop'), input = $('#files')
  $('#pick').onclick = () => input.click()
  input.onchange = () => { enqueueUploads([...input.files]); input.value = '' }
  drop.ondragover = (e) => { e.preventDefault(); drop.classList.add('over') }
  drop.ondragleave = () => drop.classList.remove('over')
  drop.ondrop = (e) => { e.preventDefault(); drop.classList.remove('over'); enqueueUploads([...e.dataTransfer.files]) }
  $('#rescan').onclick = async () => {
    toast('Scanning…')
    try { const r = await post('rescan'); await loadLibrary(); toast(`${r.total} songs (${r.added} new, ${r.removed} gone)`) } catch (e) { toast(e.message) }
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
    if (torImported != null && imported > torImported) { await loadLibrary(); toast('Torrent imported into the library') }
    torImported = imported
    box.innerHTML = (r.error ? `<p class="dim">${esc(r.error)}</p>` : '') + r.torrents.map((t) => {
      const pct = Math.round(t.progress * 100)
      const res = t.result
      const msg = t.state === 'imported' ? `Added ${res.tracks} song${res.tracks === 1 ? '' : 's'}${res.skipped?.length ? ` · skipped ${res.skipped.length}` : ''}`
        : t.state === 'failed' ? esc(res?.error || 'failed')
        : t.state === 'importing' ? 'Moving into the library…'
        : `${pct}% · ${esc(TOR_STATE[t.state] || t.state)}${t.speed ? ` · ${bytes(t.speed)}/s` : ''}${t.seeds ? ` · ${t.seeds} seeds` : ''}${t.eta > 0 && t.eta < 8640000 ? ` · ${fmt(t.eta)} left` : ''}${t.size ? ` · ${bytes(t.size)}` : ''}`
      const cls = t.state === 'imported' ? 'ok' : t.state === 'failed' ? 'bad' : ''
      const btn = t.state === 'importing' ? '' : `<button data-rm="${t.hash}" title="${t.progress < 1 ? 'Cancel and delete the download' : 'Clear from this list (songs stay)'}">✕</button>`
      return `<div class="up ${cls}"><div class="tor-row"><span>${esc(t.name)}</span>${btn}</div><div class="bar"><i style="width:${pct}%"></i></div><div class="msg">${msg}</div></div>`
    }).join('')
    box.querySelectorAll('[data-rm]').forEach((b) => b.onclick = async () => {
      try { await post('torrents/remove', { hash: b.dataset.rm }); loadTorrents() } catch (e) { toast(e.message) }
    })
  } catch (e) { box.innerHTML = `<p class="dim">${esc(e.message)}</p>` }
  if (location.hash.startsWith('#/upload')) torTimer = setTimeout(loadTorrents, 3000)
}

function enqueueUploads(files) {
  for (const f of files) {
    const el = document.createElement('div'); el.className = 'up'
    el.innerHTML = `<div>${esc(f.name)} <span class="dim">${(f.size / 1e6).toFixed(1)} MB</span></div><div class="bar"><i></i></div><div class="msg">Waiting…</div>`
    const u = { file: f, el }
    upQueue.push(u); $('#ups')?.append(el)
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
    let off = 0, tries = 0
    try {
      while (true) {
        const end = Math.min(off + CHUNK, u.file.size)
        msg.textContent = `Uploading… ${Math.round(off / u.file.size * 100)}%`
        let r
        try {
          r = await api(`upload?id=${id}&name=${encodeURIComponent(u.file.name)}&offset=${off}&total=${u.file.size}`, { method: 'POST', body: u.file.slice(off, end) })
        } catch (e) {
          if (++tries > 4 || /not an audio|bad upload|can't|no audio|send the picture/.test(e.message)) throw e
          await new Promise((res) => setTimeout(res, 1500 * tries)); continue
        }
        tries = 0
        off = r.got; bar.style.width = (off / u.file.size * 100) + '%'
        if (r.done) {
          added += r.tracks?.length || 0
          msg.textContent = `Added ${r.tracks?.length || 0} song${r.tracks?.length === 1 ? '' : 's'}${r.tracks?.[0] ? ': ' + r.tracks[0].artist + ' – ' + r.tracks[0].album : ''}${r.skipped?.length ? ` · skipped ${r.skipped.length}: ${r.skipped.join('; ')}` : ''}`
          u.el.classList.add('ok'); break
        }
      }
    } catch (e) { msg.textContent = e.message; u.el.classList.add('bad') }
    u.done = true
  }
  uploading = false
  if (added) { await loadLibrary(); if (!location.hash.startsWith('#/upload')) route(); toast(`${added} songs added`) }
}

// ---------- players ----------
const curTrack = () => out === 'speaker' ? spk?.track : byId[dev.queue[dev.index]]

const speaker = {
  async cmd(body) { try { spk = await post('speaker', body); spkAt = performance.now(); render() } catch (e) { toast(e.message); pollSpeaker() } },
  play(ids, start) { return this.cmd({ action: 'play', ids, start }) },
  add(ids) { return this.cmd({ action: 'add', ids }) },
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
  const ext = t.path.split('.').pop().toLowerCase()
  const mime = t.codec === 'flac' ? 'audio/flac' : t.codec === 'alac' ? 'audio/mp4; codecs="alac"' : t.codec === 'mp3' ? 'audio/mpeg'
    : t.codec === 'aac' ? 'audio/mp4; codecs="mp4a.40.2"' : t.codec === 'vorbis' ? 'audio/ogg; codecs="vorbis"' : t.codec === 'opus' ? 'audio/ogg; codecs="opus"'
    : t.codec.startsWith('pcm_') && ext === 'wav' ? 'audio/wav' : t.codec.startsWith('pcm_') ? 'audio/aiff' : ''
  return mime && audio.canPlayType(mime) !== ''
}

const device = {
  load(at = 0, autoplay = true) {
    const t = byId[dev.queue[dev.index]]
    if (!t) { audio.removeAttribute('src'); audio.load(); render(); return }
    dev.transcoded = !canPlay(t)
    dev.off = dev.transcoded ? at : 0
    audio.src = `${API}stream/${t.id}${dev.transcoded ? '?flac=1' + (at > 0 ? '&t=' + at.toFixed(2) : '') : ''}`
    if (!dev.transcoded && at > 0) audio.addEventListener('loadedmetadata', () => { audio.currentTime = at }, { once: true })
    if (autoplay) audio.play().catch((e) => toast(e.message))
    localStorage.setItem('dev', JSON.stringify({ queue: dev.queue, index: dev.index, repeat: dev.repeat, shuffle: dev.shuffle }))
    mediaSession(t); render()
  },
  play(ids, start) { dev.queue = ids.slice(); dev.index = start || 0; this.load() },
  add(ids) { const empty = !dev.queue.length; dev.queue.push(...ids); if (empty) { dev.index = 0; this.load() } else render() },
  nextUp(ids) { if (!dev.queue.length) return this.play(ids, 0); dev.queue.splice(dev.index + 1, 0, ...ids); render() },
  toggle() { if (!audio.src && dev.queue.length) return this.load(); audio.paused ? audio.play().catch((e) => toast(e.message)) : audio.pause() },
  advance(user) {
    if (!dev.queue.length) return false
    if (dev.repeat === 'one' && !user) return true
    if (dev.shuffle && dev.queue.length > 1) { let n; do n = Math.floor(Math.random() * dev.queue.length); while (n === dev.index); dev.index = n; return true }
    if (dev.index + 1 < dev.queue.length) { dev.index++; return true }
    if (dev.repeat === 'all') { dev.index = 0; return true }
    return false
  },
  next() { if (this.advance(true)) this.load(); },
  prev() { if (this.pos() > 3 || dev.index === 0) return this.seek(0); dev.index--; this.load() },
  seek(pos) { if (dev.transcoded) this.load(pos, !audio.paused || true); else audio.currentTime = pos },
  jump(i) { dev.index = i; this.load() },
  remove(i) { const cur = i === dev.index; dev.queue.splice(i, 1); if (i < dev.index) dev.index--; if (cur) { if (dev.index >= dev.queue.length) { dev.index = Math.max(0, dev.queue.length - 1); audio.pause() } else this.load() } render(); route() },
  clear() { dev.queue = []; dev.index = 0; audio.pause(); audio.removeAttribute('src'); render(); route() },
  volume(v) { audio.volume = Math.pow(v / 100, 2); localStorage.setItem('devVol', v) },
  repeat() { dev.repeat = { off: 'all', all: 'one', one: 'off' }[dev.repeat]; render() },
  shuffle() { dev.shuffle = !dev.shuffle; render() },
  pos() { return dev.off + (audio.currentTime || 0) },
  playing() { return !audio.paused && !!audio.src },
}
audio.addEventListener('ended', () => { if (device.advance(false)) device.load(); else render() })
audio.addEventListener('play', render)
audio.addEventListener('pause', render)
audio.addEventListener('error', () => { if (audio.src) toast('This device cannot play that file') })

const player = () => out === 'speaker' ? speaker : device
function playList(ids, start) { player().play(ids, start); setTimeout(route, 300) }
function addList(ids) { player().add(ids); toast(`Added ${ids.length} songs to the queue`) }

function mediaSession(t) {
  if (!('mediaSession' in navigator) || !t) return
  navigator.mediaSession.metadata = new MediaMetadata({ title: t.title, artist: t.artist, album: t.album, artwork: [{ src: new URL(cover(t.id), location.href).href, sizes: '640x640', type: 'image/jpeg' }] })
  const h = { play: () => device.toggle(), pause: () => device.toggle(), nexttrack: () => device.next(), previoustrack: () => device.prev(), seekto: (d) => device.seek(d.seekTime) }
  for (const [k, f] of Object.entries(h)) try { navigator.mediaSession.setActionHandler(k, f) } catch {}
}

// Switching output hands the queue and position over, so the song carries on where it was.
async function setOut(o) {
  if (o === out) return
  const wasPlaying = player().playing(), pos = player().pos()
  if (o === 'device' && spk?.queue?.length) {
    dev.queue = spk.queue.slice(); dev.index = spk.index; dev.repeat = spk.repeat; dev.shuffle = spk.shuffle
    if (wasPlaying) await speaker.cmd({ action: 'pause' })
    out = o; localStorage.setItem('out', o)
    if (wasPlaying) device.load(pos, true); else render()
  } else if (o === 'speaker' && dev.queue.length && wasPlaying) {
    audio.pause()
    out = o; localStorage.setItem('out', o)
    await speaker.play(dev.queue, dev.index)
    if (pos > 2) await speaker.seek(pos)
  } else {
    if (o === 'speaker') audio.pause()
    out = o; localStorage.setItem('out', o)
  }
  if (o === 'speaker') pollSpeaker()
  $('#vol').value = o === 'speaker' ? (spk?.volume ?? 60) : (localStorage.getItem('devVol') ?? 80)
  render(); if (location.hash.startsWith('#/queue')) route()
}
$('#oSpeaker').onclick = () => setOut('speaker')
$('#oDevice').onclick = () => setOut('device')

// ---------- bar ----------
$('#bPlay').onclick = () => player().toggle()
$('#bNext').onclick = () => player().next()
$('#bPrev').onclick = () => player().prev()
$('#bRepeat').onclick = () => player().repeat()
$('#bShuffle').onclick = () => player().shuffle()
$('#vol').oninput = (e) => player().volume(+e.target.value)
const seek = $('#seek')
seek.addEventListener('input', () => { dragging = true; const t = curTrack(); if (t) $('#tCur').textContent = fmt(seek.value / 1000 * t.duration) })
seek.addEventListener('change', () => { dragging = false; const t = curTrack(); if (t) player().seek(seek.value / 1000 * t.duration) })

let lastTrack = null
function render() {
  const t = curTrack(), p = player()
  $('#oSpeaker').classList.toggle('on', out === 'speaker'); $('#oDevice').classList.toggle('on', out === 'device')
  $('#bPlay').textContent = p.playing() ? '⏸' : '▶'
  const rep = out === 'speaker' ? spk?.repeat : dev.repeat, shuf = out === 'speaker' ? spk?.shuffle : dev.shuffle
  $('#bRepeat').classList.toggle('act', rep && rep !== 'off'); $('#bRepeat').classList.toggle('one', rep === 'one')
  $('#bShuffle').classList.toggle('act', !!shuf)
  if ((t?.id || null) !== lastTrack) {
    lastTrack = t?.id || null
    $('#nowTitle').textContent = t ? t.title : 'Nothing playing'
    $('#nowSub').innerHTML = t ? `${esc(t.artist)} · ${badge(t)}` : (out === 'speaker' ? 'Plays on the Stanmore (3.5 mm jack)' : 'Plays here')
    const c = $('#nowCover'); if (t) c.src = cover(t.id); else c.removeAttribute('src')
    document.title = t ? `${t.title} – ${t.artist}` : 'Music'
    document.querySelectorAll('table.tracks').length && !location.hash.startsWith('#/upload') && route()
  }
  if (out === 'speaker' && spk?.error) $('#nowSub').textContent = '⚠ ' + spk.error
  tick()
}
function tick() {
  const t = curTrack(), pos = player().pos(), dur = t?.duration || 0
  if (!dragging) { seek.value = dur ? Math.min(1000, pos / dur * 1000) : 0; $('#tCur').textContent = fmt(pos) }
  $('#tDur').textContent = fmt(dur)
}
setInterval(tick, 500)

async function pollSpeaker() {
  try {
    const s = await api('speaker')
    const changed = !spk || s.track?.id !== spk.track?.id || s.state !== spk.state || s.queue.length !== spk.queue.length || s.repeat !== spk.repeat || s.shuffle !== spk.shuffle || s.error !== spk.error
    spk = s; spkAt = performance.now()
    if (out === 'speaker') { if (document.activeElement !== $('#vol')) $('#vol').value = s.volume; if (changed) { render(); if (location.hash.startsWith('#/queue')) route() } }
  } catch {}
}
setInterval(() => { if (out === 'speaker' && !document.hidden && !$('#app').hidden) pollSpeaker() }, 1500)
document.addEventListener('visibilitychange', () => { if (!document.hidden && out === 'speaker') pollSpeaker() })

// ---------- start ----------
async function start() {
  $('#login').hidden = true; $('#app').hidden = false; $('#bar').hidden = false
  try { Object.assign(dev, JSON.parse(localStorage.getItem('dev') || '{}')) } catch {}
  await Promise.all([loadLibrary(), pollSpeaker()])
  dev.queue = dev.queue.filter((id) => byId[id]); if (dev.index >= dev.queue.length) dev.index = 0
  device.volume(+(localStorage.getItem('devVol') ?? 80))
  $('#vol').value = out === 'speaker' ? (spk?.volume ?? 60) : (localStorage.getItem('devVol') ?? 80)
  if (out === 'device' && dev.queue.length) mediaSession(byId[dev.queue[dev.index]])
  render(); route()
  if (scanning) setTimeout(async function again() { await loadLibrary(); route(); if (scanning) setTimeout(again, 3000) }, 3000)
}

fetch(API + 'me').then((r) => r.json()).then((m) => { me = m; m.authed ? start() : showLogin() }).catch(showLogin)
