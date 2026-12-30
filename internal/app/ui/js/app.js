// Starts the UI: the frame around every page, and the page that belongs to the
// address (#/...).
import { api, qz, session } from './api.js';
import { h, ambient, empty, icon, link, menu, toast } from './dom.js';
import { follow, summary } from './live.js';
import { home } from './pages/home.js';
import { library } from './pages/library.js';
import { item, title } from './pages/title.js';
import { discover, search } from './pages/discover.js';
import { downloads } from './pages/downloads.js';
import { settings } from './pages/settings.js';
import { player } from './pages/player.js';
import { login, setup } from './pages/gate.js';
import { connectDialog, passwordDialog } from './account.js';

const routes = { '': home, library, item, title, discover, search, downloads, activity: downloads, settings, play: player, login, setup };
const bare = ['login', 'setup', 'play'];
const root = document.getElementById('root');
let shell = null;
let leave = null;
let turn = 0;
let status;

export async function refreshStatus() { status = await qz('status'); return status; }
export const serverStatus = () => status;
export const reload = () => show();
// The frame lists the libraries, so it is rebuilt when they change.
export function rebuild() { shell?.stop(); shell = null; return show(); }

const libraryIcon = { movies: 'film', tvshows: 'tv', homevideos: 'video', playlists: 'list-video', boxsets: 'library' };

async function frame() {
  const views = (await api('/UserViews', { query: { userId: session.user.Id } })).Items;
  const libs = views.map((v) => [`library/${v.Id}`, v.Name, libraryIcon[v.CollectionType] || 'folder']);
  const start = [['', 'Home', 'house']];
  const get = [['discover', 'Discover', 'compass'], ['downloads', 'Downloads', 'download']];
  const badges = [];
  const nav = (list) => list.map(([p, label, i]) => {
    const badge = p === 'downloads' && h('span', { class: 'badge', hidden: true });
    if (badge) badges.push(badge);
    return h('a', { href: `#/${p}`, 'data-page': p, title: label, 'aria-label': label }, icon(i, 21), h('span', null, label), badge);
  });

  const input = h('input', { type: 'search', placeholder: 'Search films and series', 'aria-label': 'Search films and series', autocomplete: 'off', enterkeyhint: 'search', oninput: () => typed(), onkeydown: (e) => { if (e.key === 'Escape') { input.value = ''; typed(); input.blur(); } } });
  const clear = h('button', { type: 'button', 'aria-label': 'Clear search', hidden: true, onclick: () => { input.value = ''; typed(); input.focus(); } }, icon('x', 18));
  let wait;
  let cameFrom = '#/';
  function typed() {
    clear.hidden = !input.value;
    clearTimeout(wait);
    wait = setTimeout(() => {
      const q = input.value.trim();
      const searching = location.hash.startsWith('#/search');
      if (!searching) cameFrom = location.hash || '#/';
      if (!q) { if (searching) location.replace(cameFrom); return; }
      const to = `#/search/${encodeURIComponent(q)}`;
      if (searching) location.replace(to); else location.hash = to;
    }, 280);
  }

  const name = session.user.Name;
  const account = h('div', { class: 'account' }, menu(h('button', { class: 'avatar', 'aria-label': `Account of ${name}` }, name.slice(0, 1)), () => [
    h('header', { class: 'muted small' }, 'Signed in as ', h('strong', { style: 'color:var(--text)' }, name)),
    h('button', { onclick: connectDialog }, icon('monitor-smartphone', 19), 'Link a TV or phone'),
    h('button', { onclick: () => passwordDialog(session.user) }, icon('key-round', 19), 'Change password'),
    session.isAdmin && h('a', { class: 'btn', href: '#/settings' }, icon('settings', 19), 'Settings'),
    h('button', { onclick: signOut }, icon('log-out', 19), 'Sign out')].filter(Boolean)));

  const main = h('main', { tabindex: '-1' });
  const el = h('div', { class: 'app' },
    h('div', { class: 'ambient' }),
    h('nav', { class: 'side', 'aria-label': 'Main' }, h('a', { class: 'brand', href: '#/', 'aria-label': 'qelzar, home' }, h('img', { src: '/icon.svg', alt: '', width: 30, height: 30 }), h('span', null, 'qelzar')),
      nav(start), nav(libs), h('hr'), nav(get), session.isAdmin && h('a', { class: 'last', href: '#/settings', 'data-page': 'settings', title: 'Settings' }, icon('settings', 21), h('span', null, 'Settings'))),
    h('div', { class: 'body' },
      h('header', { class: 'bar' }, h('form', { class: 'find', role: 'search', onsubmit: (e) => { e.preventDefault(); input.blur(); } }, icon('search'), input, h('kbd', null, '/'), clear), account), main),
    h('nav', { class: 'tabs', 'aria-label': 'Main' }, nav(start), nav(libs.slice(0, 2)), nav(get)));
  const stop = follow(({ requests, downloads: ds }) => {
    const n = requests.filter((r) => summary(r, ds).active.length).length;
    for (const b of badges) { b.textContent = n; b.hidden = !n; b.title = `${n} downloading`; }
  });
  return { el, main, input, clear, stop };
}

window.addEventListener('scroll', () => shell?.el.classList.toggle('scrolled', scrollY > 30), { passive: true });
document.addEventListener('keydown', (e) => {
  if (e.key === '/' && shell?.el.isConnected && !e.target.closest('input, textarea, select, dialog')) { e.preventDefault(); shell.input.focus(); }
});

async function signOut() {
  await api('/Sessions/Logout', { method: 'POST' }).catch(() => {});
  session.clear();
  location.hash = '#/login';
}

const ghosts = () => h('div', { 'aria-busy': 'true', 'aria-label': 'Loading' }, h('div', { class: 'ghost', style: 'height:300px;margin-bottom:38px' }), h('div', { class: 'grid' }, Array.from({ length: 6 }, () => h('div', { class: 'ghost', style: 'aspect-ratio:2/3' }))));

async function show() {
  const mine = ++turn;
  leave?.();
  leave = null;
  document.querySelectorAll('dialog').forEach((d) => d.close());
  const [page = '', ...args] = location.hash.replace(/^#\/?/, '').split('?')[0].split('/').map(decodeURIComponent);
  let target = root;
  let slow;
  try {
    if (!status) await refreshStatus();
    if (!status.setupDone && page !== 'setup') { location.hash = '#/setup'; return; }
    if (status.setupDone && page === 'setup') { location.hash = '#/'; return; }
    if (status.setupDone && !session.token && page !== 'login') { location.hash = '#/login'; return; }
    const view = routes[page];
    if (bare.includes(page)) {
      if (page !== 'play') { shell?.stop(); shell = null; }
    } else {
      if (!shell) { const s = await frame(); if (mine !== turn) { s.stop(); return; } shell = s; }
      if (!shell.el.isConnected) { shell.main.replaceChildren(); root.replaceChildren(shell.el); }
      target = shell.main;
      const current = page === 'library' ? `library/${args[0]}` : page === 'activity' ? 'downloads' : page;
      shell.el.querySelectorAll('[data-page]').forEach((a) => { if (a.dataset.page === current) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current'); });
      if (document.activeElement !== shell.input) { shell.input.value = page === 'search' ? args[0] || '' : ''; shell.clear.hidden = !shell.input.value; }
      if (!view) { target.replaceChildren(empty('compass', 'There is nothing here', 'The address may be out of date.', link('Go home', '#/', 'primary'))); return; }
      slow = setTimeout(() => { if (mine === turn && page !== 'search') target.replaceChildren(ghosts()); }, 250);
    }
    const result = await view(...args);
    clearTimeout(slow);
    if (mine !== turn) { result.leave?.(); return; }
    leave = result.leave || null;
    const swap = () => { target.replaceChildren(result.el || result); if (page !== 'search') window.scrollTo(0, 0); };
    if (page !== 'play') ambient(result.tint);
    swap();
    document.title = result.title ? `${result.title} - qelzar` : 'qelzar';
    if (target !== root && document.activeElement !== shell.input) target.focus({ preventScroll: true });
  } catch (err) {
    clearTimeout(slow);
    if (mine !== turn) return;
    target.replaceChildren(empty('triangle-alert', 'This could not be loaded', err.message, h('button', { class: 'primary', onclick: () => { status = null; show(); } }, 'Try again')));
  }
}

window.addEventListener('hashchange', show);
window.addEventListener('unhandledrejection', (e) => toast(e.reason?.message || 'Something went wrong.'));
show();
