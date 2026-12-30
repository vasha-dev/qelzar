// Follows requests and downloads, so that progress can be shown anywhere.
import { qz, session } from './api.js';
import { h, bytes, link, toast } from './dom.js';

let now = null;
let timer;
const watchers = new Set();

async function tick() {
  clearTimeout(timer);
  if (session.token && !document.hidden) {
    try {
      const [requests, downloads] = await Promise.all([qz('requests'), qz('downloads')]);
      announce(now?.requests, requests);
      now = { requests, downloads };
      for (const fn of watchers) fn(now);
    } catch { /* the next round may work */ }
  }
  clearTimeout(timer);
  timer = setTimeout(tick, watchers.size > 1 ? 2000 : 8000); // the frame's badge always watches
}
document.addEventListener('visibilitychange', () => { if (!document.hidden) tick(); });

// Says so when something requested has arrived, wherever the user is.
function announce(before, after) {
  for (const r of after) {
    const old = before?.find((o) => o.id === r.id);
    if (old && Object.keys(r.done).length > Object.keys(old.done).length && r.status !== old.status) toast(`${r.title} is ready to watch.`);
  }
}

// Calls fn with { requests, downloads } now and after every change.
export function follow(fn) {
  watchers.add(fn);
  if (now) fn(now);
  tick();
  return () => watchers.delete(fn);
}
export const refresh = tick;

// The server's wording for a request that has nowhere to be searched for.
export const needsSite = (r) => r.status === 'waiting' && r.message.startsWith('Add a site');

function timeLeft(size, done, speed) {
  if (!speed) return '';
  const m = (size - done) / speed / 60;
  return m < 1.5 ? 'about a minute left' : m < 90 ? `${Math.round(m)} min left` : `${Math.round(m / 60)} h left`;
}

// Sums up one request in the user's terms: what is happening, and how far it is.
export function summary(r, downloads) {
  const mine = downloads.filter((d) => d.requestId === r.id);
  const active = mine.filter((d) => d.state !== 'seeding');
  const total = active.reduce((n, d) => n + d.size, 0);
  const done = active.reduce((n, d) => n + d.done, 0);
  const speed = active.reduce((n, d) => n + d.speed, 0);
  const have = Object.keys(r.done).filter((u) => u !== 'movie' && (!r.seasons?.length || r.seasons.includes(Number(u.slice(1, 3))))).length;
  const episodes = r.kind === 'series' && r.total ? `${Math.min(have, r.total)} of ${r.total} episodes` : '';
  const s = { active, sharing: mine.filter((d) => d.state === 'seeding'), percent: total ? Math.min(99, Math.floor((done / total) * 100)) : 0, episodes, cls: '', busy: false };
  if (active.length) {
    const moving = active.some((d) => d.state === 'downloading');
    s.group = 'active';
    s.label = moving ? 'Downloading' : active.some((d) => d.state === 'fetching') ? 'Connecting' : 'Waiting for its turn';
    s.busy = !moving;
    s.detail = moving ? [`${bytes(done)} of ${bytes(total)}`, speed > 2000 ? `${bytes(speed)}/s` : '', timeLeft(total, done, speed)].filter(Boolean).join(', ') : '';
  } else if (r.status === 'waiting') {
    s.group = 'waiting';
    s.cls = 'wait';
    s.label = needsSite(r) ? 'Needs a site' : 'Not found yet';
    const at = new Date(r.nextSearch);
    s.detail = needsSite(r) ? 'Add a site and the search starts by itself.' : `${r.message}${at > new Date() ? ` Next try at ${at.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}.` : ''}`;
  } else if (r.status === 'available') {
    s.group = 'done';
    s.cls = 'good';
    s.label = r.kind === 'series' ? (r.finished ? 'Complete' : 'Up to date') : 'Ready to watch';
    s.detail = r.kind === 'series' && !r.finished ? 'New episodes are fetched as they air.' : '';
  } else {
    s.group = 'active';
    s.label = 'Searching your sites';
    s.busy = true;
    s.detail = '';
  }
  return s;
}

export const meter = (s, name) => h('div', { class: `meter ${s.busy ? 'busy' : ''}`, role: 'progressbar', 'aria-label': `Progress of ${name}`, 'aria-valuenow': s.busy ? null : s.percent }, h('i', { style: `width:${s.percent}%` }));

// A block that keeps showing the state of one request. ended() runs when it arrives.
export function progress(requestId, ended) {
  const box = h('div', { class: 'state', 'aria-live': 'off' });
  let shown = '';
  let was = '';
  const stop = follow(({ requests, downloads }) => {
    const r = requests.find((x) => x.id === requestId);
    if (!r) return;
    const s = summary(r, downloads);
    if (was && was !== 'done' && s.group === 'done') ended?.();
    was = s.group;
    const key = JSON.stringify([s.label, s.percent, s.detail, s.busy, s.episodes]);
    if (key === shown) return;
    shown = key;
    box.replaceChildren(h('div', { class: 'row' }, h('strong', { class: `grow ${s.cls}` }, s.label), s.group === 'active' && !s.busy && h('strong', null, `${s.percent}%`)),
      ...(s.group === 'active' ? [meter(s, r.title)] : []),
      ...([s.episodes, s.detail].filter(Boolean).length ? [h('span', { class: 'muted small' }, [s.episodes, s.detail].filter(Boolean).join('. '))] : []),
      ...(needsSite(r) && session.isAdmin ? [h('div', null, link('Add a site', '#/settings/sites', 'primary sm'))] : []));
  });
  return { el: box, stop };
}
