import { api, qz, session } from '../api.js';
import { h, action, art, button, empty, link, mediaCard, section, stateText, strip, titleCard, toast } from '../dom.js';

let last = ''; // keeps the search when coming back from a title

export async function discover() {
  const results = h('div', { class: 'stack' });
  const input = h('input', { type: 'search', name: 'q', placeholder: 'Film or series', 'aria-label': 'Film or series', value: last, autocomplete: 'off' });

  async function popular() {
    const [films, series] = await Promise.all(['movie', 'series'].map((kind) => qz('popular', { query: { kind } }).catch(() => [])));
    results.replaceChildren(
      films.length ? section('Popular films', strip(films.map(titleCard))) : '',
      series.length ? section('Series on now', strip(series.map(titleCard))) : '',
      !films.length && session.isAdmin ? h('p', { class: 'muted' }, 'Add a free TMDB key under ', h('a', { href: '#/settings/server', style: 'text-decoration:underline' }, 'Settings, Server'), ' to see popular films and better artwork.') : '');
  }

  async function search() {
    const q = last = input.value.trim();
    if (!q) return popular();
    results.replaceChildren(h('p', { class: 'muted' }, 'Searching'));
    const [web, own] = await Promise.all([qz('search', { query: { q } }), api('/Items', { query: { userId: session.user.Id, searchTerm: q, includeItemTypes: 'Movie,Series,Episode', limit: 12 } })]);
    if (q !== last) return;
    results.replaceChildren(
      own.Items.length ? section('In your library', strip(own.Items.map((i) => mediaCard(i)))) : '',
      web.length ? section('Request', h('div', { class: 'grid' }, web.map(titleCard)))
        : empty(`Nothing found for "${q}"`, 'Check the spelling, or try the original title.'));
  }

  await search();
  return h('div', { class: 'stack' }, h('h1', null, 'Discover'),
    h('form', { class: 'row', role: 'search', style: 'max-width:560px;margin-bottom:18px', onsubmit: action(search) }, h('div', { class: 'grow' }, input), h('button', { class: 'primary' }, 'Search')), results);
}

export async function title(kind, provider, id) {
  const d = await qz('title', { query: { kind, provider, id } });
  const t = d.title;
  const seasons = (d.seasons || []).filter((s) => s.number > 0 || s.aired);
  const boxes = seasons.filter((s) => s.number > 0).map((s) => h('input', { type: 'checkbox', value: String(s.number), checked: true }));
  const real = seasons.filter((s) => s.number > 0);

  const request = async (list) => {
    await qz('requests', { method: 'POST', body: { kind, provider, id, seasons: list } });
    toast(`${t.name} was requested.`);
    location.hash = '#/activity';
  };
  let controls;
  if (t.state && !(kind === 'series' && t.state === 'available' && !t.requestId)) {
    controls = h('div', { class: 'actions' }, h('span', { class: 'row' }, stateText[t.state]), t.itemId ? link('Open in library', `#/item/${t.itemId}`, 'primary') : link('See progress', '#/activity'));
  } else if (kind === 'movie') {
    controls = h('div', { class: 'actions' }, button('Request', () => request([]), 'primary'));
  } else {
    controls = h('div', null,
      h('div', { class: 'actions' }, button('Request whole series', () => request([]), 'primary'), t.itemId && link('Open in library', `#/item/${t.itemId}`)),
      h('p', { class: 'muted small', style: 'margin-top:8px' }, 'Includes new episodes as they air. Episodes you already have are skipped.'),
      real.length > 1 && h('form', { onsubmit: action(() => {
        const list = boxes.filter((b) => b.checked).map((b) => Number(b.value));
        if (!list.length) throw new Error('Choose at least one season.');
        return request(list);
      }) }, h('fieldset', { class: 'seasons' }, h('legend', null, 'Or choose seasons'),
        real.map((s, i) => h('label', { class: 'check' }, boxes[i], h('span', null, s.name || `Season ${s.number}`), h('span', { class: 'muted' }, `${s.episodes} episodes`))),
        h('div', null, h('button', null, 'Request these seasons')))));
  }
  return h('div', null, h('div', { class: 'hero' }, t.backdrop && h('img', { class: 'back', src: t.backdrop, alt: '' }), art(t.poster, t.name),
    h('div', { class: 'info' }, h('h1', null, t.name),
      h('div', { class: 'facts' }, [t.year, kind === 'series' ? d.status : null, t.rating && `${t.rating.toFixed(1)} / 10`, d.genres?.join(', ')].filter(Boolean).map((x) => h('span', null, String(x)))),
      d.tagline && h('p', { class: 'muted' }, d.tagline), h('p', null, t.overview || 'No description.'), controls)),
    d.people?.length > 0 && section('Cast', strip(d.people.map((p) => h('div', { class: 'card' }, art(p.image, p.name), h('div', { class: 'name' }, p.name), h('div', { class: 'sub' }, p.role))))));
}
