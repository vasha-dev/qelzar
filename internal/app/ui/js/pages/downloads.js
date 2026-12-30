// Everything that was requested, one row per film or series.
import { qz, session } from '../api.js';
import { h, art, bytes, button, confirmDialog, empty, icon, link, menu, section } from '../dom.js';
import { follow, meter, needsSite, refresh, summary } from '../live.js';

const GROUPS = [['active', 'On its way'], ['waiting', 'Needs attention'], ['done', 'Arrived'], ['sharing', 'Still sharing']];

export async function downloads() {
  const known = new Map();
  const lists = {};
  const parts = {};
  for (const [k, name] of GROUPS) { lists[k] = h('div', { class: 'list' }); parts[k] = section(name, lists[k]); parts[k].hidden = true; }
  const none = h('div', { hidden: true }, empty('download', 'Nothing requested yet', 'Find a film or series and press Request. You can follow its progress here.', link('Find something', '#/discover', 'primary')));

  const cancel = async (d) => {
    if (!await confirmDialog('Try a different version?', 'What has been downloaded so far is deleted, and qelzar looks for another release.', 'Try another')) return;
    await qz(`downloads/${d.hash}`, { method: 'DELETE' });
    await refresh();
  };
  const stopSharing = async (ds) => { for (const d of ds) await qz(`downloads/${d.hash}`, { method: 'DELETE' }); await refresh(); };

  // The row is built once and then only updated, so menus and focus survive.
  function make(r) {
    const live = h('div', { class: 'stack', style: 'gap:8px' });
    const side = h('div', { class: 'row', style: 'flex-wrap:nowrap' });
    const href = `#/title/${r.kind}/${r.provider}/${r.providerId}`;
    let s;
    let q = r;
    const mine = session.isAdmin || r.userId === session.user.Id;
    const more = mine && menu(h('button', { class: 'round sm plain', 'aria-label': `More for ${r.title}` }, icon('ellipsis')), () => [
      s.group === 'waiting' && !needsSite(q) && button('Search again now', async () => { await qz(`requests/${r.id}/retry`, { method: 'POST' }); await refresh(); }, '', 'refresh-cw'),
      session.isAdmin && s.active.length === 1 && button('Try a different version', () => cancel(s.active[0]), '', 'rotate-cw'),
      session.isAdmin && s.sharing.length > 0 && button('Stop sharing', () => stopSharing(s.sharing), '', 'share-2'),
      button(q.finished ? 'Remove from this list' : 'Withdraw request', async () => {
        if (!q.finished && !await confirmDialog(`Withdraw ${r.title}?`, 'Unfinished downloads are cancelled. Files already in your library stay.', 'Withdraw')) return;
        await qz(`requests/${r.id}`, { method: 'DELETE' });
        await refresh();
      }, '', 'x')].filter(Boolean));
    const el = h('div', { class: 'item' }, h('a', { class: 'thumb tall', href, tabindex: -1, 'aria-hidden': 'true' }, art(r.poster, '')), h('div', { class: 'info', style: 'gap:7px' },
      h('div', { class: 'row', style: 'gap:4px 12px' }, h('a', { href }, h('h3', null, r.title)), h('span', { class: 'muted small' }, [r.year, r.kind === 'series' && (r.seasons?.length ? `Season ${r.seasons.join(', ')}` : 'Whole series')].filter(Boolean).join(', '))), live), side);
    const update = (fresh, sum) => {
      q = fresh;
      s = sum;
      const details = [s.episodes, s.detail, s.sharing.length && `Shared ${bytes(s.sharing.reduce((n, d) => n + d.sent, 0))} so far`, r.userId !== session.user.Id && `Requested by ${r.userName}`].filter(Boolean).join('. ');
      live.replaceChildren(h('div', { class: 'row small' }, h('strong', { class: s.cls }, s.label), s.group === 'active' && !s.busy && h('strong', null, `${s.percent}%`), details && h('span', { class: 'muted' }, details)),
        ...(s.group === 'active' ? [meter(s, r.title)] : []),
        ...(s.active.length ? [h('span', { class: 'muted small break', style: 'opacity:.8' }, s.active.length === 1 ? `${s.active[0].release}, from ${s.active[0].site}` : `${s.active.length} downloads at once`)] : []));
      const main = q.itemId ? link('Watch', `#/item/${q.itemId}`, 'sm', 'play') : needsSite(q) && session.isAdmin ? link('Add a site', '#/settings/sites', 'primary sm') : '';
      const key = main ? main.href : '';
      if (side.dataset.key !== key || !side.children.length) { side.dataset.key = key; side.replaceChildren(...[main, more].filter(Boolean)); }
    };
    return { el, update };
  }

  const stop = follow(({ requests, downloads: ds }) => {
    const want = { active: [], waiting: [], done: [], sharing: [] };
    for (const r of requests) {
      const s = summary(r, ds);
      let row = known.get(r.id);
      if (!row) known.set(r.id, row = make(r));
      const key = JSON.stringify([s, r.status, r.itemId, r.finished]);
      if (row.key !== key) { row.key = key; row.update(r, s); }
      want[s.group].push(row.el);
    }
    for (const d of ds.filter((x) => x.state === 'seeding' && !requests.some((r) => r.id === x.requestId))) {
      let row = known.get(d.hash);
      if (!row) known.set(d.hash, row = { el: h('div', { class: 'item' }, h('div', { class: 'info' }, h('h3', null, d.title), h('span', { class: 'muted small break' }, d.release)), session.isAdmin && button('Stop sharing', () => stopSharing([d]), 'sm')) });
      want.sharing.push(row.el);
    }
    for (const [k] of GROUPS) {
      want[k].forEach((el, i) => { if (lists[k].children[i] !== el) lists[k].insertBefore(el, lists[k].children[i] || null); });
      while (lists[k].children.length > want[k].length) lists[k].lastChild.remove();
      parts[k].hidden = !want[k].length;
    }
    none.hidden = requests.length + ds.length > 0;
  });
  return { title: 'Downloads', leave: stop, el: h('div', null, h('h1', { style: 'padding:12px 0 26px' }, 'Downloads'), none, Object.values(parts)) };
}
