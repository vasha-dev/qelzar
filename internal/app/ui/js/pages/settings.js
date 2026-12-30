import { api, qz, session } from '../api.js';
import { h, action, button, bytes, check, confirmDialog, empty, field, icon, menu, modal, toast } from '../dom.js';
import { passwordDialog } from '../account.js';
import { rebuild, reload } from '../app.js';

const TABS = { sites: ['Sites', 'globe'], downloads: ['Downloads', 'download'], libraries: ['Libraries', 'folder'], users: ['People', 'users'], server: ['Server', 'server'] };
const data = (form) => Object.fromEntries(new FormData(form));
const more = (name, ...items) => menu(h('button', { class: 'round sm plain', 'aria-label': `More for ${name}` }, icon('ellipsis')), () => items.filter(Boolean));
const intro = (title, text, ...side) => h('div', { class: 'row', style: 'align-items:flex-start' }, h('div', { class: 'grow stack', style: 'gap:6px' }, h('h2', null, title), text && h('p', { class: 'muted small' }, text)), ...side);

export async function settings(tab = 'sites') {
  if (!session.isAdmin) return empty('settings', 'Only administrators can change settings', 'Your own password is in the menu at the top right.');
  const page = await ({ sites, downloads, libraries, users, server }[tab] || sites)();
  return { title: 'Settings', el: h('div', { style: 'padding-top:12px' }, h('h1', null, 'Settings'),
    h('div', { class: 'settings' }, h('nav', { 'aria-label': 'Settings' }, Object.entries(TABS).map(([k, [label, i]]) => h('a', { href: `#/settings/${k}`, 'aria-current': k === tab ? 'page' : null }, icon(i, 19), label))), h('div', { class: 'stack', style: 'gap:22px' }, page))) };
}

// Sites

async function sites() {
  const [list, examples] = await Promise.all([qz('sites'), qz('sites/examples')]);
  const fresh = examples.filter((e) => !list.some((s) => s.id === e.id));
  return [
    h('section', { class: 'panel' }, intro('Sites', 'Every request is searched for on all of these.', button('Add a site', () => addSite(), list.length ? 'sm' : 'sm primary')),
      list.length ? h('div', { class: 'list' }, list.map(siteRow)) : h('p', { class: 'wait small' }, 'There are none yet, so nothing can be downloaded.')),
    fresh.length > 0 && h('section', { class: 'panel' }, intro('Ready to use'), h('div', { class: 'list' }, fresh.map((e) => h('div', { class: 'item' },
      h('div', { class: 'info' }, h('strong', null, e.name), h('span', { class: 'muted small' }, e.description)),
      button('Add', async () => { await qz('sites', { method: 'POST', body: { yaml: e.yaml } }); toast(`${e.name} was added.`); reload(); }, 'primary sm')))))].filter(Boolean);
}

function siteRow(s) {
  const used = new Date(s.lastOk).getFullYear() > 2000;
  const status = !s.enabled ? h('span', { class: 'muted small' }, 'Switched off') : s.lastError ? h('span', { class: 'bad small break' }, s.lastError)
    : h('span', { class: `small ${used ? 'good' : 'muted'}` }, used ? 'Working' : 'Not searched yet');
  return h('div', { class: 'item' }, h('div', { class: 'info' }, h('strong', null, s.name), h('span', { class: 'muted small break' }, s.description || s.links[0] || ''), status),
    button('Test', () => testSite(s), 'sm'), button('Edit', () => editSite(s), 'sm'),
    more(s.name, button('Remove', async () => {
      if (!await confirmDialog(`Remove ${s.name}?`, 'Its settings and login are deleted. Running downloads continue.', 'Remove site')) return;
      await qz(`sites/${encodeURIComponent(s.id)}`, { method: 'DELETE' });
      reload();
    }, 'bad', 'trash-2')));
}

function addSite() {
  const text = h('textarea', { name: 'yaml', required: true, spellcheck: 'false', placeholder: 'id: example\nname: Example\nlinks:\n  - https://...' });
  const d = modal('Add a site', h('p', { class: 'muted small' }, 'A site is described by a definition file, in the same format that Prowlarr and Jackett use.'), h('form', { class: 'stack', onsubmit: action(async () => {
    const s = await qz('sites', { method: 'POST', body: { yaml: text.value } });
    d.close();
    await reload();
    if (s.form.length) editSite(s); else testSite(s);
  }) },
  field('Choose the file (.yml)', h('input', { type: 'file', accept: '.yml,.yaml', onchange: async (e) => { if (e.target.files[0]) text.value = await e.target.files[0].text(); } })),
  field('Or paste its contents', text), h('div', null, h('button', { class: 'primary' }, 'Add site'))));
}

function editSite(s) {
  const input = (f) => {
    const name = `s.${f.name}`;
    if (f.type === 'checkbox') return check(f.label, name, f.value.toLowerCase() === 'true');
    if (f.type === 'select') return field(f.label, h('select', { name, value: f.value }, f.options.map(([v, l]) => h('option', { value: v }, l))));
    const hidden = f.type === 'password';
    return field(f.label, h('input', { name, type: hidden ? 'password' : 'text', value: f.value, autocomplete: 'off', placeholder: hidden && f.isSet ? 'Saved. Type to replace' : '' }));
  };
  const d = modal(s.name, h('form', { class: 'stack', onsubmit: action(async (e) => {
    const v = data(e.target);
    const values = Object.fromEntries(s.form.map((f) => [f.name, f.type === 'checkbox' ? String(!!v[`s.${f.name}`]) : v[`s.${f.name}`] ?? '']));
    await qz('sites', { method: 'POST', body: { yaml: s.yaml, url: v.url, settings: values, enabled: !!v.enabled } });
    d.close();
    toast(`${s.name} was saved.`);
    reload();
  }) }, check('Search this site', 'enabled', s.enabled), s.form.map(input),
  field('Address, only if it has moved', h('input', { name: 'url', value: s.url, placeholder: s.links[0], list: 'site-links' })), h('datalist', { id: 'site-links' }, s.links.map((l) => h('option', { value: l }))),
  h('div', null, h('button', { class: 'primary' }, 'Save'))));
}

function testSite(s) {
  const out = h('div', { class: 'stack' });
  modal(`Test ${s.name}`, h('form', { class: 'row', style: 'flex-wrap:nowrap', onsubmit: action(async (e) => {
    out.replaceChildren(h('p', { class: 'muted' }, 'Searching'));
    try {
      const r = await qz(`sites/${encodeURIComponent(s.id)}/test`, { method: 'POST', body: { keywords: data(e.target).q } });
      out.replaceChildren(h('p', { class: r.count ? 'good' : 'muted' }, r.count ? `It works: ${r.count} results.` : 'The site answered, but has nothing for this title.'),
        h('div', { class: 'stack', style: 'gap:12px' }, r.results.map((x) => h('div', null, h('div', { class: 'break' }, x.title), h('span', { class: 'muted small' }, [x.size && bytes(x.size), x.seeders >= 0 && `${x.seeders} sharing`].filter(Boolean).join(', '))))));
    } catch (err) { out.replaceChildren(h('p', { class: 'bad break' }, err.message)); }
  }) }, h('div', { class: 'grow' }, h('input', { name: 'q', 'aria-label': 'Title to search for', value: 'big buck bunny', required: true })), h('button', { class: 'primary' }, 'Search')), out);
}

// Downloads

async function downloads() {
  const s = await qz('settings');
  const d = s.downloads;
  const num = (label, name, step = 1) => field(label, h('input', { type: 'number', name, value: String(d[name]), min: 0, step, required: true, inputmode: 'decimal' }));
  const lib = (label, name, type) => field(label, h('select', { name, value: d[name] }, h('option', { value: '' }, 'First library'), s.libraries.filter((l) => l.type === type).map((l) => h('option', { value: l.id }, l.name))));
  const quality = (r, name, text) => h('label', null, h('input', { type: 'radio', name: 'resolution', value: String(r), checked: d.resolution === r }), h('strong', null, name), h('span', null, text));
  return [h('form', { class: 'stack', style: 'gap:22px', onsubmit: action(async (e) => {
    const v = data(e.target);
    const body = { ...d };
    for (const k of ['resolution', 'maxMovieGB', 'maxEpisodeGB', 'minSeeders', 'maxActive', 'downloadKBs', 'uploadKBs', 'seedRatio', 'seedHours', 'port']) body[k] = Number(v[k]);
    Object.assign(body, { allowHigher: !!v.allowHigher, openPort: !!v.openPort, movieLibrary: v.movieLibrary, seriesLibrary: v.seriesLibrary });
    await qz('settings', { method: 'POST', body: { downloads: body } });
    toast(body.port !== d.port || body.openPort !== d.openPort ? 'Saved. Restart qelzar to use the new port settings.' : 'Saved.');
    Object.assign(d, body);
  }) },
  h('section', { class: 'panel' }, intro('Quality', 'qelzar prefers this and falls back to lower quality if it has to.'),
    h('fieldset', { class: 'choices' }, quality(480, '480p', 'Smallest'), quality(720, '720p', 'Good on phones'), quality(1080, '1080p', 'Good on TVs'), quality(2160, '4K', 'Very large')),
    check('Take higher quality if nothing else is available', 'allowHigher', d.allowHigher),
    h('div', { class: 'pair' }, num('Largest film in GB (0 = any)', 'maxMovieGB', 0.1), num('Largest episode in GB (0 = any)', 'maxEpisodeGB', 0.1))),
  h('section', { class: 'panel' }, intro('Where files go'), h('div', { class: 'pair' }, lib('Films', 'movieLibrary', 'movies'), lib('Series', 'seriesLibrary', 'tvshows'))),
  h('section', { class: 'panel' }, h('details', null, h('summary', null, icon('chevron-right', 18), 'Sharing, speed and network'), h('div', { class: 'stack', style: 'gap:18px' },
    h('p', { class: 'muted small' }, 'Finished downloads are shared with others for a while, until one of these limits is reached.'),
    h('div', { class: 'pair' }, num('Times the size of the file (0 = never share)', 'seedRatio', 0.1), num('Hours (0 = no limit)', 'seedHours')),
    h('div', { class: 'pair' }, num('Download limit in KB/s (0 = none)', 'downloadKBs'), num('Upload limit in KB/s (0 = none)', 'uploadKBs')),
    h('div', { class: 'pair' }, num('Downloads at once', 'maxActive'), num('Fewest people sharing', 'minSeeders')),
    num('Torrent port', 'port'), check('Open this port on the router automatically', 'openPort', d.openPort)))),
  h('div', null, h('button', { class: 'primary' }, 'Save changes')))];
}

// Libraries

const KINDS = { movies: 'Films', tvshows: 'Series', homevideos: 'Other videos' };

const FOLDERS = { movies: 'Films', tvshows: 'Series', homevideos: 'Videos' };

// Lets the user click through the folders of the server.
async function browse(start, choose) {
  const box = h('div', { class: 'stack', style: 'gap:10px' });
  const d = modal('Choose a folder', box);
  const show = async (path) => {
    let r;
    try { r = await qz('folders', { query: { path } }); } catch (e) { if (!path) throw e; toast(e.message); return; }
    const row = (label, i, to) => h('button', { type: 'button', class: 'folder', onclick: action(() => show(to)) }, icon(i, 19), h('span', { class: 'break' }, label));
    box.replaceChildren(h('strong', { class: 'break' }, r.path || 'Disks of the server'),
      h('div', { class: 'folders' }, r.parent !== null && row('Up one level', 'arrow-left', r.parent), r.folders.map((f) => row(f.name, 'folder', f.path)),
        !r.folders.length && h('p', { class: 'muted small', style: 'padding:10px 14px' }, 'There are no folders in here.')),
      h('div', { class: 'row' }, h('button', { type: 'button', class: 'primary', disabled: !r.path, onclick: () => { choose(r.path); d.close(); } }, 'Use this folder')));
    box.querySelector('button')?.focus({ focusVisible: false });
  };
  // Start from the closest folder that exists.
  const parts = start.split(/(?<=[\\/])/);
  while (parts.length) {
    const path = parts.join('');
    if (await qz('folders', { query: { path } }).then(() => true, () => false)) { await show(path); return; }
    parts.pop();
  }
  await show('');
}

export async function libraryForm(done, brief) {
  const { suggest, sep } = await qz('folders');
  const name = h('input', { name: 'name', required: true, value: KINDS.movies });
  const suggestion = (k) => `${suggest}${sep}${FOLDERS[k]}`;
  const path = h('input', { name: 'path', required: true, 'aria-label': 'Folder', value: suggestion('movies'), autocapitalize: 'off', spellcheck: 'false' });
  let kindNow = 'movies';
  const kind = (k, i) => h('label', null, h('input', { type: 'radio', name: 'type', value: k, checked: k === 'movies', onchange: () => {
    if (Object.values(KINDS).includes(name.value)) name.value = KINDS[k];
    if (!path.value || path.value === suggestion(kindNow)) path.value = suggestion(k);
    kindNow = k;
  } }), h('strong', { class: 'row', style: 'gap:8px' }, icon(i, 18), KINDS[k]));
  return h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = data(e.target);
    await qz('libraries', { method: 'POST', body: { name: v.name, type: v.type, path: v.path, create: true } });
    await done();
  }) }, h('fieldset', { class: 'choices' }, kind('movies', 'film'), kind('tvshows', 'tv'), !brief && kind('homevideos', 'video')),
  h('div', { class: 'stack', style: 'gap:7px' }, h('span', { class: 'muted small' }, 'Folder'), h('div', { class: 'row', style: 'flex-wrap:nowrap' }, h('div', { class: 'grow' }, path), button('Browse', () => browse(path.value, (p) => { path.value = p; }))),
    h('p', { class: 'muted small' }, 'Use one you already have, or keep this one and it will be created.')),
  brief ? h('div', { hidden: true }, name) : field('Name', name), h('div', null, h('button', { class: 'primary', style: brief ? 'width:100%' : null }, brief ? 'Continue' : 'Add library')));
}

async function libraries() {
  const s = await qz('settings');
  const add = async () => { const d = modal('Add a library', await libraryForm(async () => { d.close(); toast('Library added. Looking for files.'); await rebuild(); })); };
  return [h('section', { class: 'panel' }, intro('Libraries', s.scanning ? 'Looking for new files right now.' : 'New files are found every hour, and right after a download.', button('Add a library', add, s.libraries.length ? 'sm' : 'sm primary')),
    s.libraries.length > 0 && h('div', { class: 'list' }, s.libraries.map((l) => h('div', { class: 'item' }, icon({ movies: 'film', tvshows: 'tv' }[l.type] || 'video', 22),
      h('div', { class: 'info', style: 'flex-basis:0' }, h('strong', null, l.name), h('span', { class: 'muted small break' }, `${l.files} ${l.files === 1 ? 'video' : 'videos'} in ${(l.paths || []).join(', ')}`)),
      more(l.name, button('Remove', async () => {
        if (!await confirmDialog(`Remove ${l.name}?`, 'It disappears from qelzar. The files stay on the disk.', 'Remove library')) return;
        await api('/Library/VirtualFolders', { method: 'DELETE', query: { name: l.name } });
        await rebuild();
      }, 'bad', 'trash-2'))))),
    s.libraries.length > 0 && h('div', null, button('Look for new files now', async () => { await api('/Library/Refresh', { method: 'POST' }); toast('Looking for new files.'); }, 'sm', 'refresh-cw')))];
}

// People

async function users() {
  const list = await api('/Users');
  const policy = async (u, change) => { await api(`/Users/${u.Id}/Policy`, { method: 'POST', body: { ...u.Policy, ...change } }); reload(); };
  const add = () => {
    const d = modal('Add a person', h('p', { class: 'muted small' }, 'They can watch and request, here and in Jellyfin apps. Everyone has their own history.'), h('form', { class: 'stack', onsubmit: action(async (e) => {
      const v = data(e.target);
      await api('/Users/New', { method: 'POST', body: { Name: v.name, Password: v.password } });
      d.close();
      toast(`${v.name} can sign in now.`);
      reload();
    }) }, field('Name', h('input', { name: 'name', required: true, autocomplete: 'off' })), field('Password', h('input', { name: 'password', type: 'password', required: true, autocomplete: 'new-password' })),
    h('div', null, h('button', { class: 'primary' }, 'Add person'))));
  };
  return [h('section', { class: 'panel' }, intro('People', 'Everyone who can sign in to this server.', button('Add a person', add, 'sm')),
    h('div', { class: 'list' }, list.map((u) => {
      const me = u.Id === session.user.Id;
      const p = u.Policy;
      return h('div', { class: 'item' }, h('span', { class: 'btn avatar', style: 'pointer-events:none' }, u.Name.slice(0, 1)),
        h('div', { class: 'info', style: 'flex-basis:0' }, h('strong', null, u.Name, me && h('span', { class: 'muted' }, ' (you)')), h('span', { class: `small ${p.IsDisabled ? 'bad' : 'muted'}` }, p.IsDisabled ? 'Blocked' : p.IsAdministrator ? 'Administrator' : 'Can watch and request')),
        more(u.Name, button(me ? 'Change password' : 'Set a new password', () => passwordDialog(u), '', 'key-round'),
          !me && button(p.IsAdministrator ? 'Make a regular user' : 'Make an administrator', () => policy(u, { IsAdministrator: !p.IsAdministrator }), '', 'user'),
          !me && button(p.IsDisabled ? 'Unblock' : 'Block', () => policy(u, { IsDisabled: !p.IsDisabled }), '', p.IsDisabled ? 'circle-check' : 'x'),
          !me && button('Remove', async () => {
            if (!await confirmDialog(`Remove ${u.Name}?`, 'Their watch history is deleted too.', 'Remove')) return;
            await api(`/Users/${u.Id}`, { method: 'DELETE' });
            reload();
          }, 'bad', 'trash-2')));
    })))];
}

// Server

async function server() {
  const s = await qz('settings');
  return [h('form', { class: 'stack', style: 'gap:22px', onsubmit: action(async (e) => {
    const v = data(e.target);
    const body = { serverName: v.serverName, encoder: v.encoder, publicUsers: !!v.publicUsers };
    if (v.tmdbKey) body.tmdbKey = v.tmdbKey;
    await qz('settings', { method: 'POST', body });
    toast('Saved.');
    reload();
  }) },
  h('section', { class: 'panel' }, intro('Server'), field('Name, as shown in apps', h('input', { name: 'serverName', value: s.serverName, required: true })),
    field('Convert video with', h('select', { name: 'encoder', value: s.encoder }, h('option', { value: '' }, 'Processor'), h('option', { value: 'h264_nvenc' }, 'NVIDIA graphics card'))),
    check('Show names on the sign-in screen of apps', 'publicUsers', s.publicUsers)),
  h('section', { class: 'panel' }, intro('Artwork and descriptions', 'A free key from themoviedb.org (account settings, API) gives better artwork, matches and suggestions. Without it, qelzar uses TVmaze and Wikipedia.'),
    field('TMDB key', h('input', { name: 'tmdbKey', type: 'password', autocomplete: 'off', placeholder: s.tmdbKeySet ? 'Saved. Type to replace' : 'Optional' }))),
  h('div', { class: 'row' }, h('button', { class: 'primary' }, 'Save changes'), h('span', { class: 'muted small' }, `Version ${s.version}, data in ${s.dataDir}`)))];
}
