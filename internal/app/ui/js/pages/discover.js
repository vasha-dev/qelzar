import { api, qz, session } from '../api.js';
import { h, chips, empty, mediaCard, section, strip, titleCard } from '../dom.js';

export async function discover() {
  const [films, series] = await Promise.all(['movie', 'series'].map((kind) => qz('popular', { query: { kind } }).catch(() => [])));
  const el = h('div', null, h('div', { style: 'padding:12px 0 28px' }, h('h1', null, 'Discover'), h('p', { class: 'muted', style: 'margin-top:8px' }, 'Pick something and qelzar gets it for you. Looking for a certain title? Search at the top.')),
    films.length > 0 && section('Popular films', strip(films.map(titleCard))),
    series.length > 0 && section('Series airing now', h('div', { class: 'grid' }, series.map(titleCard))),
    !films.length && !series.length && empty('compass', 'No suggestions right now', 'The film databases cannot be reached. Searching may still work.'),
    !films.length && series.length > 0 && session.isAdmin && h('p', { class: 'panel muted' }, 'For popular films and better artwork, add a free TMDB key in ', h('a', { class: 'link', href: '#/settings/server' }, 'Settings, Server'), '.'));
  return { el, title: 'Discover', tint: films[0]?.poster || series[0]?.poster };
}

let kind = '';

// Everything that matches, first what is already here.
export async function search(q = '') {
  if (!q.trim()) return discover();
  const [own, web] = await Promise.all([
    api('/Items', { query: { userId: session.user.Id, searchTerm: q, includeItemTypes: 'Movie,Series,Episode,Video', limit: 40 } }),
    qz('search', { query: { q } }).catch(() => []),
  ]);
  const box = h('div');
  const draw = () => {
    const mine = own.Items.filter((i) => !kind || (kind === 'movie' ? ['Movie', 'Video'] : ['Series', 'Episode']).includes(i.Type));
    const titles = mine.filter((i) => i.Type !== 'Episode');
    const episodes = mine.filter((i) => i.Type === 'Episode');
    const get = web.filter((t) => (!kind || t.kind === kind) && !(t.state === 'available' && t.itemId));
    box.replaceChildren(...[
      titles.length > 0 && section('In your library', strip(titles.map((i) => mediaCard(i)))),
      episodes.length > 0 && section('Episodes', strip(episodes.map((i) => mediaCard(i, { wide: true })), 'wide')),
      get.length > 0 && section(titles.length ? 'More to request' : 'Available to request', h('div', { class: 'grid' }, get.map(titleCard))),
      !mine.length && !get.length && empty('search', `Nothing found for "${q}"`, 'Check the spelling, or try the original title.')].filter(Boolean));
  };
  draw();
  return { title: `Search: ${q}`, tint: web[0]?.poster, el: h('div', { class: 'stack', style: 'gap:24px;padding-top:12px' },
    h('div', { class: 'row', style: 'justify-content:space-between' }, h('h1', { class: 'break' }, q), chips([['', 'All'], ['movie', 'Films'], ['series', 'Series']], kind, (v) => { kind = v; draw(); }, 'Kind')), box) };
}
