// Small building blocks shared by all pages.
import { image } from './api.js';
import { icon } from './icons.js';

export { icon };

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

export const button = (label, fn, cls, iconName) => h('button', { type: 'button', class: cls, onclick: action(fn) }, iconName && icon(iconName), label);
export const link = (label, href, cls = '', iconName) => h('a', { class: `btn ${cls}`, href }, iconName && icon(iconName), label);
export const round = (iconName, label, fn, cls = '') => h('button', { type: 'button', class: `round ${cls}`, 'aria-label': label, title: label, onclick: action(fn) }, icon(iconName));

// A round button that is on or off. set(on) saves the new state.
export function toggle(iconName, [offLabel, onLabel], on, set, cls = '') {
  const b = round(iconName, '', async () => { on = !on; paint(); try { await set(on); } catch (e) { on = !on; paint(); throw e; } }, cls);
  const paint = () => { b.setAttribute('aria-pressed', on); b.title = on ? onLabel : offLabel; b.setAttribute('aria-label', offLabel); };
  paint();
  return b;
}

export const field = (label, input) => h('label', null, h('span', null, label), input);
export const check = (label, name, on) => h('label', { class: 'check' }, h('input', { type: 'checkbox', name, checked: on }), h('span', null, label));

// Buttons of which one is chosen: chips([[value, label], ...], current, changed)
export function chips(options, current, changed, label) {
  const box = h('div', { class: 'chips', role: 'radiogroup', 'aria-label': label });
  for (const [value, text] of options) {
    box.append(h('button', { type: 'button', role: 'radio', 'aria-checked': String(value === current), onclick: (e) => {
      for (const b of box.children) b.setAttribute('aria-checked', String(b === e.currentTarget));
      changed(value);
    } }, text));
  }
  return box;
}

// A button that opens a list of actions. items() is called when it opens.
export function menu(trigger, items) {
  const box = h('div', { class: 'menu' }, trigger);
  let list = null;
  const close = (focus) => {
    if (!list) return;
    list.remove();
    list = null;
    trigger.setAttribute('aria-expanded', 'false');
    document.removeEventListener('pointerdown', outside, true);
    if (focus) trigger.focus();
  };
  const outside = (e) => { if (!box.contains(e.target)) close(); };
  trigger.setAttribute('aria-haspopup', 'true');
  trigger.setAttribute('aria-expanded', 'false');
  trigger.addEventListener('click', () => {
    if (list) { close(); return; }
    list = h('div', { onclick: (e) => { if (e.target.closest('button, a')) close(); } }, items());
    box.append(list);
    trigger.setAttribute('aria-expanded', 'true');
    document.addEventListener('pointerdown', outside, true);
    list.querySelector('button, a')?.focus({ focusVisible: false });
  });
  box.addEventListener('keydown', (e) => {
    if (!list) return;
    const all = [...list.querySelectorAll('button, a')];
    const at = all.indexOf(document.activeElement);
    if (e.key === 'Escape') { e.stopPropagation(); close(true); }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); all[(at + (e.key === 'ArrowDown' ? 1 : all.length - 1)) % all.length].focus(); }
  });
  return box;
}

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

export const episodeCode = (i) => (i.IndexNumber === undefined ? '' : `S${i.ParentIndexNumber} E${i.IndexNumber}${i.IndexNumberEnd ? `-${i.IndexNumberEnd}` : ''}`);

export const marks = (d = {}) => [
  d.PlaybackPositionTicks > 0 && h('div', { class: 'played' }, h('i', { style: `width:${d.PlayedPercentage}%` })),
  d.Played ? h('span', { class: 'flag good', title: 'Watched' }, icon('check', 15)) : d.UnplayedItemCount > 0 && h('span', { class: 'flag', title: 'Episodes left to watch' }, String(d.UnplayedItemCount))];

// A poster (or a wide still) for something in the library.
export function mediaCard(item, { wide } = {}) {
  const episode = item.Type === 'Episode';
  const video = !item.IsFolder;
  let src = image(item, 'Primary', wide ? 320 : 240);
  if (wide && !episode) src = image(item, 'Backdrop', 320) || src;
  if (episode && !wide && item.SeriesPrimaryImageTag) src = `/Items/${item.SeriesId}/Images/Primary?maxWidth=480&tag=${item.SeriesPrimaryImageTag}`;
  const left = item.RunTimeTicks - (item.UserData?.PlaybackPositionTicks || 0);
  const sub = episode ? `${episodeCode(item)}  ${item.Name}` : wide && item.UserData?.PlaybackPositionTicks ? `${duration(left)} left` : item.ProductionYear || '';
  return h('div', { class: 'card' },
    h('div', { class: 'frame' },
      h('a', { href: `#/item/${item.Id}`, 'aria-label': `${episode ? `${item.SeriesName}, ` : ''}${item.Name}` }, art(src, item.Name, { extra: marks(item.UserData) })),
      video && h('a', { class: 'btn primary go', href: `#/play/${item.Id}`, 'aria-label': `Play ${item.Name}` }, icon('play', 19))),
    h('div', { class: 'name' }, episode ? item.SeriesName : item.Name),
    h('div', { class: 'sub' }, String(sub)));
}

export const titleHref = (t) => (t.itemId && t.state === 'available' ? `#/item/${t.itemId}` : `#/title/${t.kind}/${t.provider}/${t.id}`);

// A poster for a title found on the web.
export const titleCard = (t) => h('div', { class: 'card' }, h('a', { href: titleHref(t) },
  art(t.poster, t.name, { extra: t.state && h('span', { class: `flag ${t.state === 'available' ? 'good' : 'wait'}` }, icon({ available: 'check', downloading: 'download' }[t.state] || 'clock', 14), { available: 'In library', downloading: 'On its way' }[t.state] || 'Requested') }),
  h('div', { class: 'name' }, t.name),
  h('div', { class: 'sub' }, [t.year || '', t.kind === 'series' ? 'Series' : 'Film'].filter(Boolean).join(', '))));

export const strip = (cards, cls = '') => h('div', { class: `strip ${cls}` }, cards);

// A titled part of a page. Strips get arrows when they do not fit.
export function section(title, content, { href, side } = {}) {
  const head = h('header', null, h('h2', null, href ? h('a', { href }, title, icon('chevron-right')) : title), side);
  if (content.classList.contains('strip')) {
    const move = (d) => content.scrollBy({ left: d * content.clientWidth * 0.8, behavior: 'smooth' });
    const back = h('button', { class: 'round sm', 'aria-label': 'Scroll back', onclick: () => move(-1) }, icon('chevron-left'));
    const on = h('button', { class: 'round sm', 'aria-label': 'Scroll on', onclick: () => move(1) }, icon('chevron-right'));
    const arrows = h('div', { class: 'arrows' }, back, on);
    const update = () => {
      arrows.hidden = content.scrollWidth <= content.clientWidth + 2;
      back.disabled = content.scrollLeft < 4;
      on.disabled = content.scrollLeft + content.clientWidth > content.scrollWidth - 4;
    };
    content.addEventListener('scroll', update, { passive: true });
    new ResizeObserver(update).observe(content);
    head.append(arrows);
  }
  return h('section', { class: 'section' }, head, content);
}

export const empty = (iconName, title, text, ...actions) => h('div', { class: 'empty' }, icon(iconName, 40), h('h2', null, title), text && h('p', null, text), actions.length > 0 && h('div', { class: 'row', style: 'margin-top:8px' }, ...actions));

export function modal(title, ...content) {
  const d = h('dialog', { 'aria-label': title, onclose: () => d.remove(), onclick: (e) => { if (e.target === d) d.close(); } }, h('div', { class: 'stack' }, h('div', { class: 'row' }, h('h2', { class: 'grow' }, title),
    h('button', { type: 'button', class: 'round sm plain', 'aria-label': 'Close', onclick: () => d.close() }, icon('x'))), ...content));
  document.body.append(d);
  d.showModal();
  return d;
}

export function confirmDialog(title, text, label, no = 'Keep') {
  return new Promise((resolve) => {
    const d = modal(title, h('p', { class: 'muted' }, text), h('div', { class: 'row' },
      h('button', { class: 'primary', onclick: () => { resolve(true); d.close(); } }, label),
      h('button', { onclick: () => d.close() }, no)));
    d.addEventListener('close', () => resolve(false));
  });
}

// Tints the whole page with the colours of a picture.
export function ambient(src) {
  const box = document.querySelector('.ambient');
  if (!box || box.dataset.src === (src || '')) return;
  box.dataset.src = src || '';
  const old = [...box.children];
  old.forEach((i) => i.classList.remove('on'));
  setTimeout(() => old.forEach((i) => i.remove()), 900);
  if (src) box.append(h('img', { src, alt: '', onload: (e) => e.target.classList.add('on') }));
}
