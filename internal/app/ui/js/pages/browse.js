import { api, image, session } from '../api.js';
import { h, art, action, button, confirmDialog, duration, empty, episodeCode, link, mediaCard, section, strip, toast } from '../dom.js';

const FIELDS = 'Overview,PrimaryImageAspectRatio';

export async function home() {
  const userId = session.user.Id;
  const [views, resume, next] = await Promise.all([
    api('/UserViews', { query: { userId } }),
    api('/UserItems/Resume', { query: { userId, limit: 12, mediaTypes: 'Video' } }),
    api('/Shows/NextUp', { query: { userId, limit: 12, enableResumable: false } }),
  ]);
  const el = h('div');
  if (resume.Items.length) el.append(section('Continue watching', strip(resume.Items.map((i) => mediaCard(i, { wide: true, play: true })), true)));
  if (next.Items.length) el.append(section('Next up', strip(next.Items.map((i) => mediaCard(i, { wide: true, play: true })), true)));
  const latest = await Promise.all(views.Items.map((v) => (['playlists', 'boxsets'].includes(v.CollectionType) ? [] : api('/Items/Latest', { query: { userId, parentId: v.Id, limit: 20, isPlayed: undefined } }))));
  views.Items.forEach((v, i) => {
    const cards = latest[i].map((x) => mediaCard(x));
    el.append(section(v.Name, cards.length ? strip(cards) : h('p', { class: 'muted' }, 'Nothing new here.'), h('a', { class: 'muted', href: `#/library/${v.Id}` }, 'See all')));
  });
  if (!views.Items.length) {
    el.append(session.isAdmin
      ? empty('No libraries yet', 'A library is a folder with your films or series. Downloads go there too.', link('Add a library', '#/settings/libraries', 'primary'))
      : empty('No libraries yet', 'Ask the person who runs this server to add one.'));
  } else if (latest.every((l) => !l.length) && !resume.Items.length) {
    el.append(empty('Ready when you are', 'Request a film or series and it will appear here once it has been downloaded.', link('Find something', '#/discover', 'primary')));
  }
  return el;
}

const SORTS = { SortName: 'Name', 'DateCreated,SortName': 'Date added', 'PremiereDate,SortName': 'Release date', 'CommunityRating,SortName': 'Rating', Random: 'Random' };
const SHOW = { '': 'Everything', IsUnplayed: 'Not watched', IsPlayed: 'Watched', IsFavorite: 'Favourites' };

export async function library(id) {
  const userId = session.user.Id;
  const [view, facets] = await Promise.all([api(`/Items/${id}`, { query: { userId } }), api('/Items/Filters', { query: { userId, parentId: id } })]);
  const types = { movies: 'Movie', tvshows: 'Series', homevideos: 'Video', boxsets: 'BoxSet', playlists: 'Playlist' }[view.CollectionType];
  const grid = h('div', { class: 'grid' });
  const more = button('Show more', () => load(), '');
  const note = h('p', { class: 'muted' });
  const state = { sort: 'SortName', filter: '', genre: '' };
  let start = 0;
  let turn = 0;
  async function load(reset) {
    if (reset) start = 0;
    const mine = ++turn;
    const r = await api('/Items', { query: { userId, parentId: id, recursive: true, includeItemTypes: types, startIndex: start, limit: 120, fields: FIELDS,
      sortBy: state.sort, sortOrder: state.sort.startsWith('SortName') ? 'Ascending' : 'Descending', filters: state.filter, genres: state.genre } });
    if (mine !== turn) return;
    if (reset) grid.replaceChildren();
    grid.append(...r.Items.map((i) => mediaCard(i)));
    start += r.Items.length;
    more.hidden = start >= r.TotalRecordCount;
    note.textContent = r.TotalRecordCount ? `${r.TotalRecordCount} titles` : 'Nothing matches.';
  }
  const pick = (key, options, label) => h('select', { 'aria-label': label, onchange: (e) => { state[key] = e.target.value; load(true).catch((err) => toast(err.message)); } },
    Object.entries(options).map(([v, t]) => h('option', { value: v }, t)));
  await load(true);
  return h('div', { class: 'stack' },
    h('div', { class: 'row' }, h('h1', { class: 'grow' }, view.Name),
      pick('sort', SORTS, 'Sort by'), pick('filter', SHOW, 'Show'),
      facets.Genres.length > 0 && pick('genre', { '': 'All genres', ...Object.fromEntries(facets.Genres.map((g) => [g, g])) }, 'Genre')),
    note, grid, more);
}

export async function item(id) {
  const userId = session.user.Id;
  const it = await api(`/Items/${id}`, { query: { userId } });
  const d = it.UserData;
  const video = !it.IsFolder;
  const reload = () => window.dispatchEvent(new Event('hashchange'));
  const wide = it.Type === 'Episode' || (video && it.PrimaryImageAspectRatio > 1);
  const back = image(it, 'Backdrop', 1280);
  const v = it.MediaStreams?.find((s) => s.Type === 'Video');

  let playId = video ? it.Id : null;
  let playLabel = d.PlaybackPositionTicks > 0 ? 'Resume' : 'Play';
  let extra = null;
  if (it.Type === 'Series') {
    const [seasons, next] = await Promise.all([api(`/Shows/${id}/Seasons`, { query: { userId } }), api('/Shows/NextUp', { query: { userId, seriesId: id, limit: 1 } })]);
    if (next.Items[0]) { playId = next.Items[0].Id; playLabel = `Play ${episodeCode(next.Items[0])}`; }
    extra = await seasonList(id, seasons.Items, next.Items[0]?.SeasonId);
  } else if (it.Type === 'Season') {
    extra = await episodeList(it.SeriesId, it.Id);
  } else if (it.IsFolder) {
    const r = await api('/Items', { query: { userId, parentId: id } });
    extra = section('In this collection', h('div', { class: 'grid' }, r.Items.map((i) => mediaCard(i))));
  } else {
    const s = await api(`/Items/${id}/Similar`, { query: { userId, limit: 12 } });
    if (s.Items.length) extra = section('More like this', strip(s.Items.map((i) => mediaCard(i))));
  }

  return h('div', null,
    h('div', { class: 'hero' }, back && h('img', { class: 'back', src: back, alt: '' }),
      art(image(it, 'Primary', wide ? 400 : 230), it.Name, { wide }),
      h('div', { class: 'info' },
        it.SeriesName && h('a', { class: 'muted', href: `#/item/${it.SeriesId}` }, it.SeriesName),
        h('h1', null, it.Name),
        h('div', { class: 'facts' }, [episodeCode(it), it.ProductionYear, video && duration(it.RunTimeTicks), it.OfficialRating, it.CommunityRating && `${it.CommunityRating.toFixed(1)} / 10`,
          v && v.DisplayTitle, it.Genres?.join(', ')].filter(Boolean).map((x) => h('span', null, String(x)))),
        it.Tagline || it.Taglines?.[0] ? h('p', { class: 'muted' }, it.Taglines[0]) : null,
        it.Overview && h('p', null, it.Overview),
        h('div', { class: 'actions' },
          playId && link(playLabel, `#/play/${playId}`, 'primary'),
          d.PlaybackPositionTicks > 0 && link('Play from start', `#/play/${playId}/0`),
          button(d.Played ? 'Mark as not watched' : 'Mark as watched', async () => { await api(`/UserPlayedItems/${id}`, { method: d.Played ? 'DELETE' : 'POST', query: { userId } }); reload(); }),
          button(d.IsFavorite ? 'Remove from favourites' : 'Add to favourites', async () => { await api(`/UserFavoriteItems/${id}`, { method: d.IsFavorite ? 'DELETE' : 'POST', query: { userId } }); reload(); }),
          session.isAdmin && it.CanDelete && button('Delete', async () => {
            if (!await confirmDialog(`Delete ${it.Name}?`, 'The files are removed from the disk. This cannot be undone.', 'Delete files')) return;
            await api(`/Items/${id}`, { method: 'DELETE' });
            toast(`${it.Name} was deleted.`);
            location.hash = it.SeriesId ? `#/item/${it.SeriesId}` : '#/';
          }, 'plain')))),
    extra,
    it.People?.length > 0 && section('Cast and crew', strip(it.People.slice(0, 20).map((p) => h('div', { class: 'card' },
      art(p.PrimaryImageTag && `/Items/${p.Id}/Images/Primary?maxWidth=320&tag=${p.PrimaryImageTag}`, p.Name), h('div', { class: 'name' }, p.Name), h('div', { class: 'sub' }, p.Role || p.Type))))));
}

async function seasonList(seriesId, seasons, current) {
  if (!seasons.length) return null;
  const box = h('div');
  const show = async (id) => box.replaceChildren(await episodeList(seriesId, id));
  const first = seasons.find((s) => s.Id === current) || seasons.find((s) => s.IndexNumber > 0) || seasons[0];
  const select = h('select', { 'aria-label': 'Season', value: first.Id, onchange: action((e) => show(e.target.value)) }, seasons.map((s) => h('option', { value: s.Id }, s.Name)));
  await show(first.Id);
  return section('Episodes', box, seasons.length > 1 ? select : h('span', { class: 'muted' }, first.Name));
}

async function episodeList(seriesId, seasonId) {
  const r = await api(`/Shows/${seriesId}/Episodes`, { query: { userId: session.user.Id, seasonId, fields: FIELDS } });
  return h('div', { class: 'list' }, r.Items.map((e) => h('div', { class: 'item' },
    h('a', { class: 'thumb', href: `#/play/${e.Id}`, 'aria-label': `Play ${e.Name}` }, art(image(e, 'Primary', 164), episodeCode(e), { wide: true, extra: [
      e.UserData.PlaybackPositionTicks > 0 && h('div', { class: 'bar' }, h('i', { style: `width:${e.UserData.PlayedPercentage}%` })),
      e.UserData.Played && h('span', { class: 'flag good' }, 'Watched')] })),
    h('div', { class: 'body' }, h('a', { href: `#/item/${e.Id}` }, h('strong', null, `${e.IndexNumber ?? ''}. ${e.Name}`)),
      h('span', { class: 'muted small' }, duration(e.RunTimeTicks)), e.Overview && h('p', { class: 'muted small clamp' }, e.Overview)))));
}
