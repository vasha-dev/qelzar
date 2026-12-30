import { qz, session } from '../api.js';
import { h, art, button, bytes, confirmDialog, empty, link, section, toast } from '../dom.js';

const STATES = { queued: 'Waiting for a free slot', fetching: 'Looking for people who share it', downloading: 'Downloading', seeding: 'Sharing' };

function eta(d) {
  if (!d.speed || d.state !== 'downloading') return '';
  const s = (d.size - d.done) / d.speed;
  return s < 90 ? 'about a minute left' : s < 5400 ? `about ${Math.round(s / 60)} min left` : `about ${Math.round(s / 3600)} h left`;
}

export async function activity() {
  const el = h('div');
  const known = new Map();

  function downloadRow(d) {
    const pct = d.size ? Math.min(100, (d.done / d.size) * 100) : 0;
    const facts = d.state === 'seeding' ? [`${bytes(d.sent)} shared`] : [d.size ? `${bytes(d.done)} of ${bytes(d.size)}` : '', d.speed ? `${bytes(d.speed)}/s` : '', `${d.peers} peers`, eta(d)];
    return h('div', { class: 'item' }, h('div', { class: 'body' },
      h('div', { class: 'row' }, h('strong', null, d.title), h('span', { class: d.state === 'seeding' ? 'good' : 'muted' }, STATES[d.state])),
      h('span', { class: 'muted small break' }, `${d.release} (${d.site})`),
      d.state !== 'seeding' && h('div', { class: 'meter', role: 'progressbar', 'aria-valuenow': Math.round(pct), 'aria-label': `Progress of ${d.title}` }, h('i', { style: `width:${pct}%` })),
      h('span', { class: 'muted small' }, facts.filter(Boolean).join(', '))),
      session.isAdmin && button(d.state === 'seeding' ? 'Stop sharing' : 'Cancel', async () => {
        if (d.state !== 'seeding' && !await confirmDialog('Cancel this download?', 'What has been downloaded is deleted, and qelzar looks for a different release.', 'Cancel download')) return;
        await qz(`downloads/${d.hash}`, { method: 'DELETE' });
        await update();
      }));
  }

  function requestRow(r) {
    const done = Object.keys(r.done || {}).filter((u) => u !== 'movie' && (!r.seasons?.length || r.seasons.includes(Number(u.slice(1, 3))))).length;
    const what = r.kind === 'movie' ? 'Film' : `${r.seasons?.length ? `Season ${r.seasons.join(', ')}` : 'Whole series'}${r.total ? `, ${Math.min(done, r.total)} of ${r.total} episodes` : ''}`;
    const [label, cls] = { searching: ['Searching the sites', 'muted'], downloading: ['Downloading', ''], waiting: ['Not found yet', 'bad'], available: ['In your library', 'good'] }[r.status];
    const next = r.status === 'waiting' && new Date(r.nextSearch) > new Date() ? ` Looks again at ${new Date(r.nextSearch).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}.` : '';
    const mine = session.isAdmin || r.userId === session.user.Id;
    return h('div', { class: 'item' }, h('a', { class: 'thumb tall', href: `#/title/${r.kind}/${r.provider}/${r.providerId}`, 'aria-label': r.title }, art(r.poster, '')),
      h('div', { class: 'body' }, h('div', { class: 'row' }, h('strong', null, r.title), h('span', { class: 'muted' }, r.year || ''), h('span', { class: cls }, label)),
        h('span', { class: 'muted small' }, `${what}. Requested by ${r.userName}.`), r.message && h('span', { class: 'small' }, r.message + next)),
      mine && r.status === 'waiting' && button('Search now', async () => { await qz(`requests/${r.id}/retry`, { method: 'POST' }); await update(); }),
      mine && button(r.finished ? 'Clear' : 'Withdraw', async () => {
        if (!r.finished && !await confirmDialog(`Withdraw ${r.title}?`, 'Unfinished downloads are cancelled. Files already in your library stay.', 'Withdraw')) return;
        await qz(`requests/${r.id}`, { method: 'DELETE' });
        await update();
      }, 'plain'));
  }

  // Only rows that changed are rebuilt, so buttons keep their focus.
  const row = (key, data, make) => {
    const json = JSON.stringify(data);
    const old = known.get(key);
    if (old?.json === json) return old.el;
    const fresh = make(data);
    known.set(key, { json, el: fresh });
    return fresh;
  };

  const lists = { active: h('div', { class: 'list' }), sharing: h('div', { class: 'list' }), requests: h('div', { class: 'list' }) };
  const parts = { active: section('Downloads', lists.active), requests: section('Requests', lists.requests), sharing: section('Sharing', lists.sharing) };
  const none = empty('No requests yet', 'Pick a film or series and qelzar finds, downloads and files it for you.', link('Find something', '#/discover', 'primary'));
  const sync = (box, rows) => {
    rows.forEach((r, i) => { if (box.children[i] !== r) box.insertBefore(r, box.children[i] || null); });
    while (box.children.length > rows.length) box.lastChild.remove();
  };
  async function update() {
    const [rs, ds] = await Promise.all([qz('requests'), qz('downloads')]);
    sync(lists.active, ds.filter((d) => d.state !== 'seeding').map((d) => row(`d${d.hash}`, d, downloadRow)));
    sync(lists.sharing, ds.filter((d) => d.state === 'seeding').map((d) => row(`d${d.hash}`, d, downloadRow)));
    sync(lists.requests, rs.map((r) => row(`r${r.id}`, r, requestRow)));
    for (const k of Object.keys(parts)) parts[k].hidden = !lists[k].children.length;
    none.hidden = rs.length + ds.length > 0;
  }
  await update();
  let failing = false;
  const timer = setInterval(() => {
    if (document.hidden) return;
    update().then(() => { failing = false; }).catch((e) => { if (!failing) toast(e.message); failing = true; });
  }, 2000);
  el.append(h('h1', { style: 'margin-bottom:26px' }, 'Activity'), none, parts.active, parts.requests, parts.sharing);
  return { el, leave: () => clearInterval(timer) };
}
