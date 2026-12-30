// One page for every film and series, in the library or not.
import { api, image, qz, session } from '../api.js';
import { h, art, action, button, chips, confirmDialog, duration, empty, episodeCode, icon, link, marks, mediaCard, menu, modal, section, strip, toast, toggle } from '../dom.js';
import { progress } from '../live.js';
import { readySites } from '../sites.js';
import { reload } from '../app.js';

const facts = (...list) => h('div', { class: 'facts' }, list.flat().filter(Boolean).map((x) => h('span', null, String(x))));

function overview(text) {
  if (!text) return null;
  const p = h('p', { class: 'clamp' }, text);
  if (text.length < 260) return p;
  const more = h('button', { type: 'button', class: 'more', 'aria-expanded': 'false', onclick: () => { const open = p.classList.toggle('clamp'); more.textContent = open ? 'Read more' : 'Read less'; more.setAttribute('aria-expanded', String(!open)); } }, 'Read more');
  return h('div', null, p, more);
}

const people = (list) => list.length > 0 && section('Cast and crew', strip(list.map((p) => h('div', { class: 'card person' }, art(p.image, p.name.split(' ').map((w) => w[0]).slice(0, 2).join('')), h('div', { class: 'name', title: p.name }, p.name), h('div', { class: 'sub', title: p.role }, p.role))), 'people'));

function hero({ back, poster, wide, name, logo, over, children }) {
  return h('section', { class: `hero ${back ? '' : 'flat'}` }, back && h('img', { class: 'back', src: back, alt: '' }),
    h('div', { class: `poster ${wide ? 'wide' : ''}` }, art(poster, name, { wide })),
    h('div', { class: 'info' }, over, logo ? h('h1', null, h('img', { class: 'logo', src: logo, alt: name })) : h('h1', null, name), children));
}

// In the library

export async function item(id) {
  const userId = session.user.Id;
  const it = await api(`/Items/${id}`, { query: { userId } });
  const d = it.UserData;
  const video = !it.IsFolder;
  const wide = it.Type === 'Episode' || (video && it.PrimaryImageAspectRatio > 1);
  const v = it.MediaStreams?.find((s) => s.Type === 'Video');
  const subs = [...new Set((it.MediaStreams || []).filter((s) => s.Type === 'Subtitle').map((s) => s.LocalizedLanguage || 'Unknown'))];

  let play = video ? it.Id : null;
  let label = d.PlaybackPositionTicks > 0 ? 'Resume' : 'Play';
  let extra = null;
  if (it.Type === 'Series') {
    const [seasons, next] = await Promise.all([api(`/Shows/${id}/Seasons`, { query: { userId } }), api('/Shows/NextUp', { query: { userId, seriesId: id, limit: 1 } })]);
    const n = next.Items[0];
    if (n) { play = n.Id; label = `${n.UserData.PlaybackPositionTicks ? 'Resume' : 'Play'} ${episodeCode(n)}`; }
    extra = await seasonList(id, seasons.Items, n?.SeasonId);
  } else if (it.Type === 'Season') {
    extra = section('Episodes', await episodeList(it.SeriesId, it.Id));
  } else if (it.IsFolder) {
    const r = await api('/Items', { query: { userId, parentId: id } });
    extra = r.Items.length ? h('div', { class: 'grid' }, r.Items.map((i) => mediaCard(i))) : empty('list-video', 'Nothing in here yet');
  } else if (it.Type !== 'Episode') {
    const s = await api(`/Items/${id}/Similar`, { query: { userId, limit: 16 } });
    if (s.Items.length) extra = section('More like this', strip(s.Items.map((i) => mediaCard(i))));
  }

  const source = ['Tmdb', 'TvMaze'].find((p) => it.ProviderIds?.[p]);
  const extras = [
    d.PlaybackPositionTicks > 0 && link('Play from the start', `#/play/${it.Id}/0`, '', 'rotate-ccw'),
    it.Type === 'Series' && source && link('Get missing episodes', `#/title/series/${source}/${it.ProviderIds[source]}`, '', 'download'),
    video && h('a', { class: 'btn', href: `/Items/${id}/Download?ApiKey=${session.token}` }, icon('download'), 'Save a copy'),
    session.isAdmin && ['Movie', 'Series'].includes(it.Type) && button('Look up details again', async () => { await api(`/Items/${id}/Refresh`, { method: 'POST' }); toast('Looking up details. Reload in a moment.'); }, '', 'refresh-cw'),
    session.isAdmin && it.CanDelete && button('Delete files', async () => {
      if (!await confirmDialog(`Delete ${it.Name}?`, 'The files are removed from the disk. This cannot be undone.', 'Delete files')) return;
      await api(`/Items/${id}`, { method: 'DELETE' });
      toast(`${it.Name} was deleted.`);
      location.hash = it.SeriesId ? `#/item/${it.SeriesId}` : '#/';
    }, 'bad', 'trash-2')];

  const back = image(it, 'Backdrop', 1280);
  const el = h('div', null, hero({ back, wide, name: it.Name, poster: image(it, 'Primary', wide ? 420 : 236), logo: it.ImageTags?.Logo && `/Items/${id}/Images/Logo?maxWidth=760&tag=${it.ImageTags.Logo}`,
    over: it.SeriesName && h('a', { class: 'lead', href: `#/item/${it.SeriesId}` }, `${it.SeriesName}  ${episodeCode(it)}`),
    children: [
      facts(it.ProductionYear, video && duration(it.RunTimeTicks), it.OfficialRating, it.CommunityRating && `${it.CommunityRating.toFixed(1)} of 10`, it.Genres?.slice(0, 3).join(', ')),
      it.Taglines?.[0] && h('p', { class: 'muted' }, it.Taglines[0]),
      overview(it.Overview),
      d.PlaybackPositionTicks > 0 && h('div', { class: 'row small muted', style: 'gap:14px' }, h('div', { class: 'meter', style: 'width:200px' }, h('i', { style: `width:${d.PlayedPercentage}%` })), `${duration(it.RunTimeTicks - d.PlaybackPositionTicks)} left`),
      h('div', { class: 'actions' }, play && link(label, `#/play/${play}`, 'primary', 'play'),
        toggle('check', ['Mark as watched', 'Watched'], d.Played, async (on) => { await api(`/UserPlayedItems/${id}`, { method: on ? 'POST' : 'DELETE', query: { userId } }); if (it.IsFolder) reload(); }),
        toggle('heart', ['Add to favourites', 'In your favourites'], d.IsFavorite, (on) => api(`/UserFavoriteItems/${id}`, { method: on ? 'POST' : 'DELETE', query: { userId } }), 'fills'),
        menu(h('button', { class: 'round', 'aria-label': 'More' }, icon('ellipsis')), () => extras.filter(Boolean))),
      v && h('span', { class: 'muted small' }, [v.DisplayTitle.replace(' SDR', ''), subs.length && `Subtitles: ${subs.slice(0, 4).join(', ')}${subs.length > 4 ? ` and ${subs.length - 4} more` : ''}`].filter(Boolean).join('. '))] }),
  extra, people((it.People || []).slice(0, 24).map((p) => ({ name: p.Name, role: p.Role || p.Type, image: p.PrimaryImageTag && `/Items/${p.Id}/Images/Primary?maxWidth=220&tag=${p.PrimaryImageTag}` }))));
  return { el, title: it.Name, tint: image(it, 'Backdrop', 60) || image(it, 'Primary', 60) };
}

async function seasonList(seriesId, seasons, current) {
  if (!seasons.length) return null;
  const box = h('div');
  const show = async (id) => box.replaceChildren(await episodeList(seriesId, id));
  const first = seasons.find((s) => s.Id === current) || seasons.find((s) => s.IndexNumber > 0) || seasons[0];
  await show(first.Id);
  return h('section', { class: 'section stack' }, h('h2', null, 'Episodes'), seasons.length > 1 && chips(seasons.map((s) => [s.Id, s.Name]), first.Id, (id) => show(id).catch((e) => toast(e.message)), 'Season'), box);
}

async function episodeList(seriesId, seasonId) {
  const userId = session.user.Id;
  const r = await api(`/Shows/${seriesId}/Episodes`, { query: { userId, seasonId, fields: 'Overview' } });
  return h('div', { class: 'list' }, r.Items.map((e) => h('div', { class: 'item card' },
    h('div', { class: 'thumb frame' }, h('a', { href: `#/play/${e.Id}`, 'aria-label': `Play ${e.Name}` }, art(image(e, 'Primary', 220), episodeCode(e), { wide: true, extra: marks(e.UserData) })),
      h('a', { class: 'btn primary go', href: `#/play/${e.Id}`, tabindex: -1, 'aria-hidden': 'true' }, icon('play', 19))),
    h('div', { class: 'info' }, h('a', { href: `#/item/${e.Id}` }, h('h3', null, `${e.IndexNumber ? `${e.IndexNumber}. ` : ''}${e.Name}`)),
      h('span', { class: 'muted small' }, duration(e.RunTimeTicks)), e.Overview && h('p', { class: 'muted small clamp', style: '-webkit-line-clamp:2' }, e.Overview)),
    toggle('check', ['Mark as watched', 'Watched'], e.UserData.Played, (on) => api(`/UserPlayedItems/${e.Id}`, { method: on ? 'POST' : 'DELETE', query: { userId } }), 'sm plain'))));
}

// From the web: to be requested, or on its way

export async function title(kind, provider, id) {
  const d = await qz('title', { query: { kind, provider, id } });
  const t = d.title;
  const series = kind === 'series';
  const seasons = (d.seasons || []).filter((s) => s.number > 0);
  let stop = null;

  const send = async (list) => {
    await qz('requests', { method: 'POST', body: { kind, provider, id, seasons: list } });
    toast(d.hasSite ? `${t.name} was requested.` : `${t.name} was saved. It will be searched for once a site has been added.`);
    reload();
  };
  const request = async (list) => {
    if (d.hasSite || !session.isAdmin) { await send(list); return; }
    const box = modal('Add a site first', h('p', { class: 'muted' }, `qelzar has no site to search for ${t.name} yet. Add one, and the request continues.`),
      await readySites(async () => { d.hasSite = true; box.close(); await send(list); }),
      h('div', { class: 'row' }, link('Add a different site', '#/settings/sites'), button('Request anyway', () => send(list), 'plain')));
  };

  let controls;
  if (t.requestId) {
    const p = progress(t.requestId, reload);
    stop = p.stop;
    controls = [p.el, h('div', { class: 'actions' }, t.itemId && link(series ? 'Watch what is here' : 'Watch', `#/item/${t.itemId}`, 'primary', 'play'), link('All downloads', '#/downloads'))];
  } else if (!series) {
    controls = h('div', { class: 'actions' }, t.itemId ? link('Open in your library', `#/item/${t.itemId}`, 'primary') : button('Request', () => request([]), 'primary', 'download'));
  } else {
    const picked = new Set();
    const boxes = h('div', { class: 'chips', style: 'flex-wrap:wrap', hidden: true }, seasons.map((s) => h('button', { type: 'button', 'aria-pressed': 'false', title: `${s.episodes} episodes`, onclick: (e) => {
      if (!picked.delete(s.number)) picked.add(s.number);
      e.currentTarget.setAttribute('aria-pressed', String(picked.has(s.number)));
    } }, s.name || `Season ${s.number}`)));
    const choice = (value, name, text) => h('label', null, h('input', { type: 'radio', name: 'what', value, checked: value === 'all', onchange: () => { boxes.hidden = value === 'all'; } }), h('strong', null, name), h('span', null, text));
    const form = h('form', { class: 'stack', style: 'width:min(100%,560px)', onsubmit: action(async () => {
      if (boxes.hidden) { await request([]); return; }
      if (!picked.size) throw new Error('Choose at least one season.');
      await request([...picked].sort((a, b) => a - b));
    }) }, seasons.length > 1 && h('fieldset', { class: 'choices' }, choice('all', 'Everything', 'And new episodes as they air'), choice('some', 'Some seasons', `Choose from ${seasons.length}`)), boxes,
    h('div', { class: 'actions' }, h('button', { class: 'primary' }, icon('download'), 'Request'), t.itemId && link('Open in your library', `#/item/${t.itemId}`)),
    t.itemId && h('span', { class: 'muted small' }, 'Episodes you already have are skipped.'));
    controls = form;
  }
  const el = h('div', null, hero({ back: t.backdrop, poster: t.poster, name: t.name, children: [
    facts(t.year, series && seasons.length && `${seasons.length} ${seasons.length === 1 ? 'season' : 'seasons'}`, series && d.status, t.rating && `${t.rating.toFixed(1)} of 10`, d.genres?.slice(0, 3).join(', ')),
    d.tagline && h('p', { class: 'muted' }, d.tagline), overview(t.overview || 'No description.'), controls,
    !d.hasSite && !t.requestId && !t.itemId && h('span', { class: 'small wait' }, 'No site has been added yet, so nothing can be downloaded. ', session.isAdmin ? h('a', { class: 'link', href: '#/settings/sites' }, 'Add a site') : 'Ask the person who runs this server.')] }),
  people(d.people || []));
  return { el, title: t.name, tint: t.backdrop || t.poster, leave: stop };
}
