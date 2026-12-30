package sites

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const htmlSite = `
id: demo
name: Demo
links: [%s]
caps:
  categorymappings:
    - {id: 1, cat: Movies/HD}
    - {id: 2, cat: TV/HD}
    - {id: 3, cat: Audio}
settings:
  - {name: username, type: text}
  - {name: password, type: password}
  - {name: freeleech, type: checkbox, default: false}
login:
  path: login
  method: form
  form: form#login
  inputs: {user: "{{ .Config.username }}", pass: "{{ .Config.password }}"}
  error:
    - selector: div.error
  test: {path: account, selector: a.logout}
search:
  paths:
    - path: browse
  keywordsfilters:
    - {name: re_replace, args: ["(?<=S\\d\\d)(?=E)", " "]}
  inputs:
    q: "{{ .Keywords }}"
    $raw: "{{ range .Categories }}c{{.}}=1&{{end}}"
    free: "{{ if .Config.freeleech }}1{{ else }}0{{ end }}"
  rows: {selector: "table.t tr:has(a.name)"}
  fields:
    category: {selector: "td a", attribute: href, filters: [{name: querystring, args: cat}]}
    title: {selector: a.name, remove: span}
    details: {selector: a.name, attribute: href}
    download: {selector: a.dl, attribute: href}
    size: {selector: "td:nth-child(3)"}
    seeders: {selector: td.s, default: 0}
    leechers: {selector: td.missing, optional: true}
download:
  selectors:
    - {selector: "a[href^=\"magnet:\"]", attribute: href}
`

const hash = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"

func htmlServer(t *testing.T, gotQuery *string) *httptest.Server {
	mux := http.NewServeMux()
	in := func(r *http.Request) bool { c, err := r.Cookie("sid"); return err == nil && c.Value == "ok" }
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			if r.FormValue("user") == "me" && r.FormValue("pass") == "pw&1" && r.FormValue("csrf") == "tok" {
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
				return
			}
			fmt.Fprint(w, `<div class="error">Wrong   password</div>`)
			return
		}
		fmt.Fprint(w, `<form id="login" action="/login"><input name="csrf" value="tok"><input name="user"><input name="pass"></form>`)
	})
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		if in(r) {
			fmt.Fprint(w, `<a class="logout">x</a>`)
		}
	})
	mux.HandleFunc("/browse", func(w http.ResponseWriter, r *http.Request) {
		if !in(r) {
			w.WriteHeader(403)
			return
		}
		*gotQuery = r.URL.RawQuery
		fmt.Fprint(w, `<table class="t"><tr><th>head</th></tr>
<tr><td><a href="/b?cat=2">TV</a></td><td><a class="name" href="/d/1">Show S01E02 <span>NEW</span> 1080p</a><a class="dl" href="/d/1">d</a></td><td>1.5 GB</td><td class="s">1,234</td></tr>
<tr><td><a href="/b?cat=3">Audio</a></td><td><a class="name" href="/d/2">Song</a><a class="dl" href="/d/2">d</a></td><td>5 MB</td></tr></table>`)
	})
	mux.HandleFunc("/d/1", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<a href="magnet:?xt=urn:btih:%s&amp;dn=x">m</a>`, hash)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func TestHTMLSite(t *testing.T) {
	var query string
	srv := htmlServer(t, &query)
	def, err := Parse([]byte(fmt.Sprintf(htmlSite, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	q := Query{Kind: "series", Keywords: "Show & Co S01E02"}

	bad := New(def, map[string]string{"username": "me", "password": "no"}, "")
	if _, err := bad.Search(context.Background(), q); err == nil || !strings.Contains(err.Error(), "Wrong password") {
		t.Fatalf("want the site's own login error, got %v", err)
	}

	s := New(def, map[string]string{"username": "me", "password": "pw&1", "freeleech": "true"}, "")
	rs, err := s.Search(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if query != "q=Show+%26+Co+S01+E02&c2=1&free=1" {
		t.Errorf("query = %s", query)
	}
	if len(rs) != 2 {
		t.Fatalf("results = %+v", rs)
	}
	r := rs[0]
	if r.Title != "Show S01E02 1080p" || r.Kind != "series" || r.Seeders != 1234 || r.Leechers != -1 || r.Size != 1610612736 || r.Details != srv.URL+"/d/1" {
		t.Errorf("result = %+v", r)
	}
	if rs[1].Kind != "other" || rs[1].Seeders != 0 {
		t.Errorf("result = %+v", rs[1])
	}
	m, _, err := s.Fetch(context.Background(), r)
	if err != nil || MagnetHash(m) != hash {
		t.Errorf("Fetch = %q, %v", m, err)
	}
}

func TestJSONSite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/a b" {
			t.Errorf("path = %s", r.URL.Path)
		}
		fmt.Fprintf(w, `{"data":{"n":1,"movies":[{"name":"Film","year":2010,"torrents":[{"hash":"%s","q":"1080p","bytes":123456789012},{"hash":"%s","q":"720p","bytes":5}]}]}}`, hash, strings.Repeat("a", 40))
	}))
	defer srv.Close()
	def, err := Parse([]byte(`
id: j
name: J
links: ["` + srv.URL + `"]
search:
  paths: [{path: "api/{{ .Keywords }}", response: {type: json}}]
  rows: {selector: data.movies, attribute: torrents, multiple: true, count: {selector: data.n}}
  fields:
    _q: {selector: q, case: {1080p: FHD, "*": HD}}
    title: {selector: ..name}
    title|append: {text: " {{ .Result._q }}"}
    infohash: {selector: hash}
    size: {selector: bytes}
`))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := New(def, nil, "").Search(context.Background(), Query{Keywords: "a b"})
	if err != nil || len(rs) != 2 {
		t.Fatalf("%+v, %v", rs, err)
	}
	if rs[0].Title != "Film FHD" || rs[0].Size != 123456789012 || rs[0].InfoHash != hash || rs[1].Title != "Film HD" {
		t.Errorf("results = %+v", rs)
	}
}

func TestXMLSite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("q") != "a-b" || q.Get("c") != "7" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		fmt.Fprintf(w, `<?xml version="1.0"?><rss xmlns:torznab="http://torznab.com/"><channel><title>Feed</title><link>http://x.test/</link>
			<item><title><![CDATA[Фильм / Film 2010]]></title><link>http://x.test/1</link><enclosure url="http://x.test/1.torrent" length="2048"/><torznab:attr name="seeders" value="9"/></item></channel></rss>`)
	}))
	defer srv.Close()
	def, err := Parse([]byte(`
id: x
name: X
links: ["` + srv.URL + `"]
settings: [{name: cat-id, type: text, default: 7}]
search:
  paths: [{path: rss, response: {type: xml}}]
  inputs: {q: '{{ re_replace .Keywords "\s+" "-" }}', c: "{{ .Config.cat-id }}"}
  rows: {selector: rss > channel > item}
  fields:
    title: {selector: title, filters: [{name: re_replace, args: ['^[\p{IsCyrillic}\W]+/ ', ""]}]}
    details: {selector: link}
    download: {selector: enclosure, attribute: url}
    size: {selector: enclosure, attribute: length}
    seeders: {selector: 'attr[name="seeders"]', attribute: value}
`))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := New(def, nil, "").Search(context.Background(), Query{Keywords: "a  b"})
	if err != nil || len(rs) != 1 {
		t.Fatalf("%+v, %v", rs, err)
	}
	if r := rs[0]; r.Title != "Film 2010" || r.Details != "http://x.test/1" || r.Download != "http://x.test/1.torrent" || r.Size != 2048 || r.Seeders != 9 {
		t.Errorf("result = %+v", r)
	}
}

func TestParseRejects(t *testing.T) {
	for src, want := range map[string]string{
		"hello": "not a valid",
		"id: a\nname: A\nlinks: [http://x.test]\nsearch: {path: p, rows: {selector: tr}, fields: {title: {selector: a}}}":                               "one of download",
		"id: a\nname: A\nlinks: ['file:///etc/passwd']\nsearch: {path: p, rows: {selector: tr}, fields: {title: {selector: a}, magnet: {selector: b}}}": "not a web address",
	} {
		if _, err := Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) error = %v, want %q", src, err, want)
		}
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"1.5 GB": 1610612736, "700 MiB": 734003200, "1,5 GB": 1610612736, "1,024 KB": 1048576, "12345": 12345, "": 0, "n/a": 0} {
		if got := ParseSize(in); got != want {
			t.Errorf("ParseSize(%q) = %d, want %d", in, got, want)
		}
	}
}
