// First-time setup and sign-in.
import { api, session } from '../api.js';
import { h, action, button, field } from '../dom.js';
import { refreshStatus, serverStatus } from '../app.js';
import { libraryForm } from './settings.js';

const gate = (...content) => h('div', { class: 'gate' }, h('div', { class: 'brand' }, 'qelzar'), h('div', { class: 'stack' }, ...content));

async function signIn(name, password) {
  const r = await api('/Users/AuthenticateByName', { method: 'POST', body: { Username: name, Pw: password } });
  session.set(r.AccessToken, r.User);
}

export function login() {
  const name = h('input', { name: 'name', autocomplete: 'username', required: true, autocapitalize: 'off' });
  return gate(h('h1', { style: 'font-size:26px' }, `Sign in to ${serverStatus().name}`), h('form', { class: 'form', onsubmit: action(async (e) => {
    const v = Object.fromEntries(new FormData(e.target));
    await signIn(v.name, v.password);
    location.hash = '#/';
  }) }, field('Name', name), field('Password', h('input', { name: 'password', type: 'password', autocomplete: 'current-password' })), h('button', { class: 'primary' }, 'Sign in')));
}

export function setup() {
  const box = h('div');
  const finish = async () => {
    await refreshStatus();
    location.hash = '#/settings/sites';
  };
  const libraries = () => box.replaceChildren(gate(h('h1', { style: 'font-size:26px' }, 'Where are your films?'),
    h('p', { class: 'muted' }, 'Downloads go into this folder too. You can add series and more folders afterwards.'),
    libraryForm(finish), button('Skip for now', finish, 'plain')));
  box.append(gate(h('h1', { style: 'font-size:26px' }, 'Create your account'), h('p', { class: 'muted' }, 'This account manages the server. Use it in Jellyfin apps as well.'),
    h('form', { class: 'form', onsubmit: action(async (e) => {
      const v = Object.fromEntries(new FormData(e.target));
      await api('/Startup/User', { method: 'POST', body: { Name: v.name, Password: v.password } });
      await signIn(v.name, v.password);
      await api('/Startup/Complete', { method: 'POST' });
      libraries();
    }) }, field('Name', h('input', { name: 'name', required: true, autocomplete: 'username', autocapitalize: 'off' })),
    field('Password', h('input', { name: 'password', type: 'password', required: true, minlength: 4, autocomplete: 'new-password' })), h('button', { class: 'primary' }, 'Continue'))));
  return box;
}
