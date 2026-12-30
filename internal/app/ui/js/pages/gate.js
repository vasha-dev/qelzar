// First-time setup and sign-in.
import { api, session } from '../api.js';
import { h, action, button, field } from '../dom.js';
import { refreshStatus, serverStatus } from '../app.js';
import { readySites } from '../sites.js';
import { libraryForm } from './settings.js';

const brand = () => h('div', { class: 'brand' }, h('img', { src: '/icon.svg', alt: '', width: 38, height: 38 }), 'qelzar');
const gate = (...content) => h('div', { class: 'gate' }, brand(), h('div', { class: 'stack', style: 'gap:20px' }, ...content));

async function signIn(name, password) {
  const r = await api('/Users/AuthenticateByName', { method: 'POST', body: { Username: name, Pw: password } });
  session.set(r.AccessToken, r.User);
}

export function login() {
  return gate(h('div', { class: 'stack', style: 'gap:6px' }, h('h1', null, 'Welcome back'), h('p', { class: 'muted' }, `Sign in to ${serverStatus().name}.`)), h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = Object.fromEntries(new FormData(e.target));
    await signIn(v.name, v.password);
    location.hash = '#/';
  }) }, field('Name', h('input', { name: 'name', autocomplete: 'username', required: true, autocapitalize: 'off', autofocus: true })), field('Password', h('input', { name: 'password', type: 'password', autocomplete: 'current-password' })), h('button', { class: 'primary' }, 'Sign in')));
}

export function setup() {
  const box = h('div');
  const step = (n, title, text, ...rest) => box.replaceChildren(gate(h('div', { class: 'progress', role: 'img', 'aria-label': `Step ${n} of 3` }, [1, 2, 3].map((i) => h('i', { class: i <= n ? 'on' : null }))),
    h('div', { class: 'stack', style: 'gap:8px' }, h('h1', null, title), h('p', { class: 'muted' }, text)), ...rest));
  const finish = async (page) => { await refreshStatus(); location.hash = page; };
  const sites = async () => step(3, 'Where should qelzar look?', 'It searches the sites you add for whatever you request. Without one, nothing can be downloaded.',
    h('div', { class: 'panel' }, await readySites(() => finish('#/discover'))), button('Add a different site', () => finish('#/settings/sites')), button('Skip for now', () => finish('#/'), 'plain'));
  const libraries = async () => step(2, 'Where are your films?', 'Choose a folder. Downloads go there too, and you can add more folders later.', await libraryForm(sites, true), button('Skip for now', sites, 'plain'));
  step(1, 'Create your account', 'It manages this server, and signs you in to Jellyfin apps as well.', h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = Object.fromEntries(new FormData(e.target));
    await api('/Startup/User', { method: 'POST', body: { Name: v.name, Password: v.password } });
    await signIn(v.name, v.password);
    await api('/Startup/Complete', { method: 'POST' });
    await libraries();
  }) }, field('Name', h('input', { name: 'name', required: true, autocomplete: 'username', autocapitalize: 'off', autofocus: true })),
  field('Password', h('input', { name: 'password', type: 'password', required: true, minlength: 4, autocomplete: 'new-password' })), h('button', { class: 'primary' }, 'Continue')));
  return box;
}
