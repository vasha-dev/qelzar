import { api, qz, session } from '../api.js';
import { h, action, button, bytes, check, confirmDialog, empty, field, modal, toast } from '../dom.js';

const TABS = { sites: 'Sites', downloads: 'Downloads', libraries: 'Libraries', users: 'Users', server: 'Server' };
const reload = () => window.dispatchEvent(new Event('hashchange'));
const data = (form) => Object.fromEntries(new FormData(form));

export async function settings(tab = 'sites') {
  const page = await ({ sites, downloads, libraries, users, server }[tab] || sites)();
  return h('div', null, h('h1', { style: 'margin-bottom:16px' }, 'Settings'),
    h('nav', { class: 'tabs', 'aria-label': 'Settings' }, Object.entries(TABS).map(([k, label]) => h('a', { href: `#/settings/${k}`, 'aria-current': k === tab ? 'page' : null }, label))), page);
}

// Sites

async function sites() {
  const [list, examples] = await Promise.all([qz('sites'), qz('sites/examples')]);
  const fresh = examples.filter((e) => !list.some((s) => s.id === e.id));
  return h('div', { class: 'stack' },
    h('div', { class: 'row' }, h('p', { class: 'muted grow' }, 'qelzar searches every enabled site for each request. A site is described by a definition file in the format that Prowlarr and Jackett use.'),
      button('Add a site', () => addSite(), 'primary')),
    list.length ? h('div', { class: 'list' }, list.map(siteRow)) : empty('No sites yet', 'Add at least one, so that requests can be found.'),
    fresh.length > 0 && h('div', { style: 'margin-top:26px' }, h('h2', { style: 'margin-bottom:10px' }, 'Ready to use'), h('div', { class: 'list' }, fresh.map((e) => h('div', { class: 'item' },
      h('div', { class: 'body' }, h('strong', null, e.name), h('span', { class: 'muted small' }, e.description)),
      button('Add', async () => { await qz('sites', { method: 'POST', body: { yaml: e.yaml } }); toast(`${e.name} was added.`); reload(); }))))));
}

function siteRow(s) {
  const status = !s.enabled ? h('span', { class: 'muted small' }, 'Switched off') : s.lastError ? h('span', { class: 'bad small break' }, s.lastError)
    : h('span', { class: 'muted small' }, new Date(s.lastOk).getFullYear() > 2000 ? `Last search worked, ${new Date(s.lastOk).toLocaleString()}` : 'Not searched yet');
  return h('div', { class: 'item' }, h('div', { class: 'body' }, h('strong', null, s.name), h('span', { class: 'muted small break' }, s.description || s.links[0] || ''), status),
    button('Test', () => testSite(s)), button('Edit', () => editSite(s)),
    button('Remove', async () => {
      if (!await confirmDialog(`Remove ${s.name}?`, 'Its settings and login are deleted. Running downloads continue.', 'Remove site')) return;
      await qz(`sites/${encodeURIComponent(s.id)}`, { method: 'DELETE' });
      reload();
    }, 'plain'));
}

function addSite() {
  const text = h('textarea', { name: 'yaml', required: true, spellcheck: 'false', placeholder: 'id: example\nname: Example\nlinks:\n  - https://...' });
  const d = modal('Add a site', h('form', { class: 'stack', onsubmit: action(async () => {
    const s = await qz('sites', { method: 'POST', body: { yaml: text.value } });
    d.close();
    reload();
    if (s.form.length) editSite(s); else testSite(s);
  }) },
  field('Choose a definition file (.yml)', h('input', { type: 'file', accept: '.yml,.yaml', onchange: async (e) => { if (e.target.files[0]) text.value = await e.target.files[0].text(); } })),
  field('or paste its contents', text),
  h('div', { class: 'row' }, h('button', { class: 'primary' }, 'Add site'), h('button', { type: 'button', onclick: () => d.close() }, 'Cancel'))));
}

function editSite(s) {
  const input = (f) => {
    const name = `s.${f.name}`;
    if (f.type === 'checkbox') return check(f.label, name, f.value.toLowerCase() === 'true');
    if (f.type === 'select') return field(f.label, h('select', { name, value: f.value }, f.options.map(([v, l]) => h('option', { value: v }, l))));
    const hidden = f.type === 'password';
    return field(f.label, h('input', { name, type: hidden ? 'password' : 'text', value: f.value, autocomplete: 'off', placeholder: hidden && f.isSet ? 'Saved. Type to replace' : '' }));
  };
  const address = h('input', { name: 'url', value: s.url, placeholder: s.links[0], list: 'site-links' });
  const d = modal(s.name, h('form', { class: 'stack', onsubmit: action(async (e) => {
    const v = data(e.target);
    const values = Object.fromEntries(s.form.map((f) => [f.name, f.type === 'checkbox' ? String(!!v[`s.${f.name}`]) : v[`s.${f.name}`] ?? '']));
    await qz('sites', { method: 'POST', body: { yaml: s.yaml, url: v.url, settings: values, enabled: !!v.enabled } });
    d.close();
    toast(`${s.name} was saved.`);
    reload();
  }) }, check('Search this site', 'enabled', s.enabled), field('Address, if it has moved', address), h('datalist', { id: 'site-links' }, s.links.map((l) => h('option', { value: l }))),
  s.form.map(input), h('div', { class: 'row' }, h('button', { class: 'primary' }, 'Save'), h('button', { type: 'button', onclick: () => d.close() }, 'Cancel'))));
}

function testSite(s) {
  const out = h('div', { class: 'stack' });
  modal(`Test ${s.name}`, h('form', { class: 'row', onsubmit: action(async (e) => {
    out.replaceChildren(h('p', { class: 'muted' }, 'Searching'));
    try {
      const r = await qz(`sites/${encodeURIComponent(s.id)}/test`, { method: 'POST', body: { keywords: data(e.target).q } });
      out.replaceChildren(h('p', { class: r.count ? 'good' : 'muted' }, r.count ? `The site works: ${r.count} results.` : 'The site answered, but has nothing for this title.'),
        h('div', { class: 'list' }, r.results.map((x) => h('div', { class: 'item' }, h('div', { class: 'body' }, h('span', { class: 'break' }, x.title),
          h('span', { class: 'muted small' }, [x.size && bytes(x.size), x.seeders >= 0 && `${x.seeders} seeders`].filter(Boolean).join(', ')))))));
    } catch (err) { out.replaceChildren(h('p', { class: 'bad break' }, err.message)); }
  }) }, h('div', { class: 'grow' }, h('input', { name: 'q', 'aria-label': 'Title to search for', value: 'big buck bunny', required: true })), h('button', { class: 'primary' }, 'Search')), out);
}

// Downloads

async function downloads() {
  const s = await qz('settings');
  const d = s.downloads;
  const num = (label, name, step = 1) => field(label, h('input', { type: 'number', name, value: d[name], min: 0, step, required: true }));
  const lib = (label, name, type) => field(label, h('select', { name, value: d[name] }, h('option', { value: '' }, 'Oldest library'), s.libraries.filter((l) => l.type === type).map((l) => h('option', { value: l.id }, l.name))));
  return h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = data(e.target);
    const body = { ...d };
    for (const k of ['resolution', 'maxMovieGB', 'maxEpisodeGB', 'minSeeders', 'maxActive', 'downloadKBs', 'uploadKBs', 'seedRatio', 'seedHours', 'port']) body[k] = Number(v[k]);
    Object.assign(body, { allowHigher: !!v.allowHigher, openPort: !!v.openPort, movieLibrary: v.movieLibrary, seriesLibrary: v.seriesLibrary });
    await qz('settings', { method: 'POST', body: { downloads: body } });
    toast(body.port !== d.port || body.openPort !== d.openPort ? 'Saved. Restart qelzar to use the new port settings.' : 'Saved.');
  }) },
  h('h2', null, 'What to pick'),
  field('Preferred quality', h('select', { name: 'resolution', value: String(d.resolution) }, [2160, 1080, 720, 480].map((r) => h('option', { value: String(r) }, r === 2160 ? '4K (2160p)' : `${r}p`)))),
  check('Accept higher quality if the preferred one is missing', 'allowHigher', d.allowHigher),
  h('div', { class: 'pair' }, num('Largest film (GB, 0 = any)', 'maxMovieGB', 0.1), num('Largest episode (GB, 0 = any)', 'maxEpisodeGB', 0.1)),
  h('div', { class: 'pair' }, num('Fewest seeders', 'minSeeders'), num('Downloads at once', 'maxActive')),
  h('h2', null, 'Where to put it'),
  h('div', { class: 'pair' }, lib('Films', 'movieLibrary', 'movies'), lib('Series', 'seriesLibrary', 'tvshows')),
  h('h2', null, 'Sharing and speed'),
  h('div', { class: 'pair' }, num('Share until ratio (0 = never)', 'seedRatio', 0.1), num('Or for hours (0 = no limit)', 'seedHours')),
  h('div', { class: 'pair' }, num('Download limit (KB/s, 0 = none)', 'downloadKBs'), num('Upload limit (KB/s, 0 = none)', 'uploadKBs')),
  num('Torrent port', 'port'), check('Open this port on the router automatically (UPnP)', 'openPort', d.openPort),
  h('div', null, h('button', { class: 'primary' }, 'Save')));
}

// Libraries

const KINDS = { movies: 'Films', tvshows: 'Series', homevideos: 'Other videos' };

export function libraryForm(done) {
  const name = h('input', { name: 'name', required: true, value: KINDS.movies });
  return h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = data(e.target);
    await qz('libraries', { method: 'POST', body: { name: v.name, type: v.type, path: v.path, create: !!v.create } });
    done();
  }) }, field('Contains', h('select', { name: 'type', onchange: (e) => { if (Object.values(KINDS).includes(name.value)) name.value = KINDS[e.target.value]; } }, Object.entries(KINDS).map(([k, l]) => h('option', { value: k }, l)))),
  field('Name', name),
  field('Folder', h('input', { name: 'path', required: true, placeholder: '/srv/media/films', autocapitalize: 'off', spellcheck: 'false' })),
  h('p', { class: 'muted small' }, 'On WSL, Windows drives are found under /mnt, such as /mnt/d/Films.'),
  check('Create the folder if it does not exist', 'create', true), h('div', null, h('button', { class: 'primary' }, 'Add library')));
}

async function libraries() {
  const s = await qz('settings');
  return h('div', { class: 'stack' },
    h('div', { class: 'row' }, h('p', { class: 'muted grow' }, s.scanning ? 'Looking for new files now.' : 'New files are found every hour, and right after a download.'),
      button('Scan now', async () => { await api('/Library/Refresh', { method: 'POST' }); toast('Scanning started.'); })),
    s.libraries.length > 0 && h('div', { class: 'list' }, s.libraries.map((l) => h('div', { class: 'item' },
      h('div', { class: 'body' }, h('strong', null, l.name), h('span', { class: 'muted small break' }, `${KINDS[l.type]}, ${l.files} videos in ${(l.paths || []).join(', ')}`)),
      button('Remove', async () => {
        if (!await confirmDialog(`Remove ${l.name}?`, 'It disappears from qelzar. The files stay on the disk.', 'Remove library')) return;
        await api('/Library/VirtualFolders', { method: 'DELETE', query: { name: l.name } });
        reload();
      }, 'plain')))),
    h('h2', { style: 'margin-top:20px' }, 'Add a library'), libraryForm(() => { toast('Library added. Scanning started.'); reload(); }));
}

// Users

async function users() {
  const list = await api('/Users');
  const setPolicy = async (u, change) => { await api(`/Users/${u.Id}/Policy`, { method: 'POST', body: { ...u.Policy, ...change } }); reload(); };
  return h('div', { class: 'stack' },
    h('div', { class: 'list' }, list.map((u) => h('div', { class: 'item' }, h('div', { class: 'body' }, h('strong', null, u.Name),
      h('span', { class: 'muted small' }, `${u.Policy.IsAdministrator ? 'Administrator' : 'Can watch and request'}${u.Policy.IsDisabled ? ', blocked' : ''}`)),
    button('Password', () => passwordDialog(u)),
    u.Id !== session.user.Id && [button(u.Policy.IsAdministrator ? 'Make regular user' : 'Make administrator', () => setPolicy(u, { IsAdministrator: !u.Policy.IsAdministrator })),
      button(u.Policy.IsDisabled ? 'Unblock' : 'Block', () => setPolicy(u, { IsDisabled: !u.Policy.IsDisabled })),
      button('Remove', async () => {
        if (!await confirmDialog(`Remove ${u.Name}?`, 'Their watch history is deleted too.', 'Remove user')) return;
        await api(`/Users/${u.Id}`, { method: 'DELETE' });
        reload();
      }, 'plain')]))),
    h('h2', { style: 'margin-top:20px' }, 'Add a user'),
    h('form', { class: 'form', onsubmit: action(async (e) => {
      const v = data(e.target);
      await api('/Users/New', { method: 'POST', body: { Name: v.name, Password: v.password } });
      toast(`${v.name} can sign in now.`);
      reload();
    }) }, field('Name', h('input', { name: 'name', required: true, autocomplete: 'off' })), field('Password', h('input', { name: 'password', type: 'password', required: true, autocomplete: 'new-password' })),
    h('div', null, h('button', { class: 'primary' }, 'Add user'))),
    h('h2', { style: 'margin-top:20px' }, 'Quick Connect'),
    h('p', { class: 'muted' }, 'A TV or phone app can show a six-digit code instead of asking for a password. Enter it here to sign that app in as you.'),
    h('form', { class: 'row', onsubmit: action(async (e) => {
      const f = e.target;
      await api('/QuickConnect/Authorize', { method: 'POST', query: { code: data(f).code } }).catch(() => { throw new Error('That code is not known. Codes expire after ten minutes.'); });
      f.reset();
      toast('The app is signed in.');
    }) }, h('div', { style: 'width:160px' }, h('input', { name: 'code', 'aria-label': 'Code', inputmode: 'numeric', required: true, placeholder: '123456' })), h('button', null, 'Connect')));
}

function passwordDialog(u) {
  const own = u.Id === session.user.Id;
  const d = modal(`Password for ${u.Name}`, h('form', { class: 'stack', onsubmit: action(async (e) => {
    const v = data(e.target);
    await api('/Users/Password', { method: 'POST', query: { userId: u.Id }, body: { CurrentPw: v.current, NewPw: v.next } });
    d.close();
    toast('The password was changed. Other devices have to sign in again.');
  }) }, own && field('Current password', h('input', { name: 'current', type: 'password', autocomplete: 'current-password', required: true })),
  field('New password', h('input', { name: 'next', type: 'password', autocomplete: 'new-password', required: true, minlength: 4 })),
  h('div', { class: 'row' }, h('button', { class: 'primary' }, 'Change password'), h('button', { type: 'button', onclick: () => d.close() }, 'Cancel'))));
}

// Server

async function server() {
  const s = await qz('settings');
  return h('div', { class: 'stack' }, h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = data(e.target);
    const body = { serverName: v.serverName, encoder: v.encoder, publicUsers: !!v.publicUsers };
    if (v.tmdbKey) body.tmdbKey = v.tmdbKey;
    await qz('settings', { method: 'POST', body });
    toast('Saved.');
    reload();
  }) }, field('Server name, as shown in apps', h('input', { name: 'serverName', value: s.serverName, required: true })),
  field('TMDB key', h('input', { name: 'tmdbKey', type: 'password', autocomplete: 'off', placeholder: s.tmdbKeySet ? 'Saved. Type to replace' : 'Optional' })),
  h('p', { class: 'muted small' }, 'Free at themoviedb.org, under account settings, API. Without it, series details come from TVmaze and film details from Wikipedia.'),
  field('Convert video with', h('select', { name: 'encoder', value: s.encoder }, h('option', { value: '' }, 'Processor'), h('option', { value: 'h264_nvenc' }, 'NVIDIA graphics card'))),
  check('Show user names on the sign-in screen of apps', 'publicUsers', s.publicUsers),
  h('div', null, h('button', { class: 'primary' }, 'Save'))),
  h('p', { class: 'muted small', style: 'margin-top:20px' }, `Version ${s.version}. Data in ${s.dataDir}.`));
}
