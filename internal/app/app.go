// Package app holds what qelzar adds to a media server: its own web UI, sites,
// requests and downloads.
package app

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/vasha-dev/qelzar/internal/downloads"
	"github.com/vasha-dev/qelzar/internal/jellyfin"
	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/sites"
	"github.com/vasha-dev/qelzar/internal/store"
)

//go:embed all:ui
var embedded embed.FS

type App struct {
	Store        *store.Store
	Lib          *library.Library
	JF           *jellyfin.Server
	Version      string
	UIDir        string
	WebClientDir string

	dl *downloads.Manager
}

func (a *App) Init(ctx context.Context) error {
	a.dl = &downloads.Manager{Store: a.Store, Lib: a.Lib, Dir: filepath.Join(a.Store.Dir, "torrents")}
	return a.dl.Start(ctx)
}

func (a *App) Close() { a.dl.Close() }

// Busy reports whether a download or a film would be cut off if the computer
// went to sleep.
func (a *App) Busy() bool {
	for _, d := range a.dl.Downloads() {
		if d.State == downloads.Fetching || d.State == downloads.Active {
			return true
		}
	}
	return a.JF.Playing()
}

type access int

const (
	public access = iota
	user
	admin
)

type badRequest string

func (b badRequest) Error() string { return string(b) }

type call struct {
	w    http.ResponseWriter
	r    *http.Request
	user *store.User
}

func (c *call) body(v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(c.w, c.r.Body, 4<<20)).Decode(v); err != nil {
		return badRequest("The request could not be read: " + err.Error())
	}
	return nil
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	route := func(pattern string, who access, h func(*call) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			c := &call{w: w, r: r, user: a.JF.UserFor(r)}
			if who > public && c.user == nil {
				reply(w, 401, map[string]string{"error": "Sign in first."})
				return
			}
			if who == admin && !c.user.Admin {
				reply(w, 403, map[string]string{"error": "Only administrators can do this."})
				return
			}
			v, err := h(c)
			if err != nil {
				code := 400
				if errors.Is(err, store.ErrNotFound) {
					code, err = 404, errors.New("That no longer exists.")
				} else if errors.Is(err, downloads.ErrExists) || errors.Is(err, downloads.ErrOwned) {
					code = 409
				}
				msg := err.Error()
				reply(w, code, map[string]string{"error": strings.ToUpper(msg[:1]) + msg[1:]})
				return
			}
			if v == nil {
				v = map[string]bool{"ok": true}
			}
			reply(w, 200, v)
		})
	}
	a.routes(route)
	mux.HandleFunc("/qelzar/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 404, map[string]string{"error": "Unknown address."})
	})

	if a.WebClientDir != "" {
		mux.Handle("/web/", http.StripPrefix("/web/", http.FileServer(http.Dir(a.WebClientDir))))
	} else {
		// Apps that embed the server's web client get qelzar's own UI.
		mux.HandleFunc("/web/", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusFound) })
	}
	mux.HandleFunc("/web", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/web/", http.StatusFound) })
	mux.HandleFunc("/", a.serveUI)
	return mux
}

var webTypes = map[string]string{".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".json": "application/json", ".txt": "text/plain; charset=utf-8", ".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".ico": "image/x-icon",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".wasm": "application/wasm"}

func init() {
	// Otherwise Windows takes them from the registry, where other programs may
	// have changed them.
	for ext, t := range webTypes {
		mime.AddExtensionType(ext, t)
	}
}

// serveUI serves the web UI. Files in UIDir replace the built-in ones, so a
// customised UI only needs to contain what differs.
func (a *App) serveUI(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	var b []byte
	err := fs.ErrNotExist
	if a.UIDir != "" {
		b, err = fs.ReadFile(os.DirFS(a.UIDir), name)
	}
	if err != nil {
		b, err = fs.ReadFile(embedded, "ui/"+name)
	}
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", webTypes[path.Ext(name)])
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https: data:; media-src 'self' blob:; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; frame-ancestors 'self'")
	w.Write(b)
}

func (a *App) routes(route func(string, access, func(*call) (any, error))) {
	route("GET /qelzar/status", public, func(c *call) (any, error) {
		return map[string]any{"setupDone": a.JF.SetupDone(), "hasUser": len(a.Store.Users()) > 0, "name": a.JF.Name(), "version": a.Version, "jellyfinWeb": a.WebClientDir != ""}, nil
	})

	// Finding titles
	route("GET /qelzar/ready", user, func(c *call) (any, error) {
		return map[string]bool{"library": len(a.Store.Libraries()) > 0, "site": a.dl.HasSite(), "request": len(a.dl.Requests()) > 0}, nil
	})
	route("GET /qelzar/search", user, func(c *call) (any, error) {
		q := strings.TrimSpace(c.r.FormValue("q"))
		if q == "" {
			return []any{}, nil
		}
		ts, err := a.Lib.Meta.Search(c.r.Context(), q, c.r.FormValue("kind"), 0)
		if err != nil {
			return nil, err
		}
		return a.annotate(ts), nil
	})
	route("GET /qelzar/popular", user, func(c *call) (any, error) {
		k := c.r.FormValue("kind")
		if k != "movie" && k != "series" {
			return nil, badRequest("Choose movie or series.")
		}
		ts, err := a.Lib.Meta.Popular(c.r.Context(), k)
		if err != nil {
			return nil, err
		}
		return a.annotate(ts), nil
	})
	route("GET /qelzar/title", user, func(c *call) (any, error) {
		d, err := a.Lib.Meta.Details(c.r.Context(), c.r.FormValue("provider"), c.r.FormValue("kind"), c.r.FormValue("id"))
		if err != nil {
			return nil, err
		}
		type season struct {
			Number   int    `json:"number"`
			Name     string `json:"name"`
			Episodes int    `json:"episodes"`
			Aired    int    `json:"aired"`
		}
		ss := map[int]*season{}
		order := []*season{}
		for _, e := range d.Episodes {
			s := ss[e.Season]
			if s == nil {
				s = &season{Number: e.Season, Name: d.Seasons[e.Season].Name}
				ss[e.Season] = s
				order = append(order, s)
			}
			s.Episodes++
			if !e.Aired.IsZero() && e.Aired.Before(time.Now()) {
				s.Aired++
			}
		}
		people := []map[string]string{}
		for _, p := range d.People[:min(len(d.People), 12)] {
			people = append(people, map[string]string{"name": p.Name, "role": p.Role, "image": p.Image})
		}
		return map[string]any{"title": a.annotate([]library.Title{d.Title})[0], "tagline": d.Tagline, "genres": d.Genres, "status": d.Status, "seasons": order, "people": people, "hasSite": a.dl.HasSite()}, nil
	})

	// Requests
	route("GET /qelzar/requests", user, func(c *call) (any, error) {
		// With the library item, so that the UI can offer to play what has arrived.
		type request struct {
			downloads.Request
			ItemID string `json:"itemId,omitempty"`
		}
		rs := a.dl.Requests()
		ts := make([]library.Title, len(rs))
		for i, r := range rs {
			ts[i] = library.Title{Provider: r.Provider, ID: r.ProviderID, Kind: r.Kind, Name: r.Title, Year: r.Year}
		}
		out := make([]request, len(rs))
		for i, t := range a.annotate(ts) {
			out[i] = request{rs[i], t.ItemID}
		}
		return out, nil
	})
	route("POST /qelzar/requests", user, func(c *call) (any, error) {
		var b struct {
			Kind, Provider, ID string
			Seasons            []int
		}
		if err := c.body(&b); err != nil {
			return nil, err
		}
		return a.dl.Add(c.r.Context(), c.user, b.Kind, b.Provider, b.ID, b.Seasons)
	})
	own := func(c *call) error {
		r, err := a.dl.Request(c.r.PathValue("id"))
		if err != nil {
			return err
		}
		if !c.user.Admin && r.UserID != c.user.ID {
			return badRequest("This request belongs to someone else.")
		}
		return nil
	}
	route("DELETE /qelzar/requests/{id}", user, func(c *call) (any, error) {
		if err := own(c); err != nil {
			return nil, err
		}
		return nil, a.dl.Delete(c.r.PathValue("id"))
	})
	route("POST /qelzar/requests/{id}/retry", user, func(c *call) (any, error) {
		if err := own(c); err != nil {
			return nil, err
		}
		return nil, a.dl.Retry(c.r.PathValue("id"))
	})
	route("GET /qelzar/downloads", user, func(c *call) (any, error) { return a.dl.Downloads(), nil })
	route("DELETE /qelzar/downloads/{hash}", admin, func(c *call) (any, error) { return nil, a.dl.Cancel(c.r.PathValue("hash")) })

	// Sites
	route("GET /qelzar/sites", admin, func(c *call) (any, error) { return a.dl.Sites(), nil })
	route("GET /qelzar/sites/examples", admin, func(c *call) (any, error) { return sites.Examples(), nil })
	route("GET /qelzar/sites/{id}/yaml", admin, func(c *call) (any, error) {
		y, err := a.dl.SiteYAML(c.r.PathValue("id"))
		return map[string]string{"yaml": y}, err
	})
	route("POST /qelzar/sites", admin, func(c *call) (any, error) {
		var b struct {
			YAML, URL string
			Settings  map[string]string
			Enabled   *bool
		}
		if err := c.body(&b); err != nil {
			return nil, err
		}
		return a.dl.SaveSite(b.YAML, strings.TrimSpace(b.URL), b.Settings, b.Enabled == nil || *b.Enabled)
	})
	route("DELETE /qelzar/sites/{id}", admin, func(c *call) (any, error) { return nil, a.dl.DeleteSite(c.r.PathValue("id")) })
	route("POST /qelzar/sites/{id}/test", admin, func(c *call) (any, error) {
		var b struct{ Keywords string }
		if err := c.body(&b); err != nil {
			return nil, err
		}
		rs, err := a.dl.TestSite(c.r.Context(), c.r.PathValue("id"), b.Keywords)
		if err != nil {
			return nil, err
		}
		return map[string]any{"count": len(rs), "results": rs[:min(len(rs), 15)]}, nil
	})

	// Settings
	route("GET /qelzar/settings", admin, func(c *call) (any, error) { return a.settings(), nil })
	route("POST /qelzar/settings", admin, func(c *call) (any, error) {
		var b struct {
			ServerName, TMDBKey, Encoder *string
			PublicUsers                  *bool
			Downloads                    *json.RawMessage
		}
		if err := c.body(&b); err != nil {
			return nil, err
		}
		if b.Downloads != nil {
			s := a.dl.Settings()
			if err := json.Unmarshal(*b.Downloads, &s); err != nil {
				return nil, badRequest("Those settings could not be read.")
			}
			if err := a.dl.SetSettings(s); err != nil {
				return nil, err
			}
		}
		set := func(k string, v *string) error {
			if v == nil {
				return nil
			}
			return a.Store.SetSetting(k, strings.TrimSpace(*v))
		}
		if b.Encoder != nil && *b.Encoder != "" && *b.Encoder != "h264_nvenc" {
			return nil, badRequest("Unknown encoder.")
		}
		if b.TMDBKey != nil && strings.TrimSpace(*b.TMDBKey) != "" {
			if err := a.checkTMDB(c.r.Context(), strings.TrimSpace(*b.TMDBKey)); err != nil {
				return nil, err
			}
		}
		if err := errors.Join(set("server_name", b.ServerName), set("tmdb_key", b.TMDBKey), set("encoder", b.Encoder)); err != nil {
			return nil, err
		}
		if b.TMDBKey != nil && a.Lib.Meta.HasTMDB() {
			a.refetch()
		}
		if b.PublicUsers != nil {
			if err := a.Store.SetSetting("public_users", map[bool]string{true: "1", false: "0"}[*b.PublicUsers]); err != nil {
				return nil, err
			}
		}
		return a.settings(), nil
	})
	route("GET /qelzar/folders", admin, func(c *call) (any, error) { return folders(c.r.FormValue("path")) })
	route("POST /qelzar/libraries", admin, func(c *call) (any, error) {
		var b struct {
			Name, Type, Path string
			Create           bool
		}
		if err := c.body(&b); err != nil {
			return nil, err
		}
		b.Path = strings.TrimSpace(b.Path)
		if b.Create && filepath.IsAbs(b.Path) {
			if err := os.MkdirAll(b.Path, 0o755); err != nil {
				return nil, err
			}
		}
		l, err := a.JF.AddLibrary(b.Name, b.Type, []string{b.Path})
		if err != nil {
			return nil, err
		}
		return map[string]string{"id": l.ID}, nil
	})
}

type folder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// folders lists what is inside a folder, or the disks when path is empty.
func folders(at string) (any, error) {
	out := struct {
		Path string `json:"path"`
		// One level up: "" for the list of disks, nil at the very top.
		Parent  *string  `json:"parent"`
		Folders []folder `json:"folders"`
		// Where to put films if there is no folder for them yet.
		Suggest string `json:"suggest"`
		Sep     string `json:"sep"`
	}{Folders: []folder{}, Sep: string(filepath.Separator)}
	if home, err := os.UserHomeDir(); err == nil {
		out.Suggest = filepath.Join(home, map[bool]string{true: "Videos", false: "media"}[runtime.GOOS == "windows"])
	}
	drives := proc.Drives()
	if at == "" && len(drives) == 1 {
		at = drives[0]
	}
	if at == "" {
		for _, d := range drives {
			out.Folders = append(out.Folders, folder{d, d})
		}
		return out, nil
	}
	if !filepath.IsAbs(at) {
		return nil, badRequest("That is not a full path.")
	}
	at = filepath.Clean(at)
	ents, err := os.ReadDir(at)
	if err != nil {
		return nil, badRequest("This folder cannot be opened.")
	}
	out.Path = at
	if up := filepath.Dir(at); up != at {
		out.Parent = &up
	} else if len(drives) > 1 {
		out.Parent = new(string)
	}
	for _, e := range ents {
		p := filepath.Join(at, e.Name())
		if proc.Hidden(e) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out.Folders = append(out.Folders, folder{e.Name(), p})
		}
	}
	return out, nil
}

func (a *App) settings() map[string]any {
	libs := []map[string]any{}
	for _, l := range a.Store.Libraries() {
		n := len(a.Store.Items(func(it *store.Item) bool { return it.LibraryID == l.ID && it.IsVideo() }))
		libs = append(libs, map[string]any{"id": l.ID, "name": l.Name, "type": l.Type, "paths": l.Paths, "files": n})
	}
	busy, last := a.Lib.Scanning()
	return map[string]any{"serverName": a.JF.Name(), "tmdbKeySet": a.Lib.Meta.HasTMDB(), "encoder": a.Store.Setting("encoder"), "publicUsers": a.Store.Setting("public_users") == "1",
		"downloads": a.dl.Settings(), "libraries": libs, "scanning": busy, "lastScan": last, "version": a.Version, "dataDir": a.Store.Dir}
}

func (a *App) checkTMDB(ctx context.Context, key string) error {
	r, err := http.NewRequestWithContext(ctx, "GET", "https://api.themoviedb.org/3/configuration", nil)
	if err != nil {
		return err
	}
	if len(key) > 60 {
		r.Header.Set("Authorization", "Bearer "+key)
	} else {
		q := r.URL.Query()
		q.Set("api_key", key)
		r.URL.RawQuery = q.Encode()
	}
	res, err := a.Lib.Meta.Client.Do(r)
	if err != nil {
		return errors.New("TMDB cannot be reached right now")
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == 401 {
		return badRequest("TMDB does not accept that key.")
	}
	if res.StatusCode != 200 {
		return errors.New("TMDB answered " + res.Status)
	}
	return nil
}

// refetch looks up everything again that TMDB can describe better.
func (a *App) refetch() {
	for _, it := range a.Store.Items(func(it *store.Item) bool {
		return (it.Type == "Movie" || it.Type == "Series") && it.ProviderIDs["Tmdb"] == ""
	}) {
		c := *it
		c.MetaAt = time.Time{}
		if it.Type == "Movie" {
			c.ProviderIDs = map[string]string{}
		}
		if err := a.Store.PutItem(&c); err != nil {
			slog.Error("cannot update item", "err", err)
		}
	}
	a.Lib.Kick()
}

type listed struct {
	library.Title
	State     string `json:"state"` // "", "available" or a request status
	ItemID    string `json:"itemId,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

// annotate marks titles that are already in the library or requested.
func (a *App) annotate(ts []library.Title) []listed {
	type key struct {
		kind, name string
		year       int
	}
	byID, byName := map[string]*store.Item{}, map[key]*store.Item{}
	for _, it := range a.Store.Items(func(it *store.Item) bool { return it.Type == "Movie" || it.Type == "Series" }) {
		k := map[string]string{"Movie": "movie", "Series": "series"}[it.Type]
		for p, id := range it.ProviderIDs {
			byID[k+p+id] = it
		}
		byName[key{k, release.Key(it.Name), it.Year}] = it
	}
	reqs := map[string]downloads.Request{}
	for _, r := range a.dl.Requests() {
		reqs[r.Kind+r.Provider+r.ProviderID] = r
	}
	out := []listed{}
	for _, t := range ts {
		l := listed{Title: t}
		it := byID[t.Kind+t.Provider+t.ID]
		if it == nil {
			it = byName[key{t.Kind, release.Key(t.Name), t.Year}]
		}
		if it != nil {
			l.State, l.ItemID = downloads.Available, it.ID
		}
		if r, ok := reqs[t.Kind+t.Provider+t.ID]; ok {
			l.RequestID = r.ID
			if it == nil || t.Kind == "series" {
				l.State = r.Status
			}
		}
		out = append(out, l)
	}
	return out
}
