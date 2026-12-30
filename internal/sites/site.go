package sites

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/net/publicsuffix"
)

// Site is a definition together with the user's settings for it.
type Site struct {
	Def      *Definition
	Settings map[string]string
	BaseURL  string

	client   *http.Client
	mu       sync.Mutex
	next     time.Time
	loginMu  sync.Mutex
	loggedIn bool
}

type Query struct {
	Kind     string // "movie" or "series"
	Keywords string
	Title    string
	Year     int
	Season   int
	Episode  int
	IMDB     string
}

type Result struct {
	Site     string `json:"site"`
	Title    string `json:"title"`
	Details  string `json:"details"`
	Magnet   string `json:"-"`
	Download string `json:"-"`
	InfoHash string `json:"infoHash"`
	Size     int64  `json:"size"`
	Seeders  int    `json:"seeders"` // -1 when the site does not say
	Leechers int    `json:"leechers"`
	Kind     string `json:"kind"`
	Date     string `json:"date"`
}

func New(def *Definition, settings map[string]string, baseURL string) *Site {
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	s := &Site{Def: def, Settings: settings, BaseURL: baseURL}
	if s.BaseURL == "" {
		s.BaseURL = string(def.Links[0])
	}
	if !strings.HasSuffix(s.BaseURL, "/") {
		s.BaseURL += "/"
	}
	s.client = &http.Client{Jar: jar, Timeout: 45 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return errors.New("too many redirects")
		}
		if r.URL.Scheme != "http" && r.URL.Scheme != "https" {
			return http.ErrUseLastResponse // a redirect to a magnet link
		}
		return nil
	}}
	return s
}

func (s *Site) vars(q Query) *vars {
	conf := map[string]string{"sitelink": s.BaseURL}
	for _, st := range s.Def.Settings {
		n := string(st.Name)
		v, ok := s.Settings[n]
		if !ok {
			v = string(st.Default)
		}
		if st.Type == "checkbox" {
			v = map[bool]string{true: "True", false: ""}[strings.EqualFold(v, "true")]
		}
		conf[n] = v
	}
	num := func(n int) string {
		if n <= 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	ep := ""
	if q.Season > 0 {
		ep = fmt.Sprintf("S%02d", q.Season)
		if q.Episode > 0 {
			ep += fmt.Sprintf("E%02d", q.Episode)
		}
	}
	now := time.Now()
	query := map[string]string{"Q": q.Title, "Series": "", "Movie": "", "Keywords": q.Keywords, "Year": num(q.Year), "Season": num(q.Season), "Ep": num(q.Episode),
		"Episode": ep, "IMDBID": q.IMDB, "IMDBIDShort": strings.TrimPrefix(q.IMDB, "tt"), "Type": map[string]string{"movie": "movie-search", "series": "tv-search"}[q.Kind],
		"TMDBID": "", "TVDBID": "", "TVMazeID": "", "Limit": "", "Offset": "", "Page": ""}
	return &vars{Keywords: q.Keywords, Query: query, Config: conf, Categories: s.Def.categories(q.Kind), Result: map[string]string{}, True: "True",
		Today: map[string]string{"Year": strconv.Itoa(now.Year()), "Month": strconv.Itoa(int(now.Month())), "Day": strconv.Itoa(now.Day())}}
}

type page struct {
	body   []byte
	url    *url.URL
	header http.Header
	code   int
	xml    bool
}

// parseXML builds a tree that CSS selectors work on. An HTML parser would not do:
// it treats <link> as empty and closes elements by its own rules.
func parseXML(b []byte) (*goquery.Document, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict, d.CharsetReader = false, charset.NewReaderLabel
	root := &html.Node{Type: html.DocumentNode}
	at := root
	name := func(n xml.Name) string { return strings.ToLower(n.Local) }
	for {
		t, err := d.Token()
		if err == io.EOF {
			return goquery.NewDocumentFromNode(root), nil
		}
		if err != nil {
			return nil, fmt.Errorf("the site sent a damaged feed: %w", err)
		}
		switch x := t.(type) {
		case xml.StartElement:
			n := &html.Node{Type: html.ElementNode, Data: name(x.Name)}
			for _, a := range x.Attr {
				n.Attr = append(n.Attr, html.Attribute{Key: name(a.Name), Val: a.Value})
			}
			at.AppendChild(n)
			at = n
		case xml.EndElement:
			if at.Parent != nil {
				at = at.Parent
			}
		case xml.CharData:
			at.AppendChild(&html.Node{Type: html.TextNode, Data: string(x)})
		}
	}
}

func (p *page) html() (*goquery.Document, error) {
	if p.xml {
		return parseXML(p.body)
	}
	r, err := charset.NewReader(bytes.NewReader(p.body), p.header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	return goquery.NewDocumentFromReader(r)
}

func (s *Site) resolve(ref string) (*url.URL, error) {
	b, err := url.Parse(s.BaseURL)
	if err != nil {
		return nil, err
	}
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return nil, err
	}
	return b.ResolveReference(r), nil
}

func (s *Site) fetch(ctx context.Context, method string, u *url.URL, form url.Values, hdr http.Header) (*page, error) {
	// One request at a time, no faster than the site asks for.
	delay := time.Duration(s.Def.RequestDelay * float64(time.Second))
	s.mu.Lock()
	wait := time.Until(s.next)
	s.next = time.Now().Add(max(wait, 0) + max(delay, 500*time.Millisecond))
	s.mu.Unlock()
	if wait > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	rq, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	rq.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36 qelzar/1.0")
	rq.Header.Set("Accept", "text/html,application/json,application/xhtml+xml,*/*;q=0.8")
	if form != nil {
		rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		rq.Header[k] = v
	}
	if s.Def.Login != nil && s.Def.Login.Method == "cookie" && u.Host == hostOf(s.BaseURL) {
		c := s.Settings["cookie"]
		for _, i := range s.Def.Login.Inputs {
			if strings.EqualFold(i.Key, "cookie") {
				if x, err := s.vars(Query{}).expand(string(i.Val), nil); err == nil {
					c = x
				}
			}
		}
		rq.Header.Set("Cookie", c)
	}
	res, err := s.client.Do(rq)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the address may contain keys
		}
		return nil, fmt.Errorf("cannot reach %s: %w", u.Host, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("reading from %s: %w", u.Host, err)
	}
	p := &page{body: b, url: res.Request.URL, header: res.Header, code: res.StatusCode}
	if res.StatusCode >= 400 {
		if res.Header.Get("Cf-Mitigated") != "" || (strings.Contains(strings.ToLower(res.Header.Get("Server")), "cloudflare") && (res.StatusCode == 403 || res.StatusCode == 503)) {
			return p, fmt.Errorf("%s shows a Cloudflare browser check, which qelzar cannot pass", u.Host)
		}
		return p, fmt.Errorf("%s answered %s", u.Host, res.Status)
	}
	return p, nil
}

func hostOf(u string) string {
	x, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return x.Host
}

func headers(v *vars, in pairs[list]) (http.Header, error) {
	h := http.Header{}
	for _, x := range in {
		for _, y := range x.Val {
			z, err := v.expand(string(y), nil)
			if err != nil {
				return nil, err
			}
			h.Add(x.Key, z)
		}
	}
	return h, nil
}

func (s *Site) checkErrors(p *page, blocks []errorBlock, v *vars) error {
	if len(blocks) == 0 {
		return nil
	}
	doc, err := p.html()
	if err != nil {
		return nil
	}
	for _, b := range blocks {
		x := doc.Find(string(b.Selector))
		if x.Length() == 0 {
			continue
		}
		msg := strings.Join(strings.Fields(x.First().Text()), " ")
		if b.Message.Selector != "" || b.Message.Text != nil {
			if m, err := v.field(htmlRow{doc.Selection}, b.Message); err == nil && m != "" {
				msg = m
			}
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("%s says: %s", s.Def.Name, msg)
	}
	return nil
}

func (s *Site) login(ctx context.Context) error {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	l := s.Def.Login
	if l == nil || s.loggedIn {
		return nil
	}
	v := s.vars(Query{})
	hdr, err := headers(v, l.Headers)
	if err != nil {
		return err
	}
	p, err := v.expand(string(l.Path), url.PathEscape)
	if err != nil {
		return err
	}
	u, err := s.resolve(p)
	if err != nil {
		return err
	}
	form := url.Values{}
	fill := func() error {
		for _, i := range l.Inputs {
			x, err := v.expand(string(i.Val), nil)
			if err != nil {
				return err
			}
			form.Set(i.Key, x)
		}
		return nil
	}
	var pg *page
	switch l.Method {
	case "cookie":
	case "post", "":
		if err := fill(); err != nil {
			return err
		}
		if pg, err = s.fetch(ctx, "POST", u, form, hdr); err != nil {
			return err
		}
	case "get", "oneurl":
		if err := fill(); err != nil {
			return err
		}
		q := u.Query()
		for k := range form {
			q.Set(k, form.Get(k))
		}
		u.RawQuery = q.Encode()
		if pg, err = s.fetch(ctx, "GET", u, nil, hdr); err != nil {
			return err
		}
	case "form":
		first, err := s.fetch(ctx, "GET", u, nil, hdr)
		if err != nil {
			return err
		}
		doc, err := first.html()
		if err != nil {
			return err
		}
		sel := string(l.Form)
		if sel == "" {
			sel = "form"
		}
		f := doc.Find(sel).First()
		if f.Length() == 0 {
			return fmt.Errorf("the login form of %s was not found", s.Def.Name)
		}
		f.Find("input").Each(func(_ int, i *goquery.Selection) {
			if n := i.AttrOr("name", ""); n != "" {
				if t := i.AttrOr("type", ""); (t != "checkbox" && t != "radio") || i.Is("[checked]") {
					form.Set(n, i.AttrOr("value", ""))
				}
			}
		})
		if err := fill(); err != nil {
			return err
		}
		for _, h := range l.Hidden {
			x, err := v.field(htmlRow{doc.Selection}, h.Val)
			if err != nil {
				return err
			}
			form.Set(h.Key, x)
		}
		to := f.AttrOr("action", "")
		if l.Submit != "" {
			to = string(l.Submit)
		}
		action, err := first.url.Parse(to)
		if err != nil {
			return err
		}
		if l.Submit != "" {
			if action, err = s.resolve(to); err != nil {
				return err
			}
		}
		if pg, err = s.fetch(ctx, "POST", action, form, hdr); err != nil {
			return err
		}
	default:
		return fmt.Errorf("logging in with %q is not supported", l.Method)
	}
	if pg != nil {
		if err := s.checkErrors(pg, l.Error, v); err != nil {
			return err
		}
	}
	if l.Test.Path != "" {
		tp, err := v.expand(string(l.Test.Path), nil)
		if err != nil {
			return err
		}
		tu, err := s.resolve(tp)
		if err != nil {
			return err
		}
		pg, err := s.fetch(ctx, "GET", tu, nil, hdr)
		if err != nil {
			return err
		}
		if l.Test.Selector != "" {
			doc, err := pg.html()
			if err != nil {
				return err
			}
			if doc.Find(string(l.Test.Selector)).Length() == 0 {
				hint := "check the username and password"
				if l.Method == "cookie" {
					hint = "copy a fresh cookie from your browser"
				} else if l.Captcha != nil {
					hint = "the site asks for a captcha, which qelzar cannot solve"
				}
				return fmt.Errorf("logging in to %s failed: %s", s.Def.Name, hint)
			}
		}
	}
	s.loggedIn = true
	return nil
}

// Search asks the site for matching torrents.
func (s *Site) Search(ctx context.Context, q Query) ([]Result, error) {
	if err := s.login(ctx); err != nil {
		return nil, err
	}
	v := s.vars(q)
	var err error
	if v.Keywords, err = v.filter(q.Keywords, s.Def.Search.KeywordsFilters); err != nil {
		return nil, err
	}
	out, seen := []Result{}, map[string]bool{}
	var errs []error
	for _, p := range s.Def.Search.Paths {
		if !pathApplies(p, v.Categories) {
			continue
		}
		rs, err := s.searchPath(ctx, v, p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, r := range rs {
			key := r.InfoHash + r.Magnet + r.Download
			if !seen[key] {
				seen[key] = true
				out = append(out, r)
			}
		}
	}
	if len(out) == 0 && len(errs) > 0 {
		s.loginMu.Lock()
		s.loggedIn = false // the login may have expired
		s.loginMu.Unlock()
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func pathApplies(p searchPath, cats []string) bool {
	if len(p.Categories) == 0 || len(cats) == 0 {
		return true
	}
	not := p.Categories[0] == "!"
	for _, c := range p.Categories {
		for _, x := range cats {
			if string(c) == x {
				return !not
			}
		}
	}
	return not
}

func (s *Site) searchPath(ctx context.Context, v *vars, p searchPath) ([]Result, error) {
	ref, err := v.expand(string(p.Path), func(x string) string { return strings.ReplaceAll(url.QueryEscape(x), "+", "%20") })
	if err != nil {
		return nil, err
	}
	u, err := s.resolve(ref)
	if err != nil {
		return nil, err
	}
	var parts []string
	in := p.Inputs
	if p.InheritInputs == nil || *p.InheritInputs {
		in = append(append(pairs[text]{}, s.Def.Search.Inputs...), p.Inputs...)
	}
	for _, i := range in {
		if i.Key == "$raw" {
			x, err := v.expand(string(i.Val), url.QueryEscape)
			if err != nil {
				return nil, err
			}
			if x = strings.Trim(x, "&"); x != "" {
				parts = append(parts, x)
			}
			continue
		}
		x, err := v.expand(string(i.Val), nil)
		if err != nil {
			return nil, err
		}
		parts = append(parts, url.QueryEscape(i.Key)+"="+url.QueryEscape(x))
	}
	hdr, err := headers(v, s.Def.Search.Headers)
	if err != nil {
		return nil, err
	}
	var pg *page
	if strings.EqualFold(string(p.Method), "post") {
		form, perr := url.ParseQuery(strings.Join(parts, "&"))
		if perr != nil {
			return nil, perr
		}
		pg, err = s.fetch(ctx, "POST", u, form, hdr)
	} else {
		if len(parts) > 0 {
			u.RawQuery = strings.Trim(u.RawQuery+"&"+strings.Join(parts, "&"), "&")
		}
		pg, err = s.fetch(ctx, "GET", u, nil, hdr)
	}
	if err != nil {
		return nil, err
	}
	if p.Response.Type == "json" {
		if m := string(p.Response.NoResultsMessage); m != "" && strings.Contains(string(pg.body), m) {
			return nil, nil
		}
		return s.jsonRows(v, pg)
	}
	pg.xml = p.Response.Type == "xml"
	if err := s.checkErrors(pg, s.Def.Search.Error, v); err != nil {
		return nil, err
	}
	return s.htmlRows(v, pg)
}

func (s *Site) htmlRows(v *vars, pg *page) ([]Result, error) {
	doc, err := pg.html()
	if err != nil {
		return nil, err
	}
	css, err := v.expand(string(s.Def.Search.Rows.Selector), nil)
	if err != nil {
		return nil, err
	}
	if s.Def.Search.Rows.Remove != "" {
		doc.Find(string(s.Def.Search.Rows.Remove)).Remove()
	}
	sel := doc.Find(css)
	var rows []row
	step := s.Def.Search.Rows.After + 1
	for i := 0; i < sel.Length(); i += step {
		x := sel.Eq(i)
		if step > 1 { // details are spread over the rows that follow
			x = x.Clone()
			for j := 1; j < step; j++ {
				x.AppendSelection(sel.Eq(i + j).Children().Clone())
			}
		}
		rows = append(rows, htmlRow{x})
	}
	return s.results(v, rows, pg.url)
}

func (s *Site) jsonRows(v *vars, pg *page) ([]Result, error) {
	dec := json.NewDecoder(bytes.NewReader(pg.body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("%s sent something that is not JSON", s.Def.Name)
	}
	rs := s.Def.Search.Rows
	if rs.Count != nil {
		if n := str(lookup(root, string(rs.Count.Selector))); n == "0" || n == "" {
			return nil, nil
		}
	}
	p, err := v.expand(string(rs.Selector), nil)
	if err != nil {
		return nil, err
	}
	found := lookup(root, p)
	l, ok := found.([]any)
	if m, isMap := found.(map[string]any); isMap {
		l, ok = []any{m}, true
	}
	if !ok {
		return nil, nil
	}
	var rows []row
	for _, x := range l {
		if rs.Attribute == "" {
			rows = append(rows, jsonRow{x, root})
			continue
		}
		sub := lookup(x, string(rs.Attribute))
		if many, ok := sub.([]any); ok {
			for _, y := range many {
				rows = append(rows, jsonRow{y, x})
			}
		} else if sub != nil {
			rows = append(rows, jsonRow{sub, x})
		}
	}
	return s.results(v, rows, pg.url)
}

func (s *Site) results(v *vars, rows []row, at *url.URL) ([]Result, error) {
	out := []Result{}
	var firstErr error
next:
	for _, r := range rows {
		f := map[string]string{}
		v.Result = f
		for _, fd := range s.Def.Search.Fields {
			name, mod, _ := strings.Cut(fd.Key, "|")
			x, err := v.field(r, fd.Val)
			if err != nil {
				if fd.Val.Optional || mod == "optional" || !essential[name] {
					if _, ok := f[name]; !ok {
						f[name] = ""
					}
					continue
				}
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: field %q: %w", s.Def.Name, name, err)
				}
				continue next
			}
			if mod == "append" {
				x = f[name] + x
			}
			f[name] = x
		}
		abs := func(ref string) string {
			if ref == "" || strings.HasPrefix(ref, "magnet:") {
				return ref
			}
			u, err := at.Parse(ref)
			if err != nil {
				return ""
			}
			return u.String()
		}
		res := Result{Site: string(s.Def.Name), Title: f["title"], Details: abs(f["details"]), Magnet: f["magnet"], Download: abs(f["download"]),
			InfoHash: strings.ToLower(f["infohash"]), Size: ParseSize(f["size"]), Seeders: count(f["seeders"]), Leechers: count(f["leechers"]), Date: f["date"], Kind: s.Def.kind(f["category"])}
		if strings.HasPrefix(res.Download, "magnet:") {
			res.Magnet, res.Download = res.Download, ""
		}
		if res.InfoHash == "" {
			res.InfoHash = MagnetHash(res.Magnet)
		}
		if res.Title == "" || (res.Magnet == "" && res.Download == "" && res.InfoHash == "") {
			continue
		}
		out = append(out, res)
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

var essential = map[string]bool{"title": true, "download": true, "magnet": true, "infohash": true}

var reHash = regexp.MustCompile(`(?i)xt=urn:btih:([a-z2-7]{32}\b|[0-9a-f]{40})`)

// MagnetHash returns the info hash in a magnet link, or "".
func MagnetHash(m string) string {
	if x := reHash.FindStringSubmatch(m); x != nil && len(x[1]) == 40 {
		return strings.ToLower(x[1])
	}
	return ""
}

func count(s string) int {
	s = strings.NewReplacer(",", "", ".", "", " ", "").Replace(s)
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

var reSize = regexp.MustCompile(`(?i)([\d.,]+)\s*([kmgt]?)(i?)b?`)

// ParseSize reads sizes such as "1.4 GB", "700 MiB" or a plain byte count.
func ParseSize(s string) int64 {
	m := reSize.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	n := m[1]
	if strings.Contains(n, ",") && !strings.Contains(n, ".") && len(n)-strings.LastIndex(n, ",") != 4 {
		n = strings.Replace(n, ",", ".", 1) // decimal comma
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(n, ",", ""), 64)
	if err != nil {
		return 0
	}
	for i := 0; i <= strings.Index("kmgt", strings.ToLower(m[2])) && m[2] != ""; i++ {
		f *= 1024
	}
	return int64(f)
}

// Fetch returns a magnet link or the contents of a .torrent file for a result.
func (s *Site) Fetch(ctx context.Context, r Result) (magnet string, torrent []byte, err error) {
	if r.Magnet != "" {
		return r.Magnet, nil, nil
	}
	if r.Download == "" {
		return "magnet:?xt=urn:btih:" + r.InfoHash + "&dn=" + url.QueryEscape(r.Title), nil, nil
	}
	if err := s.login(ctx); err != nil {
		return "", nil, err
	}
	v := s.vars(Query{})
	hdr, err := headers(v, s.Def.Search.Headers)
	if err != nil {
		return "", nil, err
	}
	link, err := url.Parse(r.Download)
	if err != nil {
		return "", nil, err
	}
	sels := s.Def.Download.Selectors
	if s.Def.Download.Selector != "" {
		sels = append(sels, selector{Selector: s.Def.Download.Selector, Attribute: s.Def.Download.Attribute, Filters: s.Def.Download.Filters})
	}
	pg, err := s.fetch(ctx, "GET", link, nil, hdr)
	if err != nil {
		return "", nil, err
	}
	if loc := pg.header.Get("Location"); strings.HasPrefix(loc, "magnet:") {
		return loc, nil, nil
	}
	if isTorrent(pg.body) {
		return "", pg.body, nil
	}
	doc, err := pg.html()
	if err != nil {
		return "", nil, err
	}
	root := htmlRow{doc.Selection}
	if ih := s.Def.Download.InfoHash; ih != nil {
		if h, err := v.field(root, ih.Hash); err == nil && len(h) == 40 {
			return "magnet:?xt=urn:btih:" + h + "&dn=" + url.QueryEscape(r.Title), nil, nil
		}
	}
	for _, sel := range sels {
		ref, err := v.field(root, sel)
		if err != nil || ref == "" {
			continue
		}
		if strings.HasPrefix(ref, "magnet:") {
			return ref, nil, nil
		}
		u, err := pg.url.Parse(ref)
		if err != nil {
			continue
		}
		f, err := s.fetch(ctx, "GET", u, nil, hdr)
		if err != nil {
			continue
		}
		if loc := f.header.Get("Location"); strings.HasPrefix(loc, "magnet:") {
			return loc, nil, nil
		}
		if isTorrent(f.body) {
			return "", f.body, nil
		}
	}
	return "", nil, fmt.Errorf("%s did not provide a torrent for %q", s.Def.Name, r.Title)
}

// isTorrent recognises a bencoded dictionary.
func isTorrent(b []byte) bool {
	return len(b) > 20 && b[0] == 'd' && b[1] >= '0' && b[1] <= '9' && bytes.Contains(b, []byte("4:info"))
}
