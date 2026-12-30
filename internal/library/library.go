// Package library keeps the media library in step with the files on disk.
package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/store"
)

type Library struct {
	Store           *store.Store
	Meta            *Metadata
	FFmpeg, FFprobe string
	CacheDir        string
	// OnChange is told which items were added, updated and removed.
	OnChange func(added, updated, removed []string)

	scan sync.Mutex
	kick chan struct{}
	once sync.Once

	stateMu  sync.Mutex
	scanning bool
	lastScan time.Time
}

func (l *Library) Scanning() (bool, time.Time) {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	return l.scanning, l.lastScan
}

func (l *Library) init() { l.once.Do(func() { l.kick = make(chan struct{}, 1) }) }

// Kick asks for a scan soon, without waiting for it.
func (l *Library) Kick() {
	l.init()
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// Run scans at start, on demand and periodically until ctx ends.
func (l *Library) Run(ctx context.Context, every time.Duration) {
	l.init()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := l.Scan(ctx); err != nil && ctx.Err() == nil {
			slog.Error("library scan", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.kick:
		}
	}
}

type changes struct{ added, updated, removed []string }

// Scan brings every library up to date and then fetches missing metadata.
func (l *Library) Scan(ctx context.Context) error {
	l.scan.Lock()
	defer l.scan.Unlock()
	l.stateMu.Lock()
	l.scanning = true
	l.stateMu.Unlock()
	defer func() {
		l.stateMu.Lock()
		l.scanning, l.lastScan = false, time.Now()
		l.stateMu.Unlock()
	}()
	var errs []error
	var ch changes
	for _, lib := range l.Store.Libraries() {
		if err := l.scanLibrary(ctx, lib, &ch); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", lib.Name, err))
		}
		l.notify(&ch)
	}
	l.fetchMetadata(ctx, &ch)
	l.notify(&ch)
	return errors.Join(errs...)
}

func (l *Library) notify(ch *changes) {
	if l.OnChange != nil && len(ch.added)+len(ch.updated)+len(ch.removed) > 0 {
		l.OnChange(ch.added, ch.updated, ch.removed)
	}
	*ch = changes{}
}

func (l *Library) scanLibrary(ctx context.Context, lib *store.Library, ch *changes) error {
	var errs []error
	seen := map[string]bool{}
	var offline []string
	for _, root := range lib.Paths {
		ents, err := os.ReadDir(root)
		had := len(l.Store.Items(func(it *store.Item) bool {
			return it.LibraryID == lib.ID && it.Path != "" && within(root, it.Path)
		})) > 0
		// A disk that is not mounted looks like a missing or empty folder. Keep
		// its items instead of wiping the library.
		if err != nil || (len(ents) == 0 && had) {
			offline = append(offline, root)
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				slog.Warn("skipping unreadable path", "path", p, "err", err)
				offline = append(offline, p)
				return nil
			}
			if p != root && proc.Hidden(d) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() || !release.IsVideo(filepath.Ext(p)) {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if parts := strings.SplitN(rel, string(filepath.Separator), 2); len(parts) == 2 && release.IsExtra(parts[1]) {
				return nil
			}
			if err := l.addFile(ctx, lib, root, p, seen, ch); err != nil && ctx.Err() == nil {
				slog.Warn("cannot add file", "path", p, "err", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	var gone []string
	for _, it := range l.Store.Items(func(it *store.Item) bool { return it.LibraryID == lib.ID && !seen[it.ID] }) {
		keep := false
		for _, o := range offline {
			keep = keep || within(o, it.Path)
		}
		if !keep {
			gone = append(gone, it.ID)
		}
	}
	ch.removed = append(ch.removed, gone...)
	return errors.Join(append(errs, l.Store.DeleteItems(gone))...)
}

func within(root, p string) bool {
	r, err := filepath.Rel(root, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

func (l *Library) addFile(ctx context.Context, lib *store.Library, root, path string, seen map[string]bool, ch *changes) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	id := store.HashID("file", lib.ID, path)
	old := l.Store.Item(id)
	subs := len(externalSubs(path, 0))
	if old != nil && old.Size == fi.Size() && old.Modified.Equal(fi.ModTime()) && countExternal(old.Streams) == subs {
		seen[id], seen[old.SeasonID], seen[old.SeriesID] = true, true, true
		return nil
	}
	if old != nil {
		seen[id], seen[old.SeasonID], seen[old.SeriesID] = true, true, true
	}

	it := &store.Item{ID: id, LibraryID: lib.ID, ParentID: lib.ID, Created: fi.ModTime()}
	if old != nil {
		c := *old
		it = &c
	}
	it.Path, it.Size, it.Modified = path, fi.Size(), fi.ModTime()
	if err := l.Probe(ctx, it); err != nil {
		return err
	}
	if old == nil {
		it.Created = time.Now()
		file := release.Parse(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
		rel, _ := filepath.Rel(root, path)
		parts := strings.Split(rel, string(filepath.Separator))
		switch lib.Type {
		case "tvshows":
			if err := l.addEpisode(lib, root, parts, file, it, seen, ch); err != nil {
				return err
			}
		case "movies":
			it.Type, it.Name, it.Year = "Movie", file.Title, file.Year
			it.ProviderIDs = release.IDTag(path)
			if len(parts) > 1 {
				if d := release.Parse(parts[len(parts)-2]); d.Year != 0 && d.Title != "" {
					it.Name, it.Year = d.Title, d.Year
				}
			}
		default:
			it.Type, it.Name = "Video", strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			it.MetaAt = time.Now()
		}
		if it.Name == "" {
			it.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		if it.SortName == "" {
			it.SortName = release.SortName(it.Name)
		}
		if it.Year != 0 {
			it.Premiere = time.Date(it.Year, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		it.Images = map[string]string{}
		ch.added = append(ch.added, id)
	} else {
		ch.updated = append(ch.updated, id)
	}
	localImages(it)
	seen[id] = true
	return l.Store.PutItem(it)
}

func countExternal(st []store.Stream) (n int) {
	for _, s := range st {
		if s.External {
			n++
		}
	}
	return
}

func (l *Library) addEpisode(lib *store.Library, root string, parts []string, file release.Info, it *store.Item, seen map[string]bool, ch *changes) error {
	name, yr := file.Title, file.Year
	ids := map[string]string{}
	dir := filepath.Dir(it.Path)
	if len(parts) > 1 {
		dir = filepath.Join(root, parts[0])
		d := release.Parse(parts[0])
		if d.Title != "" {
			name, yr = d.Title, d.Year
		}
		ids = release.IDTag(parts[0])
	}
	if name == "" {
		name = "Unknown"
	}
	season := file.Season
	if season < 0 {
		season = 1
		for _, p := range parts[:len(parts)-1] {
			if d := release.Parse("x " + p); d.Season >= 0 {
				season = d.Season
			} else if strings.EqualFold(p, "specials") {
				season = 0
			}
		}
	}

	series := &store.Item{ID: store.HashID("series", lib.ID, release.Key(name), strconv.Itoa(yr)), LibraryID: lib.ID, ParentID: lib.ID,
		Type: "Series", Name: name, SortName: release.SortName(name), Year: yr, Path: dir, Created: time.Now(),
		ProviderIDs: ids, Images: map[string]string{}, Status: "Continuing"}
	if old := l.Store.Item(series.ID); old == nil {
		localImages(series)
		if err := l.Store.PutItem(series); err != nil {
			return err
		}
		ch.added = append(ch.added, series.ID)
	}
	sn := &store.Item{ID: store.HashID("season", series.ID, strconv.Itoa(season)), LibraryID: lib.ID, ParentID: series.ID, SeriesID: series.ID,
		Type: "Season", Name: fmt.Sprintf("Season %d", season), SortName: fmt.Sprintf("%04d", season), Index: &season,
		Path: filepath.Dir(it.Path), Created: time.Now(), Images: map[string]string{}}
	if season == 0 {
		sn.Name = "Specials"
	}
	if l.Store.Item(sn.ID) == nil {
		if err := l.Store.PutItem(sn); err != nil {
			return err
		}
		ch.added = append(ch.added, sn.ID)
		// The new season needs its artwork and episode details.
		if s := l.Store.Item(series.ID); s != nil {
			s.MetaAt = time.Time{}
			if err := l.Store.PutItem(s); err != nil {
				return err
			}
		}
	}
	seen[series.ID], seen[sn.ID] = true, true

	it.Type, it.SeriesID, it.SeasonID, it.ParentID, it.ParentIndex = "Episode", series.ID, sn.ID, sn.ID, &season
	it.Name = strings.TrimSuffix(filepath.Base(it.Path), filepath.Ext(it.Path))
	num := 0
	if len(file.Episodes) > 0 {
		num = file.Episodes[0]
		it.Index = &num
		it.Name = fmt.Sprintf("Episode %d", num)
		if last := file.Episodes[len(file.Episodes)-1]; last != num {
			it.IndexEnd = &last
		}
	}
	it.SortName = fmt.Sprintf("%03d - %04d - %s", season, num, it.Name)
	return nil
}

// localImages picks up artwork stored next to the media.
func localImages(it *store.Item) {
	dir := it.Path
	if it.IsVideo() {
		dir = filepath.Dir(dir)
	}
	if it.Type == "Episode" {
		return
	}
	if it.Images == nil {
		it.Images = map[string]string{}
	}
	for kind, names := range map[string][]string{"Primary": {"poster", "folder", "cover"}, "Backdrop": {"fanart", "backdrop"}, "Logo": {"logo"}} {
		for _, n := range names {
			for _, ext := range []string{".jpg", ".png", ".webp"} {
				if p := filepath.Join(dir, n+ext); fileExists(p) {
					it.Images[kind] = p
				}
			}
		}
	}
}

func fileExists(p string) bool { fi, err := os.Stat(p); return err == nil && !fi.IsDir() }

func (l *Library) fetchMetadata(ctx context.Context, ch *changes) {
	items := l.Store.Items(func(it *store.Item) bool {
		if it.Type != "Movie" && it.Type != "Series" {
			return false
		}
		if it.Type == "Series" && it.Status == "Continuing" && time.Since(it.MetaAt) > 24*time.Hour {
			return true
		}
		return it.MetaAt.IsZero() || (len(it.ProviderIDs) == 0 && time.Since(it.MetaAt) > 24*time.Hour)
	})
	sort.Slice(items, func(i, j int) bool { return items[i].Created.After(items[j].Created) })
	for _, it := range items {
		if ctx.Err() != nil {
			return
		}
		if err := l.Refresh(ctx, it.ID, ch); err != nil && ctx.Err() == nil {
			slog.Warn("metadata lookup failed; will retry at the next scan", "title", it.Name, "err", err)
		}
	}
	// Whatever still has no picture gets a frame from the video itself.
	for _, it := range l.Store.Items(func(it *store.Item) bool { return it.IsVideo() && it.Images["Primary"] == "" }) {
		if ctx.Err() != nil {
			return
		}
		out := filepath.Join(l.CacheDir, "frames", it.ID+".jpg")
		if err := l.Frame(ctx, it, out); err != nil {
			slog.Warn("cannot grab a frame", "path", it.Path, "err", err)
			continue
		}
		c := *it
		c.Images = cloneMap(it.Images)
		c.Images["Primary"] = out
		if l.Store.PutItem(&c) == nil {
			ch.updated = append(ch.updated, c.ID)
		}
	}
}

func (l *Library) Frame(ctx context.Context, it *store.Item, out string) error {
	if fileExists(out) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	at := fmt.Sprintf("%.2f", float64(it.Ticks)/1e7*0.2)
	b, err := proc.CommandContext(ctx, l.FFmpeg, "-v", "error", "-y", "-ss", at, "-i", "file:"+it.Path, "-frames:v", "1", "-vf", "scale=640:-2", "file:"+out).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(b)))
	}
	if !fileExists(out) {
		return errors.New("no frame produced")
	}
	return nil
}

func cloneMap(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Refresh looks up one film or series and applies the result to it.
func (l *Library) Refresh(ctx context.Context, id string, ch *changes) error {
	it := l.Store.Item(id)
	if it == nil {
		return store.ErrNotFound
	}
	if ch == nil {
		c := changes{}
		ch = &c
		defer l.notify(ch)
	}
	kind := "movie"
	if it.Type == "Series" {
		kind = "series"
	}
	var d *Details
	var err error
	for _, p := range []string{"Tmdb", "TvMaze", "Wikipedia"} {
		if pid := it.ProviderIDs[p]; pid != "" && (p != "Tmdb" || l.Meta.HasTMDB()) {
			if d, err = l.Meta.Details(ctx, p, kind, pid); err != nil {
				return err
			}
			break
		}
	}
	if d == nil {
		t, err := l.Meta.Match(ctx, it.Name, kind, it.Year)
		if err != nil {
			return err
		}
		if t != nil {
			if d, err = l.Meta.Details(ctx, t.Provider, kind, t.ID); err != nil {
				return err
			}
		}
	}
	it.MetaAt = time.Now()
	if d != nil {
		apply(it, d)
	}
	if err := l.Store.PutItem(it); err != nil {
		return err
	}
	ch.updated = append(ch.updated, it.ID)
	if d == nil || kind != "series" {
		return nil
	}
	eps := map[[2]int]Episode{}
	for _, e := range d.Episodes {
		eps[[2]int{e.Season, e.Number}] = e
	}
	for _, c := range l.Store.Items(func(x *store.Item) bool { return x.SeriesID == id }) {
		x := *c
		x.Images = cloneMap(c.Images)
		switch x.Type {
		case "Season":
			s, ok := d.Seasons[*x.Index]
			if !ok {
				continue
			}
			if s.Name != "" {
				x.Name = s.Name
			}
			x.Overview = s.Overview
			setImage(&x, "Primary", s.Poster)
			for _, e := range d.Episodes {
				if e.Season == *x.Index && !e.Aired.IsZero() {
					x.Premiere, x.Year = e.Aired, e.Aired.Year()
					break
				}
			}
		case "Episode":
			if x.Index == nil || x.ParentIndex == nil {
				continue
			}
			e, ok := eps[[2]int{*x.ParentIndex, *x.Index}]
			if !ok {
				continue
			}
			if e.Name != "" {
				x.Name = e.Name
				x.SortName = fmt.Sprintf("%03d - %04d - %s", *x.ParentIndex, *x.Index, e.Name)
			}
			x.Overview, x.Premiere, x.Rating = e.Overview, e.Aired, e.Rating
			if !e.Aired.IsZero() {
				x.Year = e.Aired.Year()
			}
			setImage(&x, "Primary", e.Still)
		}
		if err := l.Store.PutItem(&x); err != nil {
			return err
		}
		ch.updated = append(ch.updated, x.ID)
	}
	return nil
}

func apply(it *store.Item, d *Details) {
	it.Name, it.SortName, it.OriginalTitle = d.Name, release.SortName(d.Name), d.OriginalName
	it.Overview, it.Tagline, it.OfficialRating, it.Rating = d.Overview, d.Tagline, d.OfficialRating, d.Rating
	it.Genres, it.Studios, it.Tags, it.Trailers, it.People = d.Genres, d.Studios, d.Tags, d.Trailers, d.People
	it.Status, it.EndDate = d.Status, d.End
	if d.Year != 0 {
		it.Year = d.Year
	}
	if !d.Premiere.IsZero() {
		it.Premiere = d.Premiere
	} else if it.Year != 0 {
		it.Premiere = time.Date(it.Year, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	it.ProviderIDs = cloneMap(it.ProviderIDs)
	for k, v := range d.IDs {
		it.ProviderIDs[k] = v
	}
	it.Images = cloneMap(it.Images)
	setImage(it, "Primary", d.Poster)
	setImage(it, "Backdrop", d.Backdrop)
	setImage(it, "Logo", d.Logo)
}

// setImage uses downloaded artwork unless the user supplied their own file.
func setImage(it *store.Item, kind, src string) {
	cur := it.Images[kind]
	if src != "" && (cur == "" || strings.HasPrefix(cur, "http") || strings.HasSuffix(cur, filepath.Join("frames", it.ID+".jpg"))) {
		it.Images[kind] = src
	}
}

// LangCode turns "en", "eng" or "English" into a three letter code.
func LangCode(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if b, err := language.ParseBase(s); err == nil && len(s) <= 3 {
		if n := display.English.Languages().Name(b); n != "" {
			return b.ISO3()
		}
	}
	for _, t := range display.Supported.Tags() {
		if strings.EqualFold(display.English.Languages().Name(t), s) {
			b, _ := t.Base()
			return b.ISO3()
		}
	}
	return ""
}

// LangName gives the English name of a language code.
func LangName(code string) string {
	b, err := language.ParseBase(code)
	if err != nil {
		return code
	}
	if n := display.English.Languages().Name(b); n != "" {
		return n
	}
	return code
}
