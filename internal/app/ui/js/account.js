// What every user can do with their own account.
import { api, session } from './api.js';
import { h, action, field, modal, toast } from './dom.js';

// Quick Connect: approves the code an app shows instead of typing a password there.
export function connectDialog() {
  const d = modal('Link a TV or phone', h('p', { class: 'muted' }, 'Open the Jellyfin app on your device, enter this server\'s address and choose Quick Connect. Then type the code it shows.'),
    h('form', { class: 'stack', onsubmit: action(async (e) => {
      const code = new FormData(e.target).get('code').replace(/\s/g, '');
      await api('/QuickConnect/Authorize', { method: 'POST', query: { code } }).catch(() => { throw new Error('That code is not known. Codes expire after ten minutes.'); });
      d.close();
      toast('Your device is signed in.');
    }) }, h('input', { name: 'code', 'aria-label': 'Six-digit code', inputmode: 'numeric', autocomplete: 'off', required: true, placeholder: '123456', maxlength: 7, style: 'height:64px;font-size:30px;font-weight:650;letter-spacing:.24em;text-align:center' }),
    h('button', { class: 'primary' }, 'Link device')));
}

export function passwordDialog(u) {
  const own = u.Id === session.user.Id;
  const d = modal(own ? 'Change your password' : `New password for ${u.Name}`, h('form', { class: 'stack', onsubmit: action(async (e) => {
    const v = Object.fromEntries(new FormData(e.target));
    await api('/Users/Password', { method: 'POST', query: { userId: u.Id }, body: { CurrentPw: v.current, NewPw: v.next } });
    d.close();
    toast('The password was changed. Other devices have to sign in again.');
  }) }, own && field('Current password', h('input', { name: 'current', type: 'password', autocomplete: 'current-password', required: true })),
  field('New password', h('input', { name: 'next', type: 'password', autocomplete: 'new-password', required: true, minlength: 4 })),
  h('div', null, h('button', { class: 'primary' }, 'Change password'))));
}
