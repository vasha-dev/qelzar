package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/store"
)

// Metadata looks up titles. With a (free) TMDB key everything comes from TMDB;
// without one, series come from TVmaze and films from Wikipedia.
type Metadata struct {
	Key    func() string
	Client *http.Client
	mu     sync.Mutex
	cache  map[string]cached
}

type cached struct {
	at   time.Time
	body []byte
}

const userAgent = "qelzar/1.0 (https://github.com/vasha-dev/qelzar)"

// Title identifies a film or series at a provider and summarises it.
type Title struct {
	Provider string  `json:"provider"` // "Tmdb", "TvMaze" or "Wikipedia"
	ID       string  `json:"id"`
	Kind     string  `json:"kind"` // "movie" or "series"
	Name     string  `json:"name"`
	Year     int     `json:"year"`
	Overview string  `json:"overview"`
	Poster   string  `json:"poster"`
	Backdrop string  `json:"backdrop"`
	Rating   float64 `json:"rating"`
}

type Details struct {
	Title
	OriginalName, Tagline, OfficialRating, Status string
	Premiere, End                                 time.Time
	Genres, Studios, Tags, Trailers               []string
	People                                        []store.Person
	IDs                                           map[string]string
	Logo                                          string
	Seasons                                       map[int]Season
	Episodes                                      []Episode
}

type Season struct{ Name, Overview, Poster string }

type Episode struct {
	Season   int       `json:"season"`
	Number   int       `json:"number"`
	Name     string    `json:"name"`
	Overview string    `json:"overview"`
	Still    string    `json:"still"`
	Aired    time.Time `json:"aired"`
	Rating   float64   `json:"rating"`
}

// dropped reports whether the server hung up, which is usually a one-off.
func dropped(err error) bool {
	var op *net.OpError
	return errors.Is(err, io.EOF) || (errors.As(err, &op) && op.Op == "read" && !op.Timeout())
}

func (m *Metadata) getJSON(ctx context.Context, u string, hdr http.Header, v any) error {
	m.mu.Lock()
	if m.cache == nil {
		m.cache = map[string]cached{}
	}
	c, ok := m.cache[u]
	m.mu.Unlock()
	if !ok || time.Since(c.at) > time.Hour {
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "application/json")
		for k := range hdr {
			req.Header.Set(k, hdr.Get(k))
		}
		var res *http.Response
		for try := 0; ; try++ {
			wait := time.Duration(2*(try+1)) * time.Second
			if res, err = m.Client.Do(req); err == nil {
				if res.StatusCode != http.StatusTooManyRequests || try == 3 {
					break
				}
				res.Body.Close()
			} else if dropped(err) && try < 2 {
				wait /= 4
			} else {
				var ue *url.Error
				if errors.As(err, &ue) {
					return fmt.Errorf("%s: %w", req.URL.Host, ue.Err) // keep API keys out of messages
				}
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Errorf("%s answered %s", req.URL.Host, res.Status)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 20<<20))
		if err != nil {
			return err
		}
		c = cached{time.Now(), body}
		m.mu.Lock()
		if len(m.cache) > 500 {
			m.cache = map[string]cached{}
		}
		m.cache[u] = c
		m.mu.Unlock()
	}
	return json.Unmarshal(c.body, v)
}

func (m *Metadata) HasTMDB() bool { return m.Key() != "" }

// Search finds films, series, or both when kind is empty.
func (m *Metadata) Search(ctx context.Context, q, kind string, year int) ([]Title, error) {
	var out []Title
	var errs []error
	for _, k := range []string{"movie", "series"} {
		if kind != "" && kind != k {
			continue
		}
		var ts []Title
		var err error
		switch {
		case m.HasTMDB():
			ts, err = m.tmdbSearch(ctx, q, k, year)
		case k == "series":
			ts, err = m.tvmazeSearch(ctx, q)
		default:
			ts, err = m.wikiSearch(ctx, q, year)
		}
		out = append(out, ts...)
		if err != nil {
			errs = append(errs, err)
		}
	}
	key := release.Key(q)
	sort.SliceStable(out, func(i, j int) bool {
		return release.Key(out[i].Name) == key && release.Key(out[j].Name) != key
	})
	if len(out) > 0 {
		return out, nil
	}
	return out, errors.Join(errs...)
}

// Match picks the search result that really is the wanted title, if any.
func (m *Metadata) Match(ctx context.Context, name, kind string, year int) (*Title, error) {
	ts, err := m.Search(ctx, name, kind, year)
	if err != nil {
		return nil, err
	}
	key := release.Key(name)
	for _, slack := range []int{0, 1} {
		for _, t := range ts {
			if release.Key(t.Name) == key && (year == 0 || abs(t.Year-year) <= slack) {
				return &t, nil
			}
		}
	}
	if year != 0 {
		for _, t := range ts {
			k := release.Key(t.Name)
			if t.Year == year && (strings.HasPrefix(k, key) || strings.HasPrefix(key, k)) {
				return &t, nil
			}
		}
	}
	return nil, nil
}

func (m *Metadata) Details(ctx context.Context, provider, kind, id string) (*Details, error) {
	switch provider {
	case "Tmdb":
		if !m.HasTMDB() {
			return nil, errors.New("a TMDB key is needed to look up this title")
		}
		if kind == "series" {
			return m.tmdbSeries(ctx, id)
		}
		return m.tmdbMovie(ctx, id)
	case "TvMaze":
		return m.tvmazeSeries(ctx, id)
	case "Wikipedia":
		return m.wikiMovie(ctx, id)
	}
	return nil, fmt.Errorf("unknown metadata provider %q", provider)
}

// Popular lists trending titles for the discover page.
func (m *Metadata) Popular(ctx context.Context, kind string) ([]Title, error) {
	if m.HasTMDB() {
		path := map[string]string{"movie": "trending/movie/week", "series": "trending/tv/week"}[kind]
		var r struct{ Results []tmdbTitle }
		if err := m.tmdb(ctx, path, nil, &r); err != nil {
			return nil, err
		}
		return tmdbTitles(r.Results, kind), nil
	}
	if kind != "series" {
		return []Title{}, nil
	}
	var eps []struct {
		Embedded struct {
			Show tvmazeShow `json:"show"`
		} `json:"_embedded"`
	}
	day := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	if err := m.getJSON(ctx, "https://api.tvmaze.com/schedule/web?date="+day, nil, &eps); err != nil {
		return nil, err
	}
	seen, out, weight := map[int]bool{}, []Title{}, map[string]int{}
	for _, e := range eps {
		if s := e.Embedded.Show; s.ID != 0 && !seen[s.ID] && s.Image.Original != "" {
			seen[s.ID] = true
			t := s.title()
			weight[t.ID] = s.Weight
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return weight[out[i].ID] > weight[out[j].ID] })
	return out[:min(len(out), 30)], nil
}

// TMDB

const tmdbImg = "https://image.tmdb.org/t/p/"

type tmdbTitle struct {
	ID           int     `json:"id"`
	Title        string  `json:"title"`
	Name         string  `json:"name"`
	ReleaseDate  string  `json:"release_date"`
	FirstAirDate string  `json:"first_air_date"`
	Overview     string  `json:"overview"`
	PosterPath   string  `json:"poster_path"`
	BackdropPath string  `json:"backdrop_path"`
	Vote         float64 `json:"vote_average"`
}

func (m *Metadata) tmdb(ctx context.Context, path string, q url.Values, v any) error {
	if q == nil {
		q = url.Values{}
	}
	h := http.Header{}
	if key := m.Key(); len(key) > 60 { // v4 read token
		h.Set("Authorization", "Bearer "+key)
	} else {
		q.Set("api_key", key)
	}
	return m.getJSON(ctx, "https://api.themoviedb.org/3/"+path+"?"+q.Encode(), h, v)
}

func img(size, p string) string {
	if p == "" {
		return ""
	}
	return tmdbImg + size + p
}

func tmdbTitles(in []tmdbTitle, kind string) []Title {
	out := []Title{}
	for _, t := range in {
		x := Title{Provider: "Tmdb", ID: strconv.Itoa(t.ID), Kind: kind, Name: t.Title, Overview: t.Overview,
			Poster: img("w500", t.PosterPath), Backdrop: img("w1280", t.BackdropPath), Rating: t.Vote, Year: year(t.ReleaseDate)}
		if kind == "series" {
			x.Name, x.Year = t.Name, year(t.FirstAirDate)
		}
		out = append(out, x)
	}
	return out
}

func (m *Metadata) tmdbSearch(ctx context.Context, q, kind string, yr int) ([]Title, error) {
	v := url.Values{"query": {q}}
	path := "search/movie"
	if kind == "series" {
		path = "search/tv"
	} else if yr != 0 {
		v.Set("year", strconv.Itoa(yr))
	}
	var r struct{ Results []tmdbTitle }
	if err := m.tmdb(ctx, path, v, &r); err != nil {
		return nil, err
	}
	return tmdbTitles(r.Results, kind), nil
}

type named struct {
	Name string `json:"name"`
}

type tmdbFull struct {
	tmdbTitle
	OriginalTitle string  `json:"original_title"`
	OriginalName  string  `json:"original_name"`
	Tagline       string  `json:"tagline"`
	Status        string  `json:"status"`
	LastAirDate   string  `json:"last_air_date"`
	Genres        []named `json:"genres"`
	Companies     []named `json:"production_companies"`
	Networks      []named `json:"networks"`
	Keywords      struct {
		Keywords, Results []named
	} `json:"keywords"`
	ExternalIDs struct {
		Imdb string `json:"imdb_id"`
		Tvdb int    `json:"tvdb_id"`
	} `json:"external_ids"`
	Credits, AggregateCredits struct {
		Cast []tmdbPerson `json:"cast"`
		Crew []tmdbPerson `json:"crew"`
	}
	Images struct {
		Logos []struct {
			Path string `json:"file_path"`
		} `json:"logos"`
	} `json:"images"`
	Videos struct {
		Results []struct{ Site, Type, Key string } `json:"results"`
	} `json:"videos"`
	ReleaseDates struct {
		Results []struct {
			Country string `json:"iso_3166_1"`
			Dates   []struct {
				Cert string `json:"certification"`
			} `json:"release_dates"`
		} `json:"results"`
	} `json:"release_dates"`
	ContentRatings struct {
		Results []struct {
			Country string `json:"iso_3166_1"`
			Rating  string `json:"rating"`
		} `json:"results"`
	} `json:"content_ratings"`
	Seasons []struct {
		Number   int    `json:"season_number"`
		Name     string `json:"name"`
		Overview string `json:"overview"`
		Poster   string `json:"poster_path"`
	} `json:"seasons"`
}

type tmdbPerson struct {
	Name      string `json:"name"`
	Character string `json:"character"`
	Job       string `json:"job"`
	Profile   string `json:"profile_path"`
}

func (f *tmdbFull) details(kind string) *Details {
	d := &Details{Title: tmdbTitles([]tmdbTitle{f.tmdbTitle}, kind)[0], Tagline: f.Tagline, Status: f.Status,
		OriginalName: f.OriginalTitle, Premiere: day(f.ReleaseDate), IDs: map[string]string{"Tmdb": strconv.Itoa(f.ID)}}
	if kind == "series" {
		d.OriginalName, d.Premiere = f.OriginalName, day(f.FirstAirDate)
		if f.Status == "Ended" || f.Status == "Canceled" {
			d.Status, d.End = "Ended", day(f.LastAirDate)
		} else {
			d.Status = "Continuing"
		}
	}
	if f.ExternalIDs.Imdb != "" {
		d.IDs["Imdb"] = f.ExternalIDs.Imdb
	}
	if f.ExternalIDs.Tvdb != 0 {
		d.IDs["Tvdb"] = strconv.Itoa(f.ExternalIDs.Tvdb)
	}
	names := func(in []named, into *[]string) {
		for _, x := range in {
			*into = append(*into, x.Name)
		}
	}
	names(f.Genres, &d.Genres)
	names(f.Networks, &d.Studios)
	names(f.Companies, &d.Studios)
	names(f.Keywords.Keywords, &d.Tags)
	names(f.Keywords.Results, &d.Tags)
	for _, c := range f.Credits.Cast[:min(len(f.Credits.Cast), 20)] {
		d.People = append(d.People, store.Person{Name: c.Name, Role: c.Character, Type: "Actor", Image: img("w300", c.Profile)})
	}
	for _, c := range f.Credits.Crew {
		switch c.Job {
		case "Director", "Producer":
			d.People = append(d.People, store.Person{Name: c.Name, Role: c.Job, Type: c.Job, Image: img("w300", c.Profile)})
		case "Screenplay", "Writer":
			d.People = append(d.People, store.Person{Name: c.Name, Role: c.Job, Type: "Writer", Image: img("w300", c.Profile)})
		}
	}
	for _, v := range f.Videos.Results {
		if v.Site == "YouTube" && v.Type == "Trailer" {
			d.Trailers = append(d.Trailers, "https://www.youtube.com/watch?v="+v.Key)
		}
	}
	if len(f.Images.Logos) > 0 {
		d.Logo = img("w500", f.Images.Logos[0].Path)
	}
	for _, r := range f.ReleaseDates.Results {
		for _, x := range r.Dates {
			if r.Country == "US" && x.Cert != "" {
				d.OfficialRating = x.Cert
			}
		}
	}
	for _, r := range f.ContentRatings.Results {
		if r.Country == "US" {
			d.OfficialRating = r.Rating
		}
	}
	return d
}

func (m *Metadata) tmdbMovie(ctx context.Context, id string) (*Details, error) {
	var f tmdbFull
	err := m.tmdb(ctx, "movie/"+url.PathEscape(id), url.Values{"append_to_response": {"credits,external_ids,release_dates,keywords,images,videos"},
		"include_image_language": {"en,null"}}, &f)
	if err != nil {
		return nil, err
	}
	return f.details("movie"), nil
}

func (m *Metadata) tmdbSeries(ctx context.Context, id string) (*Details, error) {
	var f tmdbFull
	path := "tv/" + url.PathEscape(id)
	err := m.tmdb(ctx, path, url.Values{"append_to_response": {"credits,external_ids,content_ratings,keywords,images,videos"},
		"include_image_language": {"en,null"}}, &f)
	if err != nil {
		return nil, err
	}
	d := f.details("series")
	d.Seasons = map[int]Season{}
	for i := 0; i < len(f.Seasons); i += 20 {
		var want []string
		for _, s := range f.Seasons[i:min(i+20, len(f.Seasons))] {
			d.Seasons[s.Number] = Season{s.Name, s.Overview, img("w500", s.Poster)}
			want = append(want, fmt.Sprintf("season/%d", s.Number))
		}
		var r map[string]json.RawMessage
		if err := m.tmdb(ctx, path, url.Values{"append_to_response": {strings.Join(want, ",")}}, &r); err != nil {
			return nil, err
		}
		for _, w := range want {
			var s struct {
				Episodes []struct {
					Season   int     `json:"season_number"`
					Number   int     `json:"episode_number"`
					Name     string  `json:"name"`
					Overview string  `json:"overview"`
					Still    string  `json:"still_path"`
					Air      string  `json:"air_date"`
					Vote     float64 `json:"vote_average"`
				} `json:"episodes"`
			}
			if r[w] == nil || json.Unmarshal(r[w], &s) != nil {
				continue
			}
			for _, e := range s.Episodes {
				d.Episodes = append(d.Episodes, Episode{e.Season, e.Number, e.Name, e.Overview, img("w500", e.Still), day(e.Air), e.Vote})
			}
		}
	}
	return d, nil
}

// TVmaze

type tvmazeShow struct {
	ID        int      `json:"id"`
	Name      string   `json:"name"`
	Premiered string   `json:"premiered"`
	Ended     string   `json:"ended"`
	Status    string   `json:"status"`
	Summary   string   `json:"summary"`
	Genres    []string `json:"genres"`
	Weight    int      `json:"weight"`
	Rating    struct{ Average float64 }
	Image     struct{ Medium, Original string }
	Network   *named `json:"network"`
	Web       *named `json:"webChannel"`
	Externals struct {
		Tvdb int    `json:"thetvdb"`
		Imdb string `json:"imdb"`
	}
	Embedded struct {
		Episodes []struct {
			Season, Number int
			Name, Summary  string
			Airdate        string
			Rating         struct{ Average float64 }
			Image          struct{ Original string }
		} `json:"episodes"`
		Cast []struct {
			Person struct {
				Name  string
				Image struct{ Medium string }
			}
			Character struct{ Name string }
		} `json:"cast"`
		Images []struct {
			Type        string
			Resolutions struct{ Original struct{ URL string } }
		} `json:"images"`
		Seasons []struct {
			Number        int
			Name, Summary string
			Image         struct{ Original string }
		} `json:"seasons"`
	} `json:"_embedded"`
}

func (s tvmazeShow) title() Title {
	return Title{Provider: "TvMaze", ID: strconv.Itoa(s.ID), Kind: "series", Name: s.Name, Year: year(s.Premiered),
		Overview: plain(s.Summary), Poster: s.Image.Original, Rating: s.Rating.Average}
}

func (m *Metadata) tvmazeSearch(ctx context.Context, q string) ([]Title, error) {
	var r []struct{ Show tvmazeShow }
	if err := m.getJSON(ctx, "https://api.tvmaze.com/search/shows?q="+url.QueryEscape(q), nil, &r); err != nil {
		return nil, err
	}
	out := []Title{}
	for _, x := range r {
		out = append(out, x.Show.title())
	}
	return out, nil
}

func (m *Metadata) tvmazeSeries(ctx context.Context, id string) (*Details, error) {
	var s tvmazeShow
	err := m.getJSON(ctx, "https://api.tvmaze.com/shows/"+url.PathEscape(id)+"?embed[]=episodes&embed[]=cast&embed[]=images&embed[]=seasons", nil, &s)
	if err != nil {
		return nil, err
	}
	d := &Details{Title: s.title(), Status: "Continuing", Premiere: day(s.Premiered), Genres: s.Genres,
		IDs: map[string]string{"TvMaze": id}, Seasons: map[int]Season{}}
	if s.Status == "Ended" {
		d.Status, d.End = "Ended", day(s.Ended)
	}
	if s.Externals.Imdb != "" {
		d.IDs["Imdb"] = s.Externals.Imdb
	}
	if s.Externals.Tvdb != 0 {
		d.IDs["Tvdb"] = strconv.Itoa(s.Externals.Tvdb)
	}
	for _, n := range []*named{s.Network, s.Web} {
		if n != nil && n.Name != "" {
			d.Studios = append(d.Studios, n.Name)
		}
	}
	for _, i := range s.Embedded.Images {
		if i.Type == "background" && d.Backdrop == "" {
			d.Backdrop = i.Resolutions.Original.URL
		}
	}
	for _, x := range s.Embedded.Seasons {
		d.Seasons[x.Number] = Season{x.Name, plain(x.Summary), x.Image.Original}
	}
	for _, c := range s.Embedded.Cast[:min(len(s.Embedded.Cast), 20)] {
		d.People = append(d.People, store.Person{Name: c.Person.Name, Role: c.Character.Name, Type: "Actor", Image: c.Person.Image.Medium})
	}
	for _, e := range s.Embedded.Episodes {
		if e.Number > 0 {
			d.Episodes = append(d.Episodes, Episode{e.Season, e.Number, e.Name, plain(e.Summary), e.Image.Original, day(e.Airdate), e.Rating.Average})
		}
	}
	return d, nil
}

// Wikipedia

type wikiPage struct {
	PageID      int    `json:"pageid"`
	Title       string `json:"title"`
	Index       int    `json:"index"`
	Description string `json:"description"`
	Extract     string `json:"extract"`
	Original    struct{ Source string }
	Thumbnail   struct{ Source string }
}

var (
	reFilm   = regexp.MustCompile(`(?i)\b((?:18|19|20)\d{2})\b.*\b(film|movie)\b`)
	reFilmX  = regexp.MustCompile(`(?i)\b(films|film series|soundtrack|franchise|festival|awards)\b`)
	reParens = regexp.MustCompile(`\s*\([^)]*\)$`)
	reTags   = regexp.MustCompile(`<[^>]+>`)
)

func (p *wikiPage) merge(q wikiPage) {
	for dst, src := range map[*string]string{&p.Description: q.Description, &p.Extract: q.Extract, &p.Original.Source: q.Original.Source, &p.Thumbnail.Source: q.Thumbnail.Source} {
		if *dst == "" {
			*dst = src
		}
	}
}

func (p wikiPage) film() (Title, bool) {
	m := reFilm.FindStringSubmatch(p.Description)
	if m == nil {
		// "Metropolis (1927 film)" is only described as a "German silent film".
		m = reFilm.FindStringSubmatch(reParens.FindString(p.Title))
	}
	if m == nil || reFilmX.MatchString(p.Description) {
		return Title{}, false
	}
	t := Title{Provider: "Wikipedia", ID: strconv.Itoa(p.PageID), Kind: "movie", Name: reParens.ReplaceAllString(p.Title, ""),
		Year: atoi(m[1]), Overview: p.Extract, Poster: p.Original.Source}
	if t.Poster == "" {
		t.Poster = p.Thumbnail.Source
	}
	return t, true
}

func (m *Metadata) wiki(ctx context.Context, q url.Values) ([]wikiPage, error) {
	for k, v := range map[string]string{"action": "query", "format": "json", "formatversion": "2", "prop": "description|extracts|pageimages",
		"exintro": "1", "explaintext": "1", "exlimit": "20", "piprop": "original|thumbnail", "pithumbsize": "500", "pilicense": "any", "pilimit": "20", "redirects": "1"} {
		q.Set(k, v)
	}
	// Long answers come in parts, each with some of the fields of some pages.
	byID := map[int]*wikiPage{}
	for range 5 {
		var r struct {
			Continue map[string]any
			Query    struct{ Pages []wikiPage }
		}
		if err := m.getJSON(ctx, "https://en.wikipedia.org/w/api.php?"+q.Encode(), nil, &r); err != nil {
			return nil, err
		}
		for _, p := range r.Query.Pages {
			if old := byID[p.PageID]; old != nil {
				old.merge(p)
			} else {
				byID[p.PageID] = &p
			}
		}
		// "gsroffset" would lead to the next page of results, which is not wanted.
		if r.Continue == nil || r.Continue["gsroffset"] != nil {
			break
		}
		for k, v := range r.Continue {
			q.Set(k, fmt.Sprint(v))
		}
	}
	pages := []wikiPage{}
	for _, p := range byID {
		pages = append(pages, *p)
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Index < pages[j].Index })
	return pages, nil
}

func (m *Metadata) wikiSearch(ctx context.Context, q string, yr int) ([]Title, error) {
	s := q + " film"
	if yr != 0 {
		s = fmt.Sprintf("%s %d film", q, yr)
	}
	pages, err := m.wiki(ctx, url.Values{"generator": {"search"}, "gsrsearch": {s}, "gsrlimit": {"15"}})
	if err != nil {
		return nil, err
	}
	out := []Title{}
	for _, p := range pages {
		if t, ok := p.film(); ok {
			out = append(out, t)
		}
	}
	return out, nil
}

func (m *Metadata) wikiMovie(ctx context.Context, id string) (*Details, error) {
	pages, err := m.wiki(ctx, url.Values{"pageids": {id}})
	if err != nil {
		return nil, err
	}
	for _, p := range pages {
		if t, ok := p.film(); ok {
			return &Details{Title: t, IDs: map[string]string{"Wikipedia": id}}, nil
		}
	}
	return nil, errors.New("Wikipedia page is not about a film")
}

func plain(html string) string {
	s := reTags.ReplaceAllString(html, "")
	return strings.TrimSpace(strings.NewReplacer("&amp;", "&", "&quot;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">", "&nbsp;", " ").Replace(s))
}

func day(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }

func year(s string) int {
	if len(s) < 4 {
		return 0
	}
	return atoi(s[:4])
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
