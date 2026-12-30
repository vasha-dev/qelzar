// Package downloads turns requests ("this film, please") into files in the
// library: it searches the sites, picks a release, downloads and imports it.
package downloads

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/sites"
	"github.com/vasha-dev/qelzar/internal/store"
)

type Settings struct {
	Resolution    int     `json:"resolution"`
	AllowHigher   bool    `json:"allowHigher"`
	MaxMovieGB    float64 `json:"maxMovieGB"`
	MaxEpisodeGB  float64 `json:"maxEpisodeGB"`
	MinSeeders    int     `json:"minSeeders"`
	MaxActive     int     `json:"maxActive"`
	DownloadKBs   int     `json:"downloadKBs"`
	UploadKBs     int     `json:"uploadKBs"`
	SeedRatio     float64 `json:"seedRatio"`
	SeedHours     int     `json:"seedHours"`
	Port          int     `json:"port"`
	OpenPort      bool    `json:"openPort"`
	MovieLibrary  string  `json:"movieLibrary"`
	SeriesLibrary string  `json:"seriesLibrary"`
}

func DefaultSettings() Settings {
	return Settings{Resolution: 1080, MaxMovieGB: 15, MaxEpisodeGB: 4, MinSeeders: 1, MaxActive: 3, SeedRatio: 1, SeedHours: 72, Port: 42069}
}

func (s Settings) check() error {
	switch {
	case s.Resolution != 480 && s.Resolution != 720 && s.Resolution != 1080 && s.Resolution != 2160:
		return errors.New("choose a resolution of 480, 720, 1080 or 2160")
	case s.MaxMovieGB < 0 || s.MaxEpisodeGB < 0 || s.MinSeeders < 0 || s.DownloadKBs < 0 || s.UploadKBs < 0 || s.SeedRatio < 0 || s.SeedHours < 0:
		return errors.New("limits cannot be negative")
	case s.MaxActive < 1:
		return errors.New("allow at least one download at a time")
	case s.Port < 1024 || s.Port > 65535:
		return errors.New("choose a torrent port between 1024 and 65535")
	}
	return nil
}

// Request statuses
const (
	Searching   = "searching"
	Downloading = "downloading"
	Waiting     = "waiting" // nothing suitable yet; will look again
	Available   = "available"
)

type Request struct {
	ID         string    `json:"id"`
	UserID     string    `json:"userId"`
	UserName   string    `json:"userName"`
	Kind       string    `json:"kind"`
	Provider   string    `json:"provider"`
	ProviderID string    `json:"providerId"`
	Title      string    `json:"title"`
	AltTitle   string    `json:"altTitle"`
	Year       int       `json:"year"`
	Overview   string    `json:"overview"`
	Poster     string    `json:"poster"`
	IMDB       string    `json:"imdb"`
	Seasons    []int     `json:"seasons"` // empty means all, including future ones
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	Created    time.Time `json:"created"`
	NextSearch time.Time `json:"nextSearch"`
	Attempts   int       `json:"attempts"`
	// Done lists what has been imported, so that files the user deletes later
	// are not downloaded again.
	Done     map[string]bool      `json:"done"`
	Rejected map[string]time.Time `json:"rejected"`
	Total    int                  `json:"total"`
	Finished bool                 `json:"finished"`
}

// Download states
const (
	Queued   = "queued"
	Fetching = "fetching" // waiting for the list of files
	Active   = "downloading"
	Seeding  = "seeding"
)

type Download struct {
	Hash      string    `json:"hash"`
	RequestID string    `json:"requestId"`
	Title     string    `json:"title"`
	Release   string    `json:"release"`
	Site      string    `json:"site"`
	Units     []string  `json:"units"`
	Magnet    string    `json:"-"`
	State     string    `json:"state"`
	Size      int64     `json:"size"`
	Done      int64     `json:"done"`
	Sent      int64     `json:"sent"`
	Speed     int64     `json:"speed"`
	Peers     int       `json:"peers"`
	Added     time.Time `json:"added"`
	Moved     time.Time `json:"moved"` // last time any data arrived
	Imported  time.Time `json:"imported"`

	sentBefore int64
	retryAt    time.Time
	lastRecvd  int64
	lastAt     time.Time
}

// saved is how downloads are stored: with the magnet link, which may contain a
// private tracker key and is therefore left out of the API form.
type saved struct {
	Download
	Link string
}

type SiteConfig struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	YAML     string            `json:"yaml"`
	URL      string            `json:"url"`
	Settings map[string]string `json:"settings"`
	Enabled  bool              `json:"enabled"`
	LastErr  string            `json:"lastError"`
	LastOK   time.Time         `json:"lastOk"`
}

type Manager struct {
	Store *store.Store
	Lib   *library.Library
	Dir   string

	mu        sync.Mutex
	settings  Settings
	requests  map[string]*Request
	downloads map[string]*Download
	configs   map[string]*SiteConfig
	live      map[string]*sites.Site
	engine    *engine
	wake      chan struct{}
	wg        sync.WaitGroup
	stop      context.CancelFunc
}

var (
	ErrNotFound = store.ErrNotFound
	ErrExists   = errors.New("this has already been requested")
	ErrOwned    = errors.New("this is already in your library")
)

func (m *Manager) Start(ctx context.Context) error {
	m.settings = DefaultSettings()
	if err := m.Store.GetDoc("settings", "downloads", &m.settings); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	var err error
	if m.requests, err = store.Docs[Request](m.Store, "request"); err != nil {
		return err
	}
	if m.configs, err = store.Docs[SiteConfig](m.Store, "site"); err != nil {
		return err
	}
	ds, err := store.Docs[saved](m.Store, "download")
	if err != nil {
		return err
	}
	m.live, m.downloads, m.wake = map[string]*sites.Site{}, map[string]*Download{}, make(chan struct{}, 1)
	for id, c := range m.configs {
		if err := m.open(c); err != nil {
			slog.Warn("a site definition no longer loads", "site", id, "err", err)
		}
	}
	if m.engine, err = newEngine(m.Dir, m.settings); err != nil {
		return fmt.Errorf("starting the torrent client: %w", err)
	}
	for h, d := range ds {
		x := d.Download
		x.Magnet, x.sentBefore = d.Link, d.Sent
		// Being switched off is not the torrent's fault.
		x.Moved = time.Now()
		m.downloads[h] = &x
		if x.State != Queued {
			if err := m.engine.resume(h, x.Magnet); err != nil {
				slog.Warn("cannot resume a download", "release", x.Release, "err", err)
			}
		}
	}
	ctx, m.stop = context.WithCancel(ctx)
	m.wg.Add(2)
	go m.watch(ctx)
	go m.search(ctx)
	return nil
}

func (m *Manager) Close() {
	m.stop()
	m.wg.Wait()
	m.mu.Lock()
	for _, d := range m.downloads {
		m.saveDownload(d)
	}
	m.mu.Unlock()
	m.engine.close()
}

func (m *Manager) kick() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// The save helpers expect m.mu to be held.

func (m *Manager) saveRequest(r *Request) {
	if err := m.Store.PutDoc("request", r.ID, r); err != nil {
		slog.Error("cannot save request", "err", err)
	}
}

func (m *Manager) saveDownload(d *Download) {
	if err := m.Store.PutDoc("download", d.Hash, saved{*d, d.Magnet}); err != nil {
		slog.Error("cannot save download", "err", err)
	}
}

func (m *Manager) Settings() Settings { m.mu.Lock(); defer m.mu.Unlock(); return m.settings }

func (m *Manager) SetSettings(s Settings) error {
	if err := s.check(); err != nil {
		return err
	}
	for id, typ := range map[string]string{s.MovieLibrary: "movies", s.SeriesLibrary: "tvshows"} {
		if l := m.Store.Library(id); id != "" && (l == nil || l.Type != typ) {
			return errors.New("that library cannot hold these downloads")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.Store.PutDoc("settings", "downloads", s); err != nil {
		return err
	}
	m.settings = s
	m.engine.limits(s)
	return nil
}

// Sites

func (m *Manager) open(c *SiteConfig) error {
	def, err := sites.Parse([]byte(c.YAML))
	if err != nil {
		return err
	}
	c.Name = string(def.Name)
	m.live[c.ID] = sites.New(def, c.Settings, c.URL)
	return nil
}

type SiteInfo struct {
	SiteConfig
	Description string          `json:"description"`
	Type        string          `json:"type"`
	Links       []string        `json:"links"`
	Fields      []sites.Setting `json:"-"`
	Form        []FormField     `json:"form"`
}

type FormField struct {
	Name    string      `json:"name"`
	Label   string      `json:"label"`
	Type    string      `json:"type"`
	Value   string      `json:"value"`
	IsSet   bool        `json:"isSet"`
	Options [][2]string `json:"options,omitempty"`
}

func secret(f sites.Setting) bool {
	n := strings.ToLower(string(f.Name))
	for _, w := range []string{"password", "cookie", "apikey", "api_key", "passkey", "token", "secret", "pin", "2fa"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return f.Type == "password"
}

func info(c SiteConfig) SiteInfo {
	i := SiteInfo{SiteConfig: c, Form: []FormField{}, Links: []string{}}
	i.Settings = nil // secrets never leave the server again
	def, err := sites.Parse([]byte(c.YAML))
	if err != nil {
		i.LastErr = err.Error()
		return i
	}
	i.Description, i.Type = string(def.Description), string(def.Type)
	for _, l := range def.Links {
		i.Links = append(i.Links, string(l))
	}
	for _, f := range def.Settings {
		if strings.HasPrefix(string(f.Type), "info") {
			continue
		}
		v, ok := c.Settings[string(f.Name)]
		if !ok {
			v = string(f.Default)
		}
		ff := FormField{Name: string(f.Name), Label: string(f.Label), Type: string(f.Type), Value: v, IsSet: v != ""}
		if ff.Label == "" {
			ff.Label = ff.Name
		}
		if secret(f) {
			ff.Type, ff.Value = "password", ""
		}
		for _, o := range f.Options {
			ff.Options = append(ff.Options, [2]string{o.Key, string(o.Val)})
		}
		i.Form = append(i.Form, ff)
	}
	return i
}

func (m *Manager) Sites() []SiteInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []SiteInfo{}
	for _, c := range m.configs {
		out = append(out, info(*c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// SaveSite adds a site or updates the one with the same definition id. An empty
// secret keeps the stored one.
func (m *Manager) SaveSite(yaml, url string, settings map[string]string, enabled bool) (SiteInfo, error) {
	def, err := sites.Parse([]byte(yaml))
	if err != nil {
		return SiteInfo{}, err
	}
	if url != "" && !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return SiteInfo{}, errors.New("the site address must start with http:// or https://")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &SiteConfig{ID: string(def.ID), YAML: yaml, URL: url, Settings: map[string]string{}, Enabled: enabled}
	old := m.configs[c.ID]
	for _, f := range def.Settings {
		n := string(f.Name)
		v, ok := settings[n]
		if old != nil && (!ok || (v == "" && secret(f))) {
			v, ok = old.Settings[n]
		}
		if ok {
			c.Settings[n] = v
		}
	}
	if err := m.open(c); err != nil {
		return SiteInfo{}, err
	}
	if err := m.Store.PutDoc("site", c.ID, c); err != nil {
		return SiteInfo{}, err
	}
	m.configs[c.ID] = c
	// A new site may have what earlier searches did not find.
	for _, r := range m.requests {
		if r.Status == Waiting {
			r.NextSearch = time.Time{}
		}
	}
	m.kick()
	return info(*c), nil
}

func (m *Manager) SiteYAML(id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.configs[id]; c != nil {
		return c.YAML, nil
	}
	return "", ErrNotFound
}

func (m *Manager) DeleteSite(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.configs[id] == nil {
		return ErrNotFound
	}
	delete(m.configs, id)
	delete(m.live, id)
	return m.Store.DeleteDoc("site", id)
}

// TestSite runs a search on one site and returns what it finds.
func (m *Manager) TestSite(ctx context.Context, id, keywords string) ([]sites.Result, error) {
	m.mu.Lock()
	s := m.live[id]
	m.mu.Unlock()
	if s == nil {
		return nil, ErrNotFound
	}
	rs, err := s.Search(ctx, sites.Query{Kind: "movie", Keywords: keywords, Title: keywords})
	m.siteResult(id, err)
	return rs, err
}

func (m *Manager) siteResult(id string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.configs[id]
	if c == nil || errors.Is(err, context.Canceled) {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	} else {
		c.LastOK = time.Now()
	}
	changed := msg != c.LastErr
	c.LastErr = msg
	if changed {
		if err := m.Store.PutDoc("site", id, c); err != nil {
			slog.Error("cannot save site", "err", err)
		}
	}
}

// Requests

func (m *Manager) Requests() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Request{}
	for _, r := range m.requests {
		out = append(out, *r.clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

func (m *Manager) Downloads() []Download {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Download{}
	for _, d := range m.downloads {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added.After(out[j].Added) })
	return out
}

func (m *Manager) target(kind string) *store.Library {
	id, typ := m.settings.MovieLibrary, "movies"
	if kind == "series" {
		id, typ = m.settings.SeriesLibrary, "tvshows"
	}
	if l := m.Store.Library(id); l != nil && len(l.Paths) > 0 {
		return l
	}
	var best *store.Library
	for _, l := range m.Store.Libraries() {
		if l.Type == typ && len(l.Paths) > 0 && (best == nil || l.Created.Before(best.Created)) {
			best = l
		}
	}
	return best
}

// Add files a request after looking up the title.
func (m *Manager) Add(ctx context.Context, u *store.User, kind, provider, id string, seasons []int) (*Request, error) {
	if kind != "movie" && kind != "series" {
		return nil, errors.New("requests are for films or series")
	}
	m.mu.Lock()
	lib := m.target(kind)
	m.mu.Unlock()
	if lib == nil {
		return nil, fmt.Errorf("add a %s library first, so that downloads have a place to go", map[string]string{"movie": "film", "series": "series"}[kind])
	}
	d, err := m.Lib.Meta.Details(ctx, provider, kind, id)
	if err != nil {
		return nil, err
	}
	r := &Request{ID: store.NewID(), UserID: u.ID, UserName: u.Name, Kind: kind, Provider: provider, ProviderID: id, Title: d.Name, AltTitle: d.OriginalName, Year: d.Year,
		Overview: d.Overview, Poster: d.Poster, IMDB: d.IDs["Imdb"], Seasons: seasons, Status: Searching, Created: time.Now(), Done: map[string]bool{}, Rejected: map[string]time.Time{}}
	if kind == "movie" && m.ownedMovie(r) != nil {
		return nil, ErrOwned
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.requests {
		if o.Kind != kind || o.Provider != provider || o.ProviderID != id {
			continue
		}
		if kind == "movie" || len(o.Seasons) == 0 {
			return nil, ErrExists
		}
		// More seasons of a series that is already being followed.
		if len(seasons) == 0 {
			o.Seasons = nil
		} else {
			for _, s := range seasons {
				if !hasInt(o.Seasons, s) {
					o.Seasons = append(o.Seasons, s)
				}
			}
			sort.Ints(o.Seasons)
		}
		o.Status, o.NextSearch, o.Finished = Searching, time.Time{}, false
		m.saveRequest(o)
		m.kick()
		return o.clone(), nil
	}
	m.requests[r.ID] = r
	m.saveRequest(r)
	m.kick()
	return r.clone(), nil
}

// clone makes a copy that is safe to use without holding m.mu.
func (r *Request) clone() *Request {
	c := *r
	c.Done, c.Rejected = map[string]bool{}, map[string]time.Time{}
	for k, v := range r.Done {
		c.Done[k] = v
	}
	for k, v := range r.Rejected {
		c.Rejected[k] = v
	}
	c.Seasons = append([]int{}, r.Seasons...)
	return &c
}

func hasInt(l []int, x int) bool {
	for _, y := range l {
		if x == y {
			return true
		}
	}
	return false
}

// Retry looks for a request again right away.
func (m *Manager) Retry(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.requests[id]
	if r == nil {
		return ErrNotFound
	}
	r.NextSearch, r.Attempts, r.Rejected, r.Finished = time.Time{}, 0, map[string]time.Time{}, false
	if r.Status == Waiting {
		r.Status, r.Message = Searching, ""
	}
	m.saveRequest(r)
	m.kick()
	return nil
}

// Request returns one request.
func (m *Manager) Request(id string) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.requests[id]
	if r == nil {
		return nil, ErrNotFound
	}
	return r.clone(), nil
}

// Delete forgets a request and cancels its unfinished downloads.
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.requests[id] == nil {
		return ErrNotFound
	}
	for h, d := range m.downloads {
		if d.RequestID == id && d.State != Seeding {
			m.drop(h)
		}
	}
	delete(m.requests, id)
	return m.Store.DeleteDoc("request", id)
}

// Cancel removes a download. One that is unfinished will not be picked again.
func (m *Manager) Cancel(hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.downloads[hash]
	if d == nil {
		return ErrNotFound
	}
	if d.State == Seeding {
		m.drop(hash)
		return nil
	}
	m.reject(d, "cancelled; looking for another release")
	return nil
}

// drop and reject expect m.mu to be held.

func (m *Manager) drop(hash string) {
	m.engine.remove(hash)
	delete(m.downloads, hash)
	if err := m.Store.DeleteDoc("download", hash); err != nil {
		slog.Error("cannot delete download", "err", err)
	}
}

func (m *Manager) reject(d *Download, why string) {
	slog.Info("giving up on a release", "release", d.Release, "reason", why)
	if r := m.requests[d.RequestID]; r != nil {
		if r.Rejected == nil {
			r.Rejected = map[string]time.Time{}
		}
		r.Rejected[d.Hash] = time.Now()
		r.Status, r.Message, r.NextSearch = Searching, why, time.Time{}
		m.saveRequest(r)
	}
	m.drop(d.Hash)
	m.kick()
}

// watch follows the torrents.
func (m *Manager) watch(ctx context.Context) {
	defer m.wg.Done()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.mu.Lock()
		var ready []*Download
		active := 0
		for _, d := range m.downloads {
			if d.State == Fetching || d.State == Active {
				active++
			}
		}
		for _, d := range m.sorted() {
			if d.State == Queued {
				if active >= m.settings.MaxActive {
					continue
				}
				if err := m.engine.resume(d.Hash, d.Magnet); err != nil {
					m.reject(d, err.Error())
					continue
				}
				d.State, d.Moved = Fetching, time.Now()
				active++
				m.saveDownload(d)
			}
			if m.follow(d) {
				ready = append(ready, d)
			}
			if n%30 == 0 && m.downloads[d.Hash] != nil {
				m.saveDownload(d)
			}
		}
		m.mu.Unlock()
		for _, d := range ready {
			m.finish(ctx, d)
		}
	}
}

func (m *Manager) sorted() []*Download {
	out := []*Download{}
	for _, d := range m.downloads {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added.Before(out[j].Added) })
	return out
}

const (
	infoTimeout  = 15 * time.Minute
	stallTimeout = 2 * time.Hour
)

// follow updates one download and reports whether it is ready to import.
func (m *Manager) follow(d *Download) bool {
	p, ok := m.engine.progress(d.Hash)
	if !ok {
		if err := m.engine.resume(d.Hash, d.Magnet); err != nil {
			m.reject(d, err.Error())
		}
		return false
	}
	now := time.Now()
	d.Peers, d.Sent = p.Peers, d.sentBefore+p.Sent
	if d.State == Seeding {
		s := m.settings
		if s.SeedRatio == 0 || (d.Size > 0 && float64(d.Sent) >= s.SeedRatio*float64(d.Size)) || (s.SeedHours > 0 && now.Sub(d.Imported) > time.Duration(s.SeedHours)*time.Hour) {
			m.drop(d.Hash)
		}
		return false
	}
	if !p.HasInfo {
		if now.Sub(d.Moved) > infoTimeout {
			m.reject(d, "nobody is sharing that release; looking for another")
		}
		return false
	}
	if d.State == Fetching {
		d.State, d.Moved = Active, now
		if m.settings.MaxMovieGB > 0 && d.Size == 0 && len(d.Units) == 1 {
			limit := m.settings.MaxMovieGB
			if d.Units[0] != "movie" {
				limit = m.settings.MaxEpisodeGB
			}
			if float64(p.Size) > limit*1.1*(1<<30) {
				m.reject(d, "that release turned out to be too large; looking for another")
				return false
			}
		}
	}
	d.Size = p.Size
	if p.Done > d.Done || p.Checking {
		d.Moved = now
	}
	// Until everything is checked, what was there before is the better guess.
	if p.Done > d.Done || !p.Checking {
		d.Done = p.Done
	}
	if dt := now.Sub(d.lastAt).Seconds(); !d.lastAt.IsZero() && dt > 0 {
		d.Speed = int64(0.6*float64(d.Speed) + 0.4*float64(max(p.Recvd-d.lastRecvd, 0))/dt)
	}
	d.lastRecvd, d.lastAt = p.Recvd, now
	if p.Size > 0 && p.Done >= p.Size {
		return now.After(d.retryAt)
	}
	if now.Sub(d.Moved) > stallTimeout {
		m.reject(d, "the download stalled; looking for another release")
	}
	return false
}

func freeSpace(path string) int64 {
	for {
		if free, _, err := proc.Space(path); err == nil {
			return free
		}
		up := filepath.Dir(path)
		if up == path {
			return 1 << 62
		}
		path = up
	}
}

// finish moves a completed download into the library.
func (m *Manager) finish(ctx context.Context, d *Download) {
	m.mu.Lock()
	var r *Request
	if q := m.requests[d.RequestID]; q != nil {
		r = q.clone()
	}
	var lib *store.Library
	if r != nil {
		lib = m.target(r.Kind)
	}
	m.mu.Unlock()
	if r == nil {
		m.mu.Lock()
		m.drop(d.Hash)
		m.mu.Unlock()
		return
	}
	var done []string
	err := errors.New("there is no library to put it in")
	if lib != nil {
		done, err = m.importFiles(ctx, d, r, lib)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.downloads[d.Hash] == nil { // cancelled meanwhile
		return
	}
	q := m.requests[d.RequestID]
	var bad badRelease
	switch {
	case q == nil:
		m.drop(d.Hash)
		return
	case errors.As(err, &bad):
		m.reject(d, bad.Error())
		return
	case err != nil:
		// A problem on this machine, such as a full disk: keep the download and retry.
		if q.Message != err.Error() {
			slog.Error("cannot import a download", "release", d.Release, "err", err)
		}
		q.Message = "Downloaded, but it cannot be moved into the library: " + err.Error()
		m.saveRequest(q)
		d.retryAt = time.Now().Add(5 * time.Minute)
		return
	}
	for _, u := range done {
		q.Done[u] = true
	}
	q.Attempts, q.Message, q.NextSearch = 0, "", time.Time{}
	if q.Kind == "movie" {
		q.Status, q.Finished = Available, true
	}
	m.saveRequest(q)
	d.State, d.Imported, d.Speed = Seeding, time.Now(), 0
	m.saveDownload(d)
	slog.Info("added to the library", "title", q.Title, "release", d.Release)
	m.Lib.Kick()
	m.kick()
}

type badRelease string

func (b badRelease) Error() string { return string(b) }

func tag(r *Request) string {
	switch r.Provider {
	case "Tmdb":
		return " [tmdbid-" + r.ProviderID + "]"
	case "TvMaze":
		return " [tvmazeid-" + r.ProviderID + "]"
	}
	return ""
}

func folderName(r *Request) string {
	n := release.SafeName(r.Title)
	if r.Year != 0 {
		n += fmt.Sprintf(" (%d)", r.Year)
	}
	return n + tag(r)
}

func (m *Manager) importFiles(ctx context.Context, d *Download, r *Request, lib *store.Library) ([]string, error) {
	root, files := m.engine.files(d.Hash)
	var videos []string
	for _, f := range files {
		if release.IsVideo(filepath.Ext(f)) && !release.IsExtra(f) {
			videos = append(videos, f)
		}
	}
	if len(videos) == 0 {
		return nil, badRelease("that release contained no video; looking for another")
	}
	size := func(f string) int64 {
		if fi, err := os.Stat(filepath.Join(root, f)); err == nil {
			return fi.Size()
		}
		return 0
	}
	sort.Slice(videos, func(i, j int) bool { return size(videos[i]) > size(videos[j]) })

	quality := func(it *store.Item) string {
		for _, s := range it.Streams {
			if s.Type == "Video" {
				switch {
				case s.Width > 2600:
					return " - 2160p"
				case s.Width > 1500:
					return " - 1080p"
				case s.Width > 1000:
					return " - 720p"
				case s.Height > 0:
					return " - 480p"
				}
			}
		}
		return ""
	}
	check := func(f string) (*store.Item, error) {
		it := &store.Item{Path: filepath.Join(root, f)}
		if err := m.Lib.Probe(ctx, it); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, badRelease("that release does not play; looking for another")
		}
		return it, nil
	}

	if r.Kind == "movie" {
		it, err := check(videos[0])
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(lib.Paths[0], folderName(r))
		base := release.SafeName(r.Title)
		if r.Year != 0 {
			base += fmt.Sprintf(" (%d)", r.Year)
		}
		base = filepath.Join(dir, base+quality(it))
		if err := place(it.Path, base+strings.ToLower(filepath.Ext(it.Path))); err != nil {
			return nil, err
		}
		return []string{"movie"}, m.subtitles(root, files, videos[0], base, len(videos) == 1)
	}

	dir := filepath.Join(lib.Paths[0], folderName(r))
	if s := m.ownedSeries(r); s != nil && s.Path != "" && s.LibraryID == lib.ID {
		if rel, err := filepath.Rel(lib.Paths[0], s.Path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			dir = s.Path // keep all seasons together
		}
	}
	wanted := map[string]bool{}
	for _, u := range d.Units {
		wanted[u] = true
	}
	var done []string
	for _, f := range videos {
		p := release.Parse(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
		if p.Season < 0 || len(p.Episodes) == 0 {
			continue
		}
		var units []string
		need := false
		for _, e := range p.Episodes {
			u := unit(p.Season, e)
			units = append(units, u)
			need = need || wanted[u]
		}
		if !need {
			continue
		}
		it, err := check(f)
		if err != nil {
			return done, err
		}
		name := fmt.Sprintf("%s - S%02dE%02d", release.SafeName(r.Title), p.Season, p.Episodes[0])
		if n := len(p.Episodes); n > 1 {
			name += fmt.Sprintf("-E%02d", p.Episodes[n-1])
		}
		base := filepath.Join(dir, fmt.Sprintf("Season %02d", p.Season), name+quality(it))
		if err := place(it.Path, base+strings.ToLower(filepath.Ext(it.Path))); err != nil {
			return done, err
		}
		if err := m.subtitles(root, files, f, base, false); err != nil {
			return done, err
		}
		done = append(done, units...)
	}
	if len(done) == 0 {
		return nil, badRelease("that release did not contain the wanted episodes; looking for another")
	}
	return done, nil
}

// subtitles brings along the subtitle files that belong to a video.
func (m *Manager) subtitles(root string, files []string, video, base string, only bool) error {
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(video), filepath.Ext(video)))
	used := map[string]bool{}
	for _, f := range files {
		ext := strings.ToLower(filepath.Ext(f))
		if !release.IsSubtitle(ext) {
			continue
		}
		name := strings.ToLower(strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
		own := strings.HasPrefix(name, stem)
		if !own && !only && !strings.Contains(strings.ToLower(filepath.Dir(f)), stem) {
			continue
		}
		suffix := ""
		for _, w := range strings.FieldsFunc(strings.TrimPrefix(name, stem), func(r rune) bool { return strings.ContainsRune(" ._-()[]", r) }) {
			if c := library.LangCode(w); c != "" && suffix == "" {
				suffix = "." + c
			}
		}
		for _, w := range []string{"forced", "sdh"} {
			if strings.Contains(name, w) {
				suffix += "." + w
			}
		}
		to := base + suffix + ext
		if used[to] {
			continue
		}
		used[to] = true
		if err := place(filepath.Join(root, f), to); err != nil {
			return err
		}
	}
	return nil
}
