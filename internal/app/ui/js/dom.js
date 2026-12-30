// Small building blocks shared by all pages.
import { image } from './api.js';

// h('a', { href: '#/', class: 'x', onclick: fn }, 'text', child, ...)
export function h(tag, props, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'value') el.value = v;
    else if (k === 'style') el.style.cssText = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  el.append(...children.flat(3).filter((c) => c !== null && c !== undefined && c !== false && c !== ''));
  if (tag === 'select' && props?.value !== undefined) el.value = props.value;
  return el;
}

let toastTimer;
export function toast(message) {
  const t = document.getElementById('toast');
  t.textContent = message;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.textContent = ''; }, 5000);
}

// Runs an action from a button: disabled meanwhile, errors shown as a toast.
export const action = (fn) => async (e) => {
  e.preventDefault();
  const b = e.submitter || e.currentTarget;
  b.disabled = true;
  try { await fn(e); } catch (err) { toast(err.message); } finally { b.disabled = false; }
};

export const button = (label, fn, cls) => h('button', { type: 'button', class: cls, onclick: action(fn) }, label);

export const field = (label, input) => h('label', null, h('span', null, label), input);
export const check = (label, name, on) => h('label', { class: 'check' }, h('input', { type: 'checkbox', name, checked: on }), h('span', null, label));

export function duration(ticks) {
  const m = Math.round((ticks || 0) / 6e8);
  if (!m) return '';
  return m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60} min`;
}

export function bytes(n) {
  if (!n) return '0 MB';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  const i = Math.min(Math.floor(Math.log(n) / Math.log(1024)), 4);
  return `${(n / 1024 ** i).toFixed(i > 2 ? 1 : 0)} ${u[i]}`;
}

export const art = (src, name, { wide, extra } = {}) => h('div', { class: wide ? 'art wide' : 'art' },
  h('span', { class: 'blank' }, name),
  src && h('img', { src, alt: '', loading: 'lazy', onerror: (e) => e.target.remove() }), extra);

export const episodeCode = (i) => (i.IndexNumber === undefined ? '' : `S${i.ParentIndexNumber}:E${i.IndexNumber}${i.IndexNumberEnd ? `-${i.IndexNumberEnd}` : ''}`);

// A poster (or a wide still) for something in the library.
export function mediaCard(item, { wide, play } = {}) {
  const episode = item.Type === 'Episode';
  let src = image(item, 'Primary', wide ? 300 : 220);
  if (wide && !episode) src = image(item, 'Backdrop', 300) || src;
  if (episode && !wide && item.SeriesPrimaryImageTag) src = `/Items/${item.SeriesId}/Images/Primary?maxWidth=440&tag=${item.SeriesPrimaryImageTag}`;
  const d = item.UserData || {};
  const left = d.UnplayedItemCount;
  return h('a', { class: 'card', href: `#/${play ? 'play' : 'item'}/${item.Id}` },
    art(src, item.Name, { extra: [
      d.PlaybackPositionTicks > 0 && h('div', { class: 'bar' }, h('i', { style: `width:${d.PlayedPercentage}%` })),
      d.Played ? h('span', { class: 'flag good' }, 'Watched') : left > 0 && h('span', { class: 'flag', title: 'Episodes left to watch' }, String(left))] }),
    h('div', { class: 'name' }, episode ? item.SeriesName : item.Name),
    h('div', { class: 'sub' }, episode ? `${episodeCode(item)} ${item.Name}` : item.ProductionYear || ''));
}

export const stateText = { available: 'In library', searching: 'Searching', downloading: 'Downloading', waiting: 'Not found yet' };

// A poster for a title found on the web, in the library or not.
export const titleCard = (t) => h('a', { class: 'card', href: t.itemId && t.state === 'available' ? `#/item/${t.itemId}` : `#/title/${t.kind}/${t.provider}/${t.id}` },
  art(t.poster, t.name, { extra: t.state && h('span', { class: `flag ${t.state === 'available' ? 'good' : 'wait'}` }, stateText[t.state]) }),
  h('div', { class: 'name' }, t.name),
  h('div', { class: 'sub' }, [t.year || '', t.kind === 'series' ? 'Series' : 'Film'].filter(Boolean).join(', ')));

export const section = (title, content, more) => h('section', { class: 'section' }, h('header', null, h('h2', null, title), more), content);
export const strip = (cards, wide) => h('div', { class: wide ? 'strip wide' : 'strip' }, cards);
export const empty = (title, text, ...actions) => h('div', { class: 'empty' }, h('h2', null, title), text && h('p', null, text), ...actions);
export const link = (label, href, cls = '') => h('a', { class: `btn ${cls}`, href }, label);

export function modal(title, ...content) {
  const d = h('dialog', { 'aria-label': title, onclose: () => d.remove() }, h('div', { class: 'stack' }, h('div', { class: 'row' }, h('h2', { class: 'grow' }, title),
    h('button', { type: 'button', class: 'plain', onclick: () => d.close() }, 'Close')), ...content));
  document.body.append(d);
  d.showModal();
  return d;
}

export function confirmDialog(title, text, label) {
  return new Promise((resolve) => {
    const d = modal(title, h('p', { class: 'muted' }, text), h('div', { class: 'row' },
      h('button', { class: 'primary', onclick: () => { resolve(true); d.close(); } }, label),
      h('button', { onclick: () => d.close() }, 'Keep')));
    d.addEventListener('close', () => resolve(false));
  });
}
