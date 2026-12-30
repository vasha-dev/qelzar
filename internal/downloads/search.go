package downloads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/sites"
	"github.com/vasha-dev/qelzar/internal/store"
)

func unit(season, episode int) string { return fmt.Sprintf("S%02dE%02d", season, episode) }

// place puts a file into the library: as a hard link when possible, so that it
// takes no extra space while the torrent is still being shared.
func place(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	src, err := os.Stat(from)
	if err != nil {
		return err
	}
	if have, err := os.Stat(to); err == nil {
		if os.SameFile(src, have) || have.Size() == src.Size() {
			return nil
		}
	}
	tmp := to + ".qelzar-part"
	os.Remove(tmp)
	if err := os.Link(from, tmp); err != nil {
		if free := freeSpace(filepath.Dir(to)); free < src.Size() {
			return fmt.Errorf("not enough space in %s", filepath.Dir(to))
		}
		if err := copyFile(from, tmp); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	// Torrent data is stored read-only; library files should be manageable.
	os.Chmod(tmp, 0o644)
	return os.Rename(tmp, to)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (m *Manager) ownedMovie(r *Request) *store.Item {
	key := release.Key(r.Title)
	for _, it := range m.Store.Items(func(it *store.Item) bool {
		return it.Type == "Movie" && (it.ProviderIDs[r.Provider] == r.ProviderID || (release.Key(it.Name) == key && it.Year == r.Year))
	}) {
		return it
	}
	return nil
}

func (m *Manager) ownedSeries(r *Request) *store.Item {
	key := release.Key(r.Title)
	for _, it := range m.Store.Items(func(it *store.Item) bool {
		return it.Type == "Series" && (it.ProviderIDs[r.Provider] == r.ProviderID || (release.Key(it.Name) == key && (it.Year == r.Year || it.Year == 0)))
	}) {
		return it
	}
	return nil
}

// ownedEpisodes lists the episodes of a series that are in the library.
func (m *Manager) ownedEpisodes(r *Request) map[string]bool {
	out := map[string]bool{}
	s := m.ownedSeries(r)
	if s == nil {
		return out
	}
	for _, e := range m.Store.Items(func(it *store.Item) bool {
		return it.Type == "Episode" && it.SeriesID == s.ID && it.Index != nil && it.ParentIndex != nil
	}) {
		last := *e.Index
		if e.IndexEnd != nil {
			last = *e.IndexEnd
		}
		for i := *e.Index; i <= last; i++ {
			out[unit(*e.ParentIndex, i)] = true
		}
	}
	return out
}

// search works through requests that are due, one at a time.
func (m *Manager) search(ctx context.Context) {
	defer m.wg.Done()
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		for {
			r := m.due()
			if r == nil || ctx.Err() != nil {
				break
			}
			m.serve(ctx, r)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.wake:
		}
	}
}

func (m *Manager) due() *Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best *Request
	now := time.Now()
	for _, r := range m.requests {
		if r.Finished || now.Before(r.NextSearch) || (r.Kind == "movie" && m.busy(r.ID)["movie"]) {
			continue
		}
		if best == nil || r.NextSearch.Before(best.NextSearch) || (r.NextSearch.Equal(best.NextSearch) && r.Created.Before(best.Created)) {
			best = r
		}
	}
	if best == nil {
		return nil
	}
	return best.clone()
}

// busy lists what is being downloaded for a request; m.mu must be held.
func (m *Manager) busy(id string) map[string]bool {
	out := map[string]bool{}
	for _, d := range m.downloads {
		if d.RequestID == id && d.State != Seeding {
			for _, u := range d.Units {
				out[u] = true
			}
		}
	}
	return out
}

// update applies a change to a stored request.
func (m *Manager) update(id string, fn func(*Request)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.requests[id]; r != nil {
		fn(r)
		m.saveRequest(r)
	}
}

func backoff(attempts int) time.Duration {
	return min(30*time.Minute<<min(max(attempts, 0), 6), 12*time.Hour)
}

// later schedules the next look at a request that could not be served yet.
func (m *Manager) later(id, msg string) {
	m.update(id, func(r *Request) {
		r.NextSearch = time.Now().Add(backoff(r.Attempts))
		r.Attempts++
		r.Message = msg
		if r.Status = Waiting; len(m.busy(id)) > 0 {
			r.Status = Downloading
		}
	})
}

// serve makes one round of progress on a request. It always sets NextSearch.
func (m *Manager) serve(ctx context.Context, r *Request) {
	if len(m.enabledSites()) == 0 {
		m.update(r.ID, func(q *Request) {
			q.Status, q.Message, q.NextSearch = Waiting, "Add a site to download from.", time.Now().Add(time.Hour)
		})
		return
	}
	if r.Kind == "movie" {
		if m.ownedMovie(r) != nil {
			m.update(r.ID, func(q *Request) { q.Status, q.Message, q.Finished = Available, "", true; q.Done["movie"] = true })
			return
		}
		m.update(r.ID, func(q *Request) { q.Status = Searching })
		w := want{kind: "movie", titles: []string{r.Title, r.AltTitle}, year: r.Year}
		q := sites.Query{Kind: "movie", Title: r.Title, Keywords: keywords(r.Title), Year: r.Year, IMDB: r.IMDB}
		if r.Year != 0 {
			q.Keywords += fmt.Sprintf(" %d", r.Year)
		}
		ok, msg := m.obtain(ctx, r, q, w, []string{"movie"})
		if !ok && r.Year != 0 && ctx.Err() == nil {
			// Not every site puts the year in the title.
			q.Keywords = keywords(r.Title)
			ok, msg = m.obtain(ctx, r, q, w, []string{"movie"})
		}
		if ctx.Err() == nil && !ok {
			m.later(r.ID, msg)
		}
		return
	}
	m.serveSeries(ctx, r)
}

// keywords drops punctuation that confuses the search of many sites.
func keywords(title string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("'", "", "’", "", ":", " ", ",", " ", "!", " ", "?", " ", "(", " ", ")", " ", "\"", " ", "/", " ").Replace(title)), " ")
}

func (m *Manager) serveSeries(ctx context.Context, r *Request) {
	d, err := m.Lib.Meta.Details(ctx, r.Provider, "series", r.ProviderID)
	if err != nil {
		if ctx.Err() == nil {
			m.later(r.ID, "The episode list is not available: "+err.Error())
		}
		return
	}
	have := m.ownedEpisodes(r)
	m.mu.Lock()
	busy := m.busy(r.ID)
	m.mu.Unlock()
	now := time.Now()
	type season struct{ aired, missing []library.Episode }
	seasons := map[int]*season{}
	upcoming := time.Time{}
	total, got, future := 0, 0, false
	for _, e := range d.Episodes {
		if (e.Season == 0 && !hasInt(r.Seasons, 0)) || (len(r.Seasons) > 0 && !hasInt(r.Seasons, e.Season)) {
			continue
		}
		s := seasons[e.Season]
		if s == nil {
			s = &season{}
			seasons[e.Season] = s
		}
		if e.Aired.IsZero() || e.Aired.After(now) {
			future = true
			if !e.Aired.IsZero() && (upcoming.IsZero() || e.Aired.Before(upcoming)) {
				upcoming = e.Aired
			}
			continue
		}
		total++
		s.aired = append(s.aired, e)
		u := unit(e.Season, e.Number)
		switch {
		case have[u] || r.Done[u]:
			got++
		case !busy[u]:
			s.missing = append(s.missing, e)
		}
	}
	m.update(r.ID, func(q *Request) {
		q.Total = total
		for u := range have {
			q.Done[u] = true
		}
	})

	nums := []int{}
	for n := range seasons {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	base := want{kind: "series", titles: []string{r.Title, r.AltTitle}, year: r.Year}
	searches, found, left := 0, false, 0
	msg := ""
	const perRound = 12 // keeps a long series from flooding the sites
	for _, n := range nums {
		s := seasons[n]
		if len(s.missing) == 0 {
			continue
		}
		if searches >= perRound || ctx.Err() != nil {
			left += len(s.missing)
			continue
		}
		q := sites.Query{Kind: "series", Title: r.Title, Season: n, IMDB: r.IMDB}
		w := base
		w.season, w.episodes = n, len(s.aired)
		if len(s.missing) == len(s.aired) && len(s.aired) > 1 {
			units := []string{}
			for _, e := range s.missing {
				units = append(units, unit(n, e.Number))
			}
			q.Keywords = fmt.Sprintf("%s S%02d", keywords(r.Title), n)
			searches++
			ok, _ := m.obtain(ctx, r, q, w, units)
			if ok {
				found = true
				continue
			}
		}
		for _, e := range s.missing {
			if searches >= perRound || ctx.Err() != nil {
				left++
				continue
			}
			w.episode, q.Episode = e.Number, e.Number
			q.Keywords = fmt.Sprintf("%s %s", keywords(r.Title), unit(n, e.Number))
			searches++
			ok, why := m.obtain(ctx, r, q, w, []string{unit(n, e.Number)})
			if ok {
				found = true
			} else {
				left++
				msg = why
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	m.update(r.ID, func(q *Request) {
		q.Message = ""
		loading := len(m.busy(r.ID)) > 0
		switch {
		case loading:
			q.Status = Downloading
		case left > 0:
			q.Status = Waiting
		default:
			q.Status = Available
		}
		if left > 0 {
			q.Message = fmt.Sprintf("%d of %d episodes not found yet. %s", left, total, msg)
			if found {
				q.Attempts = 0
			}
			q.NextSearch = time.Now().Add(backoff(q.Attempts))
			q.Attempts++
		} else {
			q.Attempts = 0
			q.NextSearch = time.Now().Add(12 * time.Hour)
			if !loading && d.Status == "Ended" && !future && got == total && total > 0 {
				q.Finished = true
			} else if !loading {
				q.Message = "Watching for new episodes."
			}
		}
		// New episodes usually turn up within hours of airing.
		if !upcoming.IsZero() && upcoming.Add(3*time.Hour).Before(q.NextSearch) && upcoming.Add(3*time.Hour).After(time.Now()) {
			q.NextSearch = upcoming.Add(3 * time.Hour)
		}
	})
}

type liveSite struct {
	id   string
	site *sites.Site
}

// HasSite reports whether there is any site to search.
func (m *Manager) HasSite() bool { return len(m.enabledSites()) > 0 }

func (m *Manager) enabledSites() []liveSite {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []liveSite{}
	for id, c := range m.configs {
		if s := m.live[id]; c.Enabled && s != nil {
			out = append(out, liveSite{id, s})
		}
	}
	return out
}

// obtain searches all sites and starts the best release. msg explains a failure.
func (m *Manager) obtain(ctx context.Context, r *Request, q sites.Query, w want, units []string) (ok bool, msg string) {
	list := m.enabledSites()
	set := m.Settings()
	var mu sync.Mutex
	var wg sync.WaitGroup
	var cs []candidate
	seen, failed := 0, 0
	reasons := map[string]int{}
	for _, l := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			rs, err := l.site.Search(sctx, q)
			if ctx.Err() != nil {
				return
			}
			m.siteResult(l.id, err)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				slog.Warn("site search failed", "site", l.id, "err", err)
				failed++
				return
			}
			for _, x := range rs {
				seen++
				score, info, why := judge(x, w, set)
				if why != "" {
					reasons[why]++
					continue
				}
				cs = append(cs, candidate{x, info, score, l.site})
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return false, ""
	}
	rank(cs)
	m.mu.Lock()
	rejected := map[string]bool{}
	if cur := m.requests[r.ID]; cur != nil {
		for h, at := range cur.Rejected {
			rejected[h] = time.Since(at) < 7*24*time.Hour
		}
	} else {
		m.mu.Unlock()
		return false, ""
	}
	m.mu.Unlock()
	tries := 0
	for _, c := range cs {
		if tries == 8 {
			break
		}
		if rejected[c.InfoHash] && c.InfoHash != "" {
			reasons["a release that failed before"]++
			continue
		}
		if free := freeSpace(m.Dir); c.Size > 0 && free < c.Size+(1<<30) {
			return false, fmt.Sprintf("Not enough disk space: %.1f GB needed.", float64(c.Size)/(1<<30)+1)
		}
		tries++
		err := m.begin(ctx, r, c, units, rejected)
		if err == nil {
			return true, ""
		}
		if ctx.Err() != nil {
			return false, ""
		}
		slog.Warn("cannot start a download", "release", c.Title, "err", err)
		reasons[err.Error()]++
	}
	switch {
	case failed == len(list):
		return false, "No site could be searched; see Sites for details."
	case seen == 0:
		return false, "No site has it yet."
	}
	top, n := "", 0
	for k, v := range reasons {
		if v > n || (v == n && k < top) {
			top, n = k, v
		}
	}
	return false, fmt.Sprintf("Found %d results, none suitable (mostly: %s).", seen, top)
}

// begin fetches the torrent of a candidate and queues it.
func (m *Manager) begin(ctx context.Context, r *Request, c candidate, units []string, rejected map[string]bool) error {
	magnet, file, err := c.site.Fetch(ctx, c.Result)
	if err != nil {
		return err
	}
	if len(file) > 0 {
		file = clean(ctx, file)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.requests[r.ID]
	if q == nil {
		return errors.New("the request was withdrawn")
	}
	hash, err := m.engine.add(magnet, file)
	if err != nil {
		return err
	}
	if rejected[hash] {
		m.engine.remove(hash)
		return errors.New("a release that failed before")
	}
	if old := m.downloads[hash]; old != nil {
		return errors.New("a release that is already downloading")
	}
	d := &Download{Hash: hash, RequestID: r.ID, Title: r.Title, Release: c.Title, Site: c.Site, Units: units, Magnet: magnet, State: Fetching, Size: c.Size,
		Added: time.Now(), Moved: time.Now()}
	active := 0
	for _, x := range m.downloads {
		if x.State == Fetching || x.State == Active {
			active++
		}
	}
	if active >= m.settings.MaxActive {
		// Keep the torrent file but wait for a free slot.
		d.State = Queued
		if t := m.engine.get(hash); t != nil {
			t.Drop()
		}
	}
	m.downloads[hash] = d
	m.saveDownload(d)
	q.Status, q.Message, q.Attempts = Downloading, "", 0
	m.saveRequest(q)
	slog.Info("downloading", "title", r.Title, "release", c.Title, "site", c.Site)
	return nil
}
