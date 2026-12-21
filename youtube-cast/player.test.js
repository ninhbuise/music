import { test } from 'node:test'
import assert from 'node:assert/strict'
import { PLAYER_STATUSES as S } from 'yt-cast-receiver'
import { SpeakerPlayer } from './player.js'

const A = { id: 'aaaaaaaaaaa' }
const log = { info() {}, debug() {}, warn() {}, error() {} }

function setup() {
  const spk = { state: 'stopped', pos: 0, volume: 40, repeat: 'all', track: { id: 'file1' } }, sent = []
  const p = new SpeakerPlayer({
    speaker: async (b) => {
      if (b) sent.push(b.action)
      if (b?.action === 'play') Object.assign(spk, { state: 'playing', pos: b.pos, track: { id: b.ids[0] }, once: b.once, ended: false, error: '' })
      if (b?.action === 'pause') spk.state = 'paused'
      if (b?.action === 'resume') spk.state = 'playing'
      if (b?.action === 'stop') spk.state = 'stopped'
      if (b?.action === 'seek') spk.pos = b.pos
      if (b?.action === 'volume') spk.volume = b.volume
      if (b?.action === 'repeat') spk.repeat = b.mode
      return { ...spk }
    },
    info: async () => ({ title: 'T', artist: 'A' }), length: async () => 100,
  })
  p.setLogger(log); p.queue.setLogger(log); p.queue.setRequestHandler({ reset() {} })
  p.nexts = 0
  p.next = async () => { p.nexts++; return true }
  return { p, spk, sent }
}

test('plays from the asked position, turns repeat off, learns the length', async () => {
  const { p, spk, sent } = setup()
  assert.equal(await p.play(A, 30), true)
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(sent, ['play', 'repeat', 'describe'])
  assert.equal(spk.pos, 30)
  assert.equal(spk.once, true) // no suggestions from the server between the phone's songs
  assert.equal(await p.getDuration(), 100)
  assert.equal(await p.getPosition(), 30) // the clock waits for the sound
  spk.pos = 31; await p.poll()
  assert.ok(await p.getPosition() >= 31)
})

test('the end of a song brings the next; a stop by someone else does not', async () => {
  const { p, spk } = setup()
  await p.play(A); Object.assign(spk, { state: 'stopped', ended: true }); await p.poll()
  assert.equal(p.nexts, 1)
  await p.play(A); spk.state = 'stopped'; spk.ended = false; await p.poll()
  assert.equal(p.nexts, 1); assert.equal(p.status, S.STOPPED)
})

test('gives up after three videos in a row that fail', async () => {
  const { p, spk } = setup()
  for (let i = 0; i < 3; i++) { await p.play(A); Object.assign(spk, { state: 'stopped', error: 'blocked' }); await p.poll() }
  assert.equal(p.nexts, 2); assert.equal(p.status, S.STOPPED)
})

test('leaves the speaker alone once other music plays on it', async () => {
  const { p, spk, sent } = setup()
  await p.play(A); spk.track = { id: 'file1' }; sent.length = 0
  assert.equal(await p.pause(), false)
  await p.poll(); assert.equal(p.status, S.STOPPED)
  await p.reset(); assert.deepEqual(sent, []); assert.equal(spk.state, 'playing')
})

test('pausing on the page shows on the phone; mute keeps the level', async () => {
  const { p, spk } = setup()
  await p.play(A); spk.state = 'paused'; await p.poll(); assert.equal(p.status, S.PAUSED)
  await p.resume(); assert.equal(spk.state, 'playing')
  await p.setVolume({ level: 40, muted: true }); assert.equal(spk.volume, 0)
  assert.deepEqual(await p.getVolume(), { level: 40, muted: true })
  await p.setVolume({ level: 40, muted: false }); assert.deepEqual(await p.getVolume(), { level: 40, muted: false })
})
