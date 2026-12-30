// Talking to the server: the Jellyfin API for media, /qelzar for the rest.

const saved = JSON.parse(localStorage.getItem('qelzar') || '{}');
if (!saved.device) saved.device = [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, '0')).join('');
const save = () => localStorage.setItem('qelzar', JSON.stringify(saved));
save();

export const session = {
  get token() { return saved.token; },
  get user() { return saved.user; },
  get isAdmin() { return !!saved.user?.Policy?.IsAdministrator; },
  set(token, user) { saved.token = token; saved.user = user; save(); },
  clear() { delete saved.token; delete saved.user; save(); },
};

export async function api(path, { method = 'GET', body, query } = {}) {
  const url = new URL(path, location.origin);
  for (const [k, v] of Object.entries(query || {})) if (v !== undefined && v !== null && v !== '') url.searchParams.set(k, v);
  const auth = `MediaBrowser Client="qelzar", Device="Browser", DeviceId="${saved.device}", Version="1.0"` + (saved.token ? `, Token="${saved.token}"` : '');
  let res;
  try {
    res = await fetch(url, {
      method,
      headers: { Authorization: auth, ...(body !== undefined && { 'Content-Type': 'application/json' }) },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new Error('The server cannot be reached. Check that qelzar is running.');
  }
  if (res.status === 401 && saved.token) {
    session.clear();
    location.hash = '#/login';
    throw new Error('Your session has ended. Sign in again.');
  }
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* not JSON */ }
  if (!res.ok) throw new Error(data?.error || data?.title || `The server answered ${res.status}.`);
  return data;
}

export const qz = (path, options) => api('/qelzar/' + path, options);

// Tells the server about the end of playback even while the page is closing.
export function lastWord(path, body) {
  fetch(path, { method: 'POST', keepalive: true, headers: { Authorization: `MediaBrowser Token="${saved.token}"`, 'Content-Type': 'application/json' }, body: JSON.stringify(body) }).catch(() => {});
}

export function image(item, type = 'Primary', width = 400) {
  let id = item.Id;
  let tag = type === 'Backdrop' ? item.BackdropImageTags?.[0] : item.ImageTags?.[type];
  if (!tag && type === 'Backdrop' && item.ParentBackdropItemId) { id = item.ParentBackdropItemId; tag = item.ParentBackdropImageTags?.[0]; }
  if (!tag) return '';
  return `/Items/${id}/Images/${type}?maxWidth=${Math.round(width * Math.min(devicePixelRatio || 1, 2))}&tag=${tag}`;
}
