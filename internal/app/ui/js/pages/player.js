// Video playback. The server is told what this browser can play and answers
// with either the original file or an HLS conversion.
import { api, lastWord, session } from '../api.js';
import { h, episodeCode } from '../dom.js';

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

const QUALITY = [[200e6, 'Original quality'], [12e6, '12 Mbps'], [6e6, '6 Mbps'], [3e6, '3 Mbps'], [1.2e6, '1.2 Mbps']];

export async function player(id, from) {
  const userId = session.user.Id;
  const item = await api(`/Items/${id}`, { query: { userId } });
  const video = h('video', { controls: true, autoplay: true, playsinline: true });
  const box = h('div', { class: 'player' });
  const choice = { audio: undefined, subtitle: undefined, bitrate: Number(localStorage.getItem('qelzar.bitrate')) || QUALITY[0][0] };
  let source = null;
  let playSession = null;
  let hls = null;
  let started = false;
  let gone = false;

  const ticks = () => Math.round((video.currentTime || 0) * 1e7);
  const report = () => ({ ItemId: id, MediaSourceId: id, PlaySessionId: playSession, PositionTicks: ticks(), IsPaused: video.paused, IsMuted: video.muted, CanSeek: true,
    PlayMethod: source?.TranscodingUrl ? 'Transcode' : 'DirectPlay', AudioStreamIndex: source?.DefaultAudioStreamIndex, SubtitleStreamIndex: source?.DefaultSubtitleStreamIndex });

  function fault(message) {
    box.querySelector('.fault')?.remove();
    box.append(h('div', { class: 'fault', role: 'alert' }, h('span', null, message), h('button', { onclick: () => { box.querySelector('.fault').remove(); load(video.currentTime); } }, 'Try again')));
  }

  async function load(at) {
    if (playSession) await api('/Videos/ActiveEncodings', { method: 'DELETE', query: { playSessionId: playSession } }).catch(() => {});
    const info = await api(`/Items/${id}/PlaybackInfo`, { method: 'POST', query: { userId }, body: { UserId: userId, DeviceProfile: profile(choice.bitrate), MaxStreamingBitrate: choice.bitrate,
      AudioStreamIndex: choice.audio, SubtitleStreamIndex: choice.subtitle } });
    if (gone) return;
    [source] = info.MediaSources;
    playSession = info.PlaySessionId;
    hls?.destroy();
    hls = null;
    video.querySelectorAll('track').forEach((t) => t.remove());
    if (source.SupportsDirectPlay) {
      video.src = `/Videos/${id}/stream.${source.Container}?static=true&mediaSourceId=${id}`;
      if (at) video.addEventListener('loadedmetadata', () => { video.currentTime = at; }, { once: true });
    } else if (source.TranscodingUrl) {
      const { default: Hls } = await import('/vendor/hls.js');
      if (gone) return;
      if (Hls.isSupported()) {
        hls = new Hls({ startPosition: at || 0, maxBufferLength: 40, fragLoadPolicy: { default: { maxTimeToFirstByteMs: 60000, maxLoadTimeMs: 90000, timeoutRetry: { maxNumRetry: 2, retryDelayMs: 0, maxRetryDelayMs: 0 }, errorRetry: { maxNumRetry: 3, retryDelayMs: 1000, maxRetryDelayMs: 4000 } } } });
        hls.on(Hls.Events.ERROR, (_, e) => {
          if (!e.fatal) return;
          if (e.type === Hls.ErrorTypes.MEDIA_ERROR && !hls.healed) { hls.healed = true; hls.recoverMediaError(); return; }
          fault('This video could not be converted. The server log has the details.');
        });
        hls.loadSource(source.TranscodingUrl);
        hls.attachMedia(video);
      } else {
        video.src = source.TranscodingUrl;
        if (at) video.addEventListener('loadedmetadata', () => { video.currentTime = at; }, { once: true });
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
    menus();
    video.play().catch(() => {}); // the browser may insist on a click first
  }

  const over = h('div', { class: 'over' });
  function menus() {
    const pick = (label, options, value, set) => options.length > 1 && h('select', { 'aria-label': label, value: String(value), onchange: (e) => { set(Number(e.target.value)); load(video.currentTime).catch((x) => fault(x.message)); } },
      options.map(([v, t]) => h('option', { value: String(v) }, t)));
    const of = (type) => source.MediaStreams.filter((s) => s.Type === type).map((s) => [s.Index, s.DisplayTitle]);
    const subs = of('Subtitle');
    over.replaceChildren(...[h('button', { onclick: () => leavePage() }, 'Back'),
      h('strong', { class: 'grow' }, item.SeriesName ? `${item.SeriesName}, ${episodeCode(item)} ${item.Name}` : item.Name),
      pick('Audio', of('Audio'), source.DefaultAudioStreamIndex, (v) => { choice.audio = v; }),
      subs.length > 0 && pick('Subtitles', [[-1, 'No subtitles'], ...subs], source.DefaultSubtitleStreamIndex ?? -1, (v) => { choice.subtitle = v; }),
      pick('Quality', QUALITY, choice.bitrate, (v) => { choice.bitrate = v; localStorage.setItem('qelzar.bitrate', v); })].filter(Boolean));
  }

  const leavePage = () => { location.hash = `#/item/${item.SeriesId && item.Type === 'Episode' ? item.SeriesId : id}`; };

  let idle;
  const awake = () => {
    box.classList.remove('idle');
    clearTimeout(idle);
    idle = setTimeout(() => { if (!video.paused && !over.contains(document.activeElement)) box.classList.add('idle'); }, 3000);
  };
  for (const e of ['mousemove', 'keydown', 'touchstart']) box.addEventListener(e, awake);
  const keys = (e) => {
    if (e.target.tagName === 'SELECT') return;
    if (e.key === 'Escape' && !document.fullscreenElement) leavePage();
    if (e.key === 'f') { if (document.fullscreenElement) document.exitFullscreen(); else box.requestFullscreen?.(); }
  };
  document.addEventListener('keydown', keys);

  video.addEventListener('playing', () => {
    awake();
    if (!started) { started = true; api('/Sessions/Playing', { method: 'POST', body: report() }).catch(() => {}); }
  });
  const progress = () => { if (started && !video.ended) api('/Sessions/Playing/Progress', { method: 'POST', body: report() }).catch(() => {}); };
  video.addEventListener('pause', () => { awake(); progress(); });
  video.addEventListener('error', () => { if (!hls && video.error) fault('The video stopped because of an error.'); });
  video.addEventListener('ended', async () => {
    if (item.Type === 'Episode') {
      const near = await api(`/Shows/${item.SeriesId}/Episodes`, { query: { userId, adjacentTo: id } }).catch(() => null);
      const next = near?.Items[near.Items.findIndex((x) => x.Id === item.Id) + 1];
      if (next && !gone) { location.hash = `#/play/${next.Id}/0`; return; }
    }
    if (!gone) leavePage();
  });
  const timer = setInterval(progress, 10000);

  const stop = () => {
    if (gone) return;
    gone = true;
    clearInterval(timer);
    clearTimeout(idle);
    document.removeEventListener('keydown', keys);
    window.removeEventListener('pagehide', stop);
    if (started || playSession) lastWord('/Sessions/Playing/Stopped', { ...report(), PositionTicks: video.ended ? item.RunTimeTicks : ticks(), Failed: !started });
    hls?.destroy();
    video.removeAttribute('src');
    video.load();
  };
  window.addEventListener('pagehide', stop);

  box.append(video, over);
  const at = from !== undefined ? Number(from) : (item.UserData.PlaybackPositionTicks || 0) / 1e7;
  await load(at);
  return { el: box, leave: stop };
}
