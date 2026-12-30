// Starts the UI and shows the page that belongs to the address (#/...).
import { api, qz, session } from './api.js';
import { h, toast, empty, link } from './dom.js';
import { home, library, item } from './pages/browse.js';
import { discover, title } from './pages/discover.js';
import { activity } from './pages/activity.js';
import { settings } from './pages/settings.js';
import { player } from './pages/player.js';
import { login, setup } from './pages/gate.js';

const routes = { '': home, library, item, discover, title, activity, settings, play: player, login, setup };
const root = document.getElementById('root');
let leave = null;
let turn = 0;
let status;

export async function refreshStatus() { status = await qz('status'); return status; }
export const serverStatus = () => status;

const links = [['', 'Home'], ['discover', 'Discover'], ['activity', 'Activity'], ['settings', 'Settings']];

function frame(page) {
  const main = h('main', { tabindex: '-1' });
  const badge = h('span', { class: 'count', hidden: true });
  root.replaceChildren(h('header', { class: 'top' },
    h('a', { class: 'brand', href: '#/' }, 'qelzar'),
    h('nav', { 'aria-label': 'Main' }, links.filter(([p]) => p !== 'settings' || session.isAdmin).map(([p, label]) =>
      h('a', { href: `#/${p}`, 'aria-current': page === p ? 'page' : null }, label, p === 'activity' && badge))),
    h('button', { class: 'plain', onclick: signOut }, 'Sign out')), main);
  qz('downloads').then((ds) => {
    const n = ds.filter((d) => d.state !== 'seeding').length;
    badge.textContent = n;
    badge.hidden = !n;
  }).catch(() => {});
  return main;
}

async function signOut() {
  await api('/Sessions/Logout', { method: 'POST' }).catch(() => {});
  session.clear();
  location.hash = '#/login';
}

async function show() {
  const mine = ++turn;
  leave?.();
  leave = null;
  document.querySelectorAll('dialog').forEach((d) => d.close());
  const [page = '', ...args] = location.hash.replace(/^#\/?/, '').split('?')[0].split('/').map(decodeURIComponent);
  try {
    if (!status) await refreshStatus();
    if (!status.setupDone && page !== 'setup') { location.hash = '#/setup'; return; }
    if (status.setupDone && page === 'setup') { location.hash = '#/'; return; }
    if (status.setupDone && !session.token && page !== 'login') { location.hash = '#/login'; return; }
    const view = routes[page];
    const bare = page === 'login' || page === 'setup' || page === 'play';
    const target = bare ? root : frame(page);
    if (!view) { target.replaceChildren(empty('This page does not exist', '', link('Go home', '#/'))); return; }
    if (bare) root.replaceChildren();
    window.scrollTo(0, 0);
    const result = await view(...args);
    if (mine !== turn) { result.leave?.(); return; }
    leave = result.leave || null;
    target.replaceChildren(result.el || result);
    if (!bare) target.focus({ preventScroll: true });
  } catch (err) {
    if (mine !== turn) return;
    const box = empty('This could not be loaded', err.message, h('button', { onclick: () => { status = null; show(); } }, 'Try again'));
    (root.querySelector('main') || root).replaceChildren(box);
  }
}

window.addEventListener('hashchange', show);
window.addEventListener('unhandledrejection', (e) => toast(e.reason?.message || 'Something went wrong.'));
show();
