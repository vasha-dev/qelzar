// Video playback. The server is told what this browser can play and answers
// with either the original file or an HLS conversion.
import { api, image, lastWord, session } from '../api.js';
import { h, art, episodeCode, icon, link, menu } from '../dom.js';

function profile(maxBitrate) {
  const v = document.createElement('video');
  const can = (t) => v.canPlayType(t) !== '';
  const video = [['h264', 'video/mp4; codecs="avc1.640029"'], ['hevc', 'video/mp4; codecs="hvc1.1.6.L120.90"'], ['av1', 'video/mp4; codecs="av01.0.08M.08"'], ['vp9', 'video/mp4; codecs="vp09.00.10.08"']].filter(([, t]) => can(t)).map(([c]) => c);
  const audio = [['aac', 'audio/mp4; codecs="mp4a.40.2"'], ['mp3', 'audio/mpeg'], ['ac3', 'audio/mp4; codecs="ac-3"'], ['eac3', 'audio/mp4; codecs="ec-3"'], ['flac', 'audio/mp4; codecs="flac"'], ['opus', 'audio/mp4; codecs="opus"']].filter(([, t]) => can(t)).map(([c]) => c);
  const direct = [{ Container: 'mp4,m4v,mov', Type: 'Video', VideoCodec: video.join(','), AudioCodec: audio.join(',') }];
  if (can('video/webm; codecs="vp9"')) direct.push({ Container: 'webm', Type: 'Video', VideoCodec: 'vp8,vp9,av1', AudioCodec: 'vorbis,opus' });
  return {
    MaxStreamingBitrate: maxBitrate,
    DirectPlayProfiles: direct,
    TranscodingProfiles: [{ Container: 'ts', Type: 'Video', Protocol: 'hls', Context: 'Streaming', VideoCodec: 'h264', AudioCodec: 'aac,mp3', MaxAudioChannels: '2' }],
    CodecProfiles: [{ Type: 'Video', Codec: 'h264', Conditions: [{ Condition: 'LessThanEqual', Property: 'VideoBitDepth', Value: '8' }, { Condition: 'LessThanEqual', Property: 'VideoLevel', Value: '52' }] }],
    SubtitleProfiles: [{ Format: 'vtt', Method: 'External' }],
  };
}

const QUALITY = [[200e6, 'Best'], [12e6, 'High (12 Mbps)'], [6e6, 'Medium (6 Mbps)'], [3e6, 'Low (3 Mbps)'], [1.2e6, 'Very low (1.2 Mbps)']];

function clock(s) {
  s = Math.max(0, Math.floor(s || 0));
  const m = Math.floor(s / 60);
  const two = (n) => String(n).padStart(2, '0');
  return m >= 60 ? `${Math.floor(m / 60)}:${two(m % 60)}:${two(s % 60)}` : `${m}:${two(s % 60)}`;
}

// Track names in plain words. Numbers tell apart tracks that would read the same.
function named(streams) {
  const base = streams.map((s) => [s.LocalizedLanguage || s.Title || 'Unknown language', s.IsForced && 'foreign parts only', s.IsHearingImpaired && 'with sound descriptions',
    s.Type === 'Audio' && ({ 1: 'mono', 2: 'stereo', 6: '5.1 surround', 8: '7.1 surround' }[s.Channels] || ''), s.LocalizedLanguage && s.Title].filter(Boolean).join(', '));
  return streams.map((s, i) => [s, base.filter((b) => b === base[i]).length > 1 ? `${base[i]} (${base.slice(0, i + 1).filter((b) => b === base[i]).length})` : base[i]]);
}

export async function player(id, from) {
  const userId = session.user.Id;
  const item = await api(`/Items/${id}`, { query: { userId } });
  const episode = item.Type === 'Episode';
  const near = episode ? await api(`/Shows/${item.SeriesId}/Episodes`, { query: { userId, adjacentTo: id } }).catch(() => null) : null;
  const next = near?.Items[near.Items.findIndex((x) => x.Id === id) + 1] || null;
  const total = item.RunTimeTicks / 1e7;

  const video = h('video', { autoplay: true, playsinline: true });
  const choice = { audio: undefined, subtitle: undefined, bitrate: Number(localStorage.getItem('qelzar.bitrate')) || QUALITY[0][0] };
  let source = null;
  let playSession = null;
  let hls = null;
  let started = false;
  let gone = false;

  const ticks = () => Math.round((video.currentTime || 0) * 1e7);
  const report = () => ({ ItemId: id, MediaSourceId: id, PlaySessionId: playSession, PositionTicks: ticks(), IsPaused: video.paused, IsMuted: video.muted, CanSeek: true,
    PlayMethod: source?.TranscodingUrl ? 'Transcode' : 'DirectPlay', AudioStreamIndex: source?.DefaultAudioStreamIndex, SubtitleStreamIndex: source?.DefaultSubtitleStreamIndex });
  const leavePage = () => { location.hash = `#/item/${episode ? item.SeriesId : id}`; };

  // Controls

  const icons = (b, name, label) => { if (b.dataset.i === name) return; b.dataset.i = name; b.replaceChildren(icon(name, b.classList.contains('big') ? 30 : 23)); b.setAttribute('aria-label', label); b.title = label; };
  const control = (name, label, fn, cls = '') => { const b = h('button', { type: 'button', class: `round ${cls}`, onclick: fn }); icons(b, name, label); return b; };
  const bump = (name) => { box.querySelector('.bump')?.remove(); box.append(h('div', { class: 'bump', onanimationend: (e) => e.target.remove() }, icon(name, 38))); };
  const toggle = () => { if (video.paused) video.play().catch(() => {}); else video.pause(); };
  const skip = (s) => { video.currentTime = Math.min(Math.max(0, video.currentTime + s), (video.duration || total) - 0.5); };
  const full = () => {
    if (document.fullscreenElement) document.exitFullscreen();
    else if (box.requestFullscreen) box.requestFullscreen();
    else video.webkitEnterFullscreen?.(); // iPhone
  };

  const playButton = control('play', 'Play', toggle, 'big');
  const at = h('i', { class: 'at' });
  const loaded = h('i', { class: 'loaded' });
  const tip = h('output', null, '0:00');
  const slider = h('input', { type: 'range', min: 0, max: Math.floor(total), step: 1, value: '0', 'aria-label': 'Position' });
  const seek = h('div', { class: 'seek' }, h('div', { class: 'track' }, loaded, at), slider, tip);
  const time = h('span', { class: 'time' });
  let dragging = false;
  slider.addEventListener('input', () => { dragging = true; draw(Number(slider.value)); });
  slider.addEventListener('change', () => { dragging = false; video.currentTime = Number(slider.value); });
  seek.addEventListener('pointermove', (e) => {
    const r = seek.getBoundingClientRect();
    const f = Math.min(1, Math.max(0, (e.clientX - r.left) / r.width));
    tip.style.left = `${f * 100}%`;
    tip.textContent = clock(f * total);
  });
  function draw(t) {
    at.style.width = `${(t / total) * 100}%`;
    time.textContent = `${clock(t)} / ${clock(total)}`;
    slider.setAttribute('aria-valuetext', `${clock(t)} of ${clock(total)}`);
    if (!dragging) slider.value = String(Math.floor(t));
  }
  const mute = control('volume-2', 'Mute', () => { video.muted = !video.muted; });
  const level = h('input', { type: 'range', min: 0, max: 1, step: 0.05, value: '1', 'aria-label': 'Volume', oninput: () => { video.volume = Number(level.value); video.muted = false; } });
  const paintVolume = () => {
    const v = video.muted ? 0 : video.volume;
    level.value = String(v);
    level.style.setProperty('--v', `${v * 100}%`);
    icons(mute, v ? 'volume-2' : 'volume-x', v ? 'Mute' : 'Unmute');
    localStorage.setItem('qelzar.volume', String(video.volume));
  };
  video.volume = Number(localStorage.getItem('qelzar.volume') ?? 1);

  const option = (label, on, pick) => h('button', { type: 'button', role: 'menuitemradio', 'aria-checked': String(on), onclick: () => { pick(); load(video.currentTime).catch((x) => fault(x.message)); } }, icon('check', 18), label);
  const of = (type) => (source?.MediaStreams || []).filter((s) => s.Type === type);
  const tracks = menu(control('captions', 'Audio and subtitles', () => {}), () => {
    const current = source?.DefaultSubtitleStreamIndex ?? -1;
    const sound = of('Audio');
    return [h('header', null, 'Subtitles'), option('Off', current < 0, () => { choice.subtitle = -1; }), ...named(of('Subtitle')).map(([s, name]) => option(name, s.Index === current, () => { choice.subtitle = s.Index; })),
      ...(sound.length > 1 ? [h('header', null, 'Audio'), ...named(sound).map(([s, name]) => option(name, s.Index === source.DefaultAudioStreamIndex, () => { choice.audio = s.Index; }))] : [])];
  });
  const quality = menu(control('sliders-horizontal', 'Quality', () => {}), () => [h('header', null, 'Quality'), ...QUALITY.map(([v, label]) => option(label, v === choice.bitrate, () => { choice.bitrate = v; localStorage.setItem('qelzar.bitrate', v); }))]);
  const fullButton = control('maximize', 'Full screen', full);
  const pip = document.pictureInPictureEnabled && control('picture-in-picture-2', 'Small window', () => (document.pictureInPictureElement ? document.exitPictureInPicture() : video.requestPictureInPicture().catch(() => {})), 'wide-only');
  const go = (n) => { location.hash = `#/play/${n.Id}/0`; };

  const box = h('div', { class: 'player waiting' }, video, h('div', { class: 'veil' }), h('div', { class: 'wait-mark' }, h('span', { class: 'spin' }, icon('loader-circle', 52))),
    h('div', { class: 'head' }, control('arrow-left', 'Back', leavePage), h('div', null, h('strong', null, episode ? item.SeriesName : item.Name), episode && h('div', { class: 'small muted' }, `${episodeCode(item)}  ${item.Name}`))),
    h('div', { class: 'controls' }, seek, h('div', { class: 'buttons' }, playButton, control('rotate-ccw', 'Back 10 seconds', () => skip(-10)), control('rotate-cw', 'On 10 seconds', () => skip(10)),
      next && control('skip-forward', `Next: ${next.Name}`, () => go(next)), h('div', { class: 'volume' }, mute, level), time, h('span', { class: 'grow' }), tracks, quality, pip, fullButton)));

  let idle;
  const awake = () => {
    box.classList.remove('idle');
    clearTimeout(idle);
    idle = setTimeout(() => { if (!video.paused && !dragging && !box.querySelector('[aria-expanded=true], .controls :focus-visible, .buttons:hover, .seek:hover')) box.classList.add('idle'); }, 2800);
  };
  for (const e of ['pointermove', 'keydown', 'pointerdown', 'focusin']) box.addEventListener(e, awake);

  // A click pauses; on touch screens the first tap only brings up the controls.
  let hidden = false;
  video.addEventListener('pointerdown', () => { hidden = box.classList.contains('idle'); }, true);
  video.addEventListener('click', () => { if (matchMedia('(hover: none)').matches) { if (!hidden) box.classList.add('idle'); return; } bump(video.paused ? 'play' : 'pause'); toggle(); });
  video.addEventListener('dblclick', full);
  const keys = (e) => {
    if (e.ctrlKey || e.metaKey || e.altKey || box.querySelector('.menu > div')) return;
    const onButton = e.target.closest?.('button, a');
    const does = { k: toggle, ' ': onButton ? null : toggle, ArrowLeft: () => skip(-10), ArrowRight: () => skip(10), j: () => skip(-10), l: () => skip(10), f: full, m: () => { video.muted = !video.muted; },
      ArrowUp: () => { video.volume = Math.min(1, video.volume + 0.1); }, ArrowDown: () => { video.volume = Math.max(0, video.volume - 0.1); }, n: next && (() => go(next)), Escape: document.fullscreenElement ? null : leavePage }[e.key];
    if (does) { e.preventDefault(); awake(); does(); }
  };
  document.addEventListener('keydown', keys);

  function fault(message) {
    box.classList.remove('waiting');
    box.querySelector('.fault')?.remove();
    box.append(h('div', { class: 'fault', role: 'alert' }, h('h2', null, 'This does not play'), h('span', { class: 'muted' }, message), h('div', { class: 'row' }, h('button', { class: 'primary', onclick: () => { box.querySelector('.fault').remove(); load(video.currentTime).catch((x) => fault(x.message)); } }, 'Try again'), h('button', { onclick: leavePage }, 'Go back'))));
  }

  async function load(start) {
    box.classList.add('waiting');
    if (playSession) await api('/Videos/ActiveEncodings', { method: 'DELETE', query: { playSessionId: playSession } }).catch(() => {});
    const info = await api(`/Items/${id}/PlaybackInfo`, { method: 'POST', query: { userId }, body: { UserId: userId, DeviceProfile: profile(choice.bitrate), MaxStreamingBitrate: choice.bitrate,
      AudioStreamIndex: choice.audio, SubtitleStreamIndex: choice.subtitle } });
    if (gone) return;
    [source] = info.MediaSources;
    playSession = info.PlaySessionId;
    hls?.destroy();
    hls = null;
    video.querySelectorAll('track').forEach((t) => t.remove());
    const jump = () => { if (start) video.addEventListener('loadedmetadata', () => { video.currentTime = start; }, { once: true }); };
    if (source.SupportsDirectPlay) {
      video.src = `/Videos/${id}/stream.${source.Container}?static=true&mediaSourceId=${id}`;
      jump();
    } else if (source.TranscodingUrl) {
      const { default: Hls } = await import('/vendor/hls.js');
      if (gone) return;
      if (Hls.isSupported()) {
        hls = new Hls({ startPosition: start || 0, maxBufferLength: 40, fragLoadPolicy: { default: { maxTimeToFirstByteMs: 60000, maxLoadTimeMs: 90000, timeoutRetry: { maxNumRetry: 2, retryDelayMs: 0, maxRetryDelayMs: 0 }, errorRetry: { maxNumRetry: 3, retryDelayMs: 1000, maxRetryDelayMs: 4000 } } } });
        hls.on(Hls.Events.ERROR, (_, e) => {
          if (!e.fatal) return;
          if (e.type === Hls.ErrorTypes.MEDIA_ERROR && !hls.healed) { hls.healed = true; hls.recoverMediaError(); return; }
          fault('It could not be converted for this browser. The server log has the details.');
        });
        hls.loadSource(source.TranscodingUrl);
        hls.attachMedia(video);
      } else {
        video.src = source.TranscodingUrl;
        jump();
      }
    } else {
      fault('This browser cannot play the file, and it cannot be converted either.');
      return;
    }
    const sub = source.MediaStreams.find((s) => s.Type === 'Subtitle' && s.Index === source.DefaultSubtitleStreamIndex);
    if (sub?.DeliveryUrl) {
      const t = h('track', { kind: 'subtitles', label: sub.DisplayTitle, srclang: sub.Language || 'und', src: sub.DeliveryUrl, default: true });
      video.append(t);
      t.track.mode = 'showing';
    }
    video.play().catch(() => {}); // the browser may insist on a click first
  }

  // Playback events

  const progress = () => { if (started && !video.ended) api('/Sessions/Playing/Progress', { method: 'POST', body: report() }).catch(() => {}); };
  video.addEventListener('timeupdate', () => {
    if (!dragging) draw(video.currentTime);
    if (next && total - video.currentTime < 20 && total > 120) upNext();
  });
  video.addEventListener('progress', () => { const b = video.buffered; if (b.length) loaded.style.width = `${(b.end(b.length - 1) / total) * 100}%`; });
  video.addEventListener('waiting', () => box.classList.add('waiting'));
  video.addEventListener('volumechange', paintVolume);
  video.addEventListener('playing', () => {
    box.classList.remove('waiting');
    awake();
    if (!started) { started = true; api('/Sessions/Playing', { method: 'POST', body: report() }).catch(() => {}); }
  });
  video.addEventListener('canplay', () => box.classList.remove('waiting'));
  video.addEventListener('play', () => icons(playButton, 'pause', 'Pause'));
  video.addEventListener('pause', () => { icons(playButton, 'play', 'Play'); awake(); progress(); });
  video.addEventListener('error', () => { if (!hls && video.error && !gone) fault('The video stopped because of an error.'); });
  video.addEventListener('ended', () => { if (gone) return; if (next && !dismissed) go(next); else leavePage(); });
  const onFull = () => icons(fullButton, document.fullscreenElement ? 'minimize' : 'maximize', document.fullscreenElement ? 'Leave full screen' : 'Full screen');
  document.addEventListener('fullscreenchange', onFull);

  let dismissed = false;
  let offer = null;
  function upNext() {
    if (dismissed || offer) return;
    offer = h('div', { class: 'upnext', role: 'dialog', 'aria-label': 'Next episode' }, art(image(next, 'Primary', 380), episodeCode(next), { wide: true }),
      h('div', null, h('span', { class: 'small muted' }, 'Up next'), h('h3', null, `${episodeCode(next)}  ${next.Name}`)),
      h('div', { class: 'row' }, link('Play now', `#/play/${next.Id}/0`, 'primary sm', 'play'), h('button', { class: 'sm', onclick: () => { dismissed = true; offer.remove(); } }, 'Not now')));
    box.append(offer);
  }
  video.addEventListener('seeked', () => { if (offer && total - video.currentTime > 25) { offer.remove(); offer = null; } });

  const timer = setInterval(progress, 10000);
  const stop = () => {
    if (gone) return;
    gone = true;
    clearInterval(timer);
    clearTimeout(idle);
    document.removeEventListener('keydown', keys);
    document.removeEventListener('fullscreenchange', onFull);
    window.removeEventListener('pagehide', stop);
    if (document.fullscreenElement && !location.hash.startsWith('#/play')) document.exitFullscreen().catch(() => {});
    if (started || playSession) lastWord('/Sessions/Playing/Stopped', { ...report(), PositionTicks: video.ended ? item.RunTimeTicks : ticks(), Failed: !started });
    hls?.destroy();
    video.removeAttribute('src');
    video.load();
  };
  window.addEventListener('pagehide', stop);

  const begin = from !== undefined ? Number(from) : (item.UserData.PlaybackPositionTicks || 0) / 1e7;
  draw(begin);
  paintVolume();
  await load(begin);
  return { el: box, leave: stop, title: item.Name };
}
