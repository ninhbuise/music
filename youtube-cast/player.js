// The cast receiver's player: YouTube on a phone picks the videos, the music server's speaker plays them.
import { Player, PLAYER_STATUSES as S } from 'yt-cast-receiver'

const MAX_FAILS = 3 // videos in a row that would not play

export class SpeakerPlayer extends Player {
  // speaker(body?) = POST a command to the music server, or GET its state; info(id) = { title, artist }; length(id) = seconds
  constructor({ speaker, info, length }) {
    super()
    Object.assign(this, { speaker, info, length })
    this.cur = null // what we play: { id, from, dur, heard }; null = the speaker is not ours
    this.st = { pos: 0, volume: 0, at: 0 }
    this.seq = 0 // commands sent, and how many are on their way: a poll that overlaps one is stale
    this.busy = 0
    this.fails = 0
    this.muted = null // the volume before a mute
  }

  async #send(body) {
    this.seq++; this.busy++
    try { return this.#take(await this.speaker(body)) } finally { this.busy-- }
  }
  #take(st) { this.st = { ...st, at: Date.now() }; return st }

  // someone may have put on other music since (the page, Dapan): then it is not ours to pause or stop
  async #ours() {
    const cur = this.cur
    if (!cur) return false
    const st = await this.speaker()
    return this.cur === cur && st.track?.id === cur.id
  }

  async doPlay(video, position) {
    const cur = this.cur = { id: 'yt:' + video.id, from: position, dur: 0, heard: false }
    try {
      const { title, artist } = await this.info(video.id)
      if (this.cur !== cur) return true // another video was picked meanwhile
      const song = { id: cur.id, title, artist, album: 'YouTube', duration: 0, source: 'https://www.youtube.com/watch?v=' + video.id, art: `https://i.ytimg.com/vi/${video.id}/mqdefault.jpg` }
      // once: the phone has the next song, not the server
      const st = await this.#send({ action: 'play', ids: [cur.id], streams: [song], pos: position, once: true })
      if (st.repeat !== 'off') await this.#send({ action: 'repeat', mode: 'off' }) // else the song never ends and the next one never comes
      this.length(video.id).then(async (dur) => {
        if (!dur || this.cur !== cur) return
        cur.dur = dur
        await this.speaker({ action: 'describe', streams: [{ ...song, duration: dur }] })
        await this.notifyExternalStateChange()
      }).catch((e) => this.logger?.warn('length:', e.message))
      return true
    } catch (e) {
      this.logger?.error('play:', e.message)
      if (this.cur === cur) this.cur = null
      return false
    }
  }
  async doPause() { return await this.#ours() && !!await this.#send({ action: 'pause' }) }
  async doResume() { return await this.#ours() && !!await this.#send({ action: 'resume' }) }
  async doStop() {
    if (await this.#ours()) await this.#send({ action: 'stop' })
    this.cur = null
    return true
  }
  async doSeek(position) {
    if (!await this.#ours()) return false
    Object.assign(this.cur, { from: position, heard: false })
    await this.#send({ action: 'seek', pos: position })
    return true
  }
  async doSetVolume({ level, muted }) {
    this.muted = muted ? level || this.muted || this.st.volume : null
    await this.#send({ action: 'volume', volume: muted ? 0 : level })
    return true
  }
  async doGetVolume() {
    const { volume } = await this.speaker()
    if (volume > 0) this.muted = null // turned up somewhere else
    return this.muted != null ? { level: this.muted, muted: true } : { level: volume, muted: false }
  }
  async doGetPosition() {
    if (!this.cur) return 0
    const { state, pos, at } = this.st
    return state === 'playing' && this.cur.heard ? pos + (Date.now() - at) / 1000 : Math.max(pos || 0, this.cur.from)
  }
  async doGetDuration() { return this.cur?.dur || 0 }

  // poll follows the speaker: the sound starting, the song ending, and what others do to it. Run it every second.
  async poll() {
    const cur = this.cur, seq = this.seq
    if (!cur || this.busy) return
    const old = this.st, st = await this.speaker()
    if (this.cur !== cur || this.seq !== seq || this.status === S.LOADING) return
    this.#take(st)
    if (st.track?.id !== cur.id) { // other music took the speaker
      this.cur = null
      return this.notifyExternalStateChange(S.STOPPED)
    }
    if (st.state === 'playing') {
      if (!cur.heard && st.pos > cur.from + 0.2) { // it takes seconds to start: tell the phone where it really is
        cur.heard = true
        this.fails = 0
        return this.notifyExternalStateChange(S.PLAYING)
      }
      if (this.status === S.PAUSED) return this.notifyExternalStateChange(S.PLAYING)
    } else if (st.state === 'paused') {
      if (this.status === S.PLAYING) return this.notifyExternalStateChange(S.PAUSED)
    } else if (st.ended || st.error) {
      if (st.error && ++this.fails >= MAX_FAILS) {
        this.fails = 0
        this.cur = null
        return this.notifyExternalStateChange(S.STOPPED)
      }
      await this.notifyExternalStateChange(S.PAUSED)
      await this.next() // false while the list is still updating: the next poll tries again
      return
    } else { // stopped by someone
      this.cur = null
      return this.notifyExternalStateChange(S.STOPPED)
    }
    if (st.volume !== old.volume) return this.notifyExternalStateChange()
  }
}
