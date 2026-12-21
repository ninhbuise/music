// YouTube's Cast button on the owner's phone plays on the music server's speaker.
// There is no Wi-Fi discovery (DIAL) on purpose: anyone at home could use it. A phone is linked once with a TV code,
// and only the music page, behind its sign-in, shows one. YouTube relays the phone's commands, so no port is open:
// the small API below is for the music server, on loopback and with MUSIC_TOKEN.
import { createServer } from 'node:http'
import { readFileSync, writeFileSync, renameSync, rmSync } from 'node:fs'
import { timingSafeEqual } from 'node:crypto'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { DefaultLogger, DefaultPlaylistRequestHandler, RESET_PLAYER_ON_DISCONNECT_POLICIES as RESET } from 'yt-cast-receiver'
// not exported by the package, whose own class always starts the Wi-Fi discovery too (the version is pinned)
import YouTubeApp from './node_modules/yt-cast-receiver/dist/lib/app/YouTubeApp.js'
import { SpeakerPlayer } from './player.js'

const MUSIC = process.env.MUSIC_URL || 'http://127.0.0.1:8310/music/api/'
const STORE = process.env.CAST_STORE || join(homedir(), 'projects/music/data/youtube-cast.json')
const PORT = +(process.env.CAST_PORT || 8312)
const NAME = process.env.CAST_NAME || 'Marshall Stanmore IV'
const TOKEN = process.env.MUSIC_TOKEN || readFileSync(join(homedir(), 'projects/music/.env'), 'utf8').match(/^MUSIC_TOKEN=["']?([^"'\r\n]+)/m)?.[1]
if (!TOKEN) throw new Error('MUSIC_TOKEN is not set')

async function music(path, body) {
  const r = await fetch(MUSIC + path, {
    method: body ? 'POST' : 'GET', body: body && JSON.stringify(body), signal: AbortSignal.timeout(60_000),
    headers: { Authorization: `Bearer ${TOKEN}`, 'Content-Type': 'application/json' },
  })
  if (!r.ok) throw new Error(`music server: ${r.status} ${(await r.text()).trim().slice(0, 200)}`)
  return r.json()
}

const logger = new DefaultLogger()
logger.setLevel(process.env.CAST_LOG || 'info')

const player = new SpeakerPlayer({
  speaker: (body) => music('speaker', body),
  // the name comes quickly and goes along with the play command; the length takes a few seconds more
  info: async (id) => {
    try {
      const r = await fetch('https://www.youtube.com/oembed?format=json&url=' + encodeURIComponent('https://www.youtube.com/watch?v=' + id), { signal: AbortSignal.timeout(1500) })
      const j = await r.json()
      return { title: j.title, artist: j.author_name.replace(/ - Topic$/, '') }
    } catch { return { title: 'YouTube video', artist: 'YouTube' } }
  },
  length: async (id) => (await music('youtube?url=' + encodeURIComponent('https://www.youtube.com/watch?v=' + id))).songs[0].duration,
})

// the receiver's ids: whoever knows them can control it, so the file is private; "unlink" throws them away
let saved = {}
try { saved = JSON.parse(readFileSync(STORE, 'utf8')) } catch {}
const dataStore = {
  get: async (k) => saved[k] ?? null,
  set: async (k, v) => { saved[k] = v; writeFileSync(STORE + '.new', JSON.stringify(saved), { mode: 0o600 }); renameSync(STORE + '.new', STORE) },
}

// next and previous in the phone's list. It would also mark videos as watched, which needs an account: skip that
class NextVideos extends DefaultPlaylistRequestHandler { async markWatched() {} }

const app = new YouTubeApp(player, {
  screenName: NAME, brand: 'Marshall', model: 'Music server', dataStore, logger, playlistRequestHandler: new NextVideos(),
  enableAutoplayOnConnect: false, // YouTube's endless suggestions stay off until the phone turns them on
  resetPlayerOnDisconnectPolicy: RESET.ALL_EXPLICITLY_DISCONNECTED, // the phone leaving or sleeping does not stop the music
})
const die = (why) => (e) => { console.error(why, e?.message || e); process.exit(1) } // systemd starts it again
app.on('terminate', die('receiver ended:'))
app.on('error', (e) => console.error('receiver:', e.message))
await app.start().catch(die('could not start:'))
console.log(`"${NAME}" is ready for linked phones`)

let polling = false
setInterval(async () => {
  if (polling) return
  polling = true
  try { await player.poll() } catch (e) { console.error('poll:', e.message) }
  polling = false
}, 1000)

// a code works for about 5 minutes, and is asked for only when the owner wants one
const pairing = app.getPairingCodeRequestService()
let asking = null
const newCode = () => asking ??= new Promise((resolve, reject) => {
  const end = (f) => (v) => { clearTimeout(timer); pairing.stop(); pairing.removeAllListeners(); asking = null; f(v) }
  const timer = setTimeout(() => end(reject)(new Error('YouTube gave no code, try again')), 15_000)
  pairing.on('response', (code) => /^\d{6,}$/.test(code.replace(/\D/g, '')) ? end(resolve)(code.trim()) : end(reject)(new Error('YouTube gave no code, try again')))
  pairing.on('error', end(reject))
  pairing.start()
})

const same = (a, b) => { a = Buffer.from(a); b = Buffer.from(b); return a.length === b.length && timingSafeEqual(a, b) }
createServer(async (req, res) => {
  const send = (code, body) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)) }
  if (!same(req.headers.authorization || '', `Bearer ${TOKEN}`)) return send(401, { error: 'sign in first' })
  try {
    if (req.method === 'GET' && req.url === '/status') return send(200, { name: NAME, phones: app.connectedSenders.map((s) => s.name) })
    if (req.method === 'POST' && req.url === '/code') return send(200, { code: await newCode() })
    if (req.method === 'POST' && req.url === '/unlink') { // new ids after the restart: no linked phone knows them
      await app.stop().catch(() => {})
      rmSync(STORE, { force: true })
      send(200, { ok: true })
      console.log('unlinked every phone')
      return setTimeout(() => process.exit(0), 200)
    }
    send(404, { error: 'not found' })
  } catch (e) { send(502, { error: e.message }) }
}).on('error', die('api:')).listen(PORT, '127.0.0.1')

for (const s of ['SIGTERM', 'SIGINT']) process.on(s, () => { setTimeout(() => process.exit(0), 2000).unref(); app.stop().catch(() => {}).finally(() => process.exit(0)) })
