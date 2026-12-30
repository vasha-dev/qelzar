// Adding a first site, offered during setup and when a request needs one.
import { qz } from './api.js';
import { h, button } from './dom.js';

// A list of the sites that ship with qelzar. added() runs once one is in place.
export async function readySites(added) {
  const list = await qz('sites/examples');
  return h('div', { class: 'list' }, list.map((e) => h('div', { class: 'item' },
    h('div', { class: 'info' }, h('strong', null, e.name), h('span', { class: 'muted small' }, e.description)),
    button('Add', async () => { await qz('sites', { method: 'POST', body: { yaml: e.yaml } }); await added(e); }, 'primary'))));
}
