import { api, image, qz, session } from '../api.js';
import { h, art, duration, empty, episodeCode, icon, link, mediaCard, section, strip, titleCard } from '../dom.js';
import { follow, meter, summary } from '../live.js';
import { readySites } from '../sites.js';
import { reload } from '../app.js';

const hour = new Date().getHours();
const greeting = hour < 5 ? 'Still up?' : hour < 12 ? 'Good morning' : hour < 18 ? 'Good afternoon' : 'Good evening';

export async function home() {
  const userId = session.user.Id;
  const [views, resume, next, ready] = await Promise.all([
    api('/UserViews', { query: { userId } }),
    api('/UserItems/Resume', { query: { userId, limit: 16, mediaTypes: 'Video' } }),
    api('/Shows/NextUp', { query: { userId, limit: 16, enableResumable: false } }),
    qz('ready'),
  ]);
  const shown = views.Items.filter((v) => !['playlists', 'boxsets'].includes(v.CollectionType));
  const latest = await Promise.all(shown.map((v) => api('/Items/Latest', { query: { userId, parentId: v.Id, limit: 24 } })));
  const newest = latest.flat();
  const el = h('div');

  const pick = resume.Items[0] || next.Items[0] || newest.find((i) => i.BackdropImageTags?.length) || newest[0];
  let tint = '';
  if (pick) {
    const lead = resume.Items[0] ? 'Continue watching' : next.Items[0] ? 'Your next episode' : 'New in your library';
    const full = await api(`/Items/${pick.Id}`, { query: { userId } });
    el.append(await feature(full, lead));
    tint = image(full, 'Backdrop', 60) || image(full, 'Primary', 60);
  } else {
    el.append(h('div', { style: 'padding:26px 0 34px' }, h('h1', null, `${greeting}, ${session.user.Name}`)));
  }

  if (session.isAdmin && (!ready.library || !ready.site || (!ready.request && !newest.length))) el.append(await start(ready));
  else if (!pick) el.append(empty('clapperboard', 'Nothing to watch yet', 'Find a film or series, request it, and it appears here once it has arrived.', link('Find something', '#/discover', 'primary')));

  // Rows are only worth it for more than what the feature above already shows.
  const onTheWay = h('div');
  el.append(onTheWay);
  if (resume.Items.length > 1) el.append(section('Also in progress', strip(resume.Items.slice(1).map((i) => mediaCard(i, { wide: true })), 'wide')));
  const upcoming = resume.Items.length ? next.Items : next.Items.slice(1);
  if (upcoming.length) el.append(section('Next episodes', strip(upcoming.map((i) => mediaCard(i, { wide: true })), 'wide')));
  shown.forEach((v, i) => { if (latest[i].length) el.append(section(`New in ${v.Name}`, strip(latest[i].map((x) => mediaCard(x))), { href: `#/library/${v.Id}` })); });

  let ids = '';
  const stop = follow(({ requests, downloads }) => {
    const active = requests.map((r) => [r, summary(r, downloads)]).filter(([, s]) => s.group === 'active' || s.group === 'waiting').sort(([, a], [, b]) => a.group.localeCompare(b.group));
    const key = active.map(([r]) => r.id).join();
    if (key !== ids) {
      ids = key;
      onTheWay.replaceChildren(...(active.length ? [section('On its way', strip(active.map(([r]) => h('a', { class: 'panel item', style: 'margin:0', 'data-id': r.id, href: `#/title/${r.kind}/${r.provider}/${r.providerId}` },
        h('div', { class: 'thumb tall' }, art(r.poster, '')), h('div', { class: 'info', style: 'gap:8px' }, h('strong', { class: 'clamp', style: '-webkit-line-clamp:1' }, r.title), h('div', { class: 'live stack', style: 'gap:8px' })))), 'arriving'), { href: '#/downloads' })] : []));
    }
    for (const [r, s] of active) {
      const label = s.group === 'active' && !s.busy ? `${s.percent}%${s.detail.includes('left') ? `, ${s.detail.split(', ').pop()}` : ''}` : s.label;
      const box = onTheWay.querySelector(`[data-id="${r.id}"] .live`);
      if (box && box.dataset.v !== label) { box.dataset.v = label; box.replaceChildren(...(s.group === 'active' ? [meter(s, r.title)] : []), h('span', { class: `small ${s.cls || 'muted'}` }, label)); }
    }
  });

  if (newest.length) {
    qz('popular', { query: { kind: 'movie' } }).then((l) => (l.length ? l : qz('popular', { query: { kind: 'series' } }))).then((l) => {
      const fresh = l.filter((t) => !t.state);
      if (fresh.length) el.append(section('Popular right now', strip(fresh.slice(0, 20).map(titleCard)), { href: '#/discover' }));
    }).catch(() => {});
  }
  return { el, tint, leave: stop, title: 'Home' };
}

// The large title at the top: what the user most likely came for.
async function feature(i, lead) {
  const back = image(i, 'Backdrop', 1280);
  const logo = i.ImageTags?.Logo ? `/Items/${i.Id}/Images/Logo?maxWidth=760&tag=${i.ImageTags.Logo}` : '';
  const at = i.UserData.PlaybackPositionTicks;
  const name = i.SeriesName || i.Name;
  const still = !back && i.Type === 'Episode';
  return h('section', { class: `hero ${back ? '' : 'flat'}` }, back && h('img', { class: 'back', src: back, alt: '' }),
    !back && h('div', { class: `poster ${still ? 'wide' : ''}` }, art(image(i, 'Primary', still ? 420 : 236), name, { wide: still })),
    h('div', { class: 'info' }, h('span', { class: 'lead' }, lead),
      logo ? h('img', { class: 'logo', src: logo, alt: name }) : h('h1', null, name),
      h('div', { class: 'facts' }, [i.SeriesName && `${episodeCode(i)}  ${i.Name}`, !i.SeriesName && i.ProductionYear, at ? `${duration(i.RunTimeTicks - at)} left` : duration(i.IsFolder ? 0 : i.RunTimeTicks), i.Genres?.slice(0, 2).join(', ')].filter(Boolean).map((x) => h('span', null, String(x)))),
      at > 0 && h('div', { class: 'meter', style: 'width:min(100%,320px)' }, h('i', { style: `width:${i.UserData.PlayedPercentage}%` })),
      i.Overview && h('p', { class: 'muted clamp' }, i.Overview),
      h('div', { class: 'actions' }, i.IsFolder ? link('Open', `#/item/${i.Id}`, 'primary') : link(at ? 'Resume' : 'Play', `#/play/${i.Id}`, 'primary', 'play'),
        !i.IsFolder && link('Details', `#/item/${i.SeriesId || i.Id}`))));
}

// Leads a new administrator through what is missing.
async function start(ready) {
  const step = (n, done, title, text, todo) => h('div', { class: `panel ${done ? 'done' : ''}` }, h('span', { class: 'mark' }, done ? icon('check', 18) : String(n)),
    h('div', { class: 'grow stack', style: 'gap:4px' }, h('strong', null, title), !done && h('span', { class: 'muted small' }, text)), !done && todo);
  const sites = !ready.site && ready.library ? await readySites(() => reload()) : null;
  return section('Get started', h('div', { class: 'steps' },
    step(1, ready.library, 'Add a library', 'The folder with your films or series. Downloads go there too.', link('Add', '#/settings/libraries', 'primary')),
    step(2, ready.site, 'Add a site to search', 'Where qelzar looks for what you request.', !sites && link('Add', '#/settings/sites')),
    sites && h('div', { class: 'panel', style: 'display:block' }, sites, h('p', { class: 'small', style: 'margin-top:8px' }, h('a', { class: 'link muted', href: '#/settings/sites' }, 'Add a different site'))),
    step(3, ready.request, 'Request something', 'Search for a film or series and press Request.', ready.library && link('Discover', '#/discover'))));
}
