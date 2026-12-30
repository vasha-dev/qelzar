import { api, image, session } from '../api.js';
import { h, chips, empty, link, mediaCard, toast } from '../dom.js';

const SORTS = { SortName: 'Name', 'DateCreated,SortName': 'Recently added', 'PremiereDate,SortName': 'Newest first', 'CommunityRating,SortName': 'Best rated', Random: 'Surprise me' };
const SHOW = [['', 'All'], ['IsUnplayed', 'Not watched'], ['IsPlayed', 'Watched'], ['IsFavorite', 'Favourites']];
const remembered = {}; // sorting and filters per library, until the page is reloaded

export async function library(id) {
  const userId = session.user.Id;
  const [view, facets] = await Promise.all([api(`/Items/${id}`, { query: { userId } }), api('/Items/Filters', { query: { userId, parentId: id } })]);
  const types = { movies: 'Movie', tvshows: 'Series', homevideos: 'Video', boxsets: 'BoxSet', playlists: 'Playlist' }[view.CollectionType];
  const state = remembered[id] ||= { sort: 'SortName', filter: '', genre: '' };
  const grid = h('div', { class: 'grid' });
  const none = h('div', { hidden: true });
  const count = h('span', { class: 'muted' });
  const end = h('div', { style: 'height:1px' });
  let start = 0;
  let total = 1;
  let turn = 0;
  let busy = false;

  async function load(reset) {
    if (reset) { start = 0; total = 1; } else if (busy || start >= total) return;
    busy = true;
    const mine = ++turn;
    try {
      const r = await api('/Items', { query: { userId, parentId: id, recursive: true, includeItemTypes: types, startIndex: start, limit: 60,
        sortBy: state.sort, sortOrder: state.sort === 'SortName' ? 'Ascending' : 'Descending', filters: state.filter, genres: state.genre } });
      if (mine !== turn) return;
      if (reset) { grid.replaceChildren(); tint = tint || image(r.Items[0] || {}, 'Backdrop', 60) || image(r.Items[0] || {}, 'Primary', 60); }
      grid.append(...r.Items.map((i) => mediaCard(i)));
      start += r.Items.length;
      total = r.TotalRecordCount;
      count.textContent = total === 1 ? '1 title' : `${total} titles`;
      const filtered = state.filter || state.genre;
      none.hidden = total > 0;
      if (!total) none.replaceChildren(filtered ? empty('sliders-horizontal', 'Nothing matches', 'Try a different filter.') : empty('folder', `${view.Name} is empty`, 'Request something, or copy files into the folder of this library.', link('Find something', '#/discover', 'primary')));
    } finally { if (mine === turn) busy = false; }
  }
  let tint = '';
  const change = (key, value) => { state[key] = value; load(true).catch((e) => toast(e.message)); };
  const select = (key, options, label) => h('label', { class: 'pill' }, h('select', { 'aria-label': label, value: state[key], onchange: (e) => change(key, e.target.value) }, options.map(([v, t]) => h('option', { value: v }, t))));
  await load(true);
  const more = new IntersectionObserver((e) => { if (e[0].isIntersecting) load().catch((x) => toast(x.message)); }, { rootMargin: '900px' });
  more.observe(end);
  return { title: view.Name, tint, leave: () => more.disconnect(), el: h('div', { class: 'stack', style: 'gap:22px' },
    h('div', { class: 'row', style: 'align-items:baseline;gap:14px;padding-top:12px' }, h('h1', null, view.Name), count),
    h('div', { class: 'row' }, chips(SHOW, state.filter, (v) => change('filter', v), 'Show'), h('span', { class: 'grow' }),
      facets.Genres.length > 1 && select('genre', [['', 'All genres'], ...facets.Genres.map((g) => [g, g])], 'Genre'), select('sort', Object.entries(SORTS), 'Sort by')),
    none, grid, end) };
}
