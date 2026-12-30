package downloads

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/sites"
	"github.com/vasha-dev/qelzar/internal/store"
)

func TestJudge(t *testing.T) {
	const gb = 1 << 30
	s := DefaultSettings()
	movie := want{kind: "movie", titles: []string{"Sintel"}, year: 2010}
	ep := want{kind: "series", titles: []string{"Pioneer One"}, year: 2010, season: 1, episode: 2}
	pack := want{kind: "series", titles: []string{"Pioneer One"}, season: 1, episodes: 6}
	for _, c := range []struct {
		title string
		size  int64
		seeds int
		w     want
		why   string
	}{
		{"Sintel.2010.1080p.BluRay.x264", 2 * gb, 10, movie, ""},
		{"Sintel 1080p", 2 * gb, -1, movie, ""},
		{"Sintel.2009.1080p", 2 * gb, 10, movie, ""},
		{"Sintel.1999.1080p", 2 * gb, 10, movie, "a different year"},
		{"Sintel.The.Sequel.2010.1080p", 2 * gb, 10, movie, "a different title"},
		{"Sintel.2010.HDCAM.x264", 2 * gb, 10, movie, "a cinema recording"},
		{"Sintel.2010.1080p.BluRay", 40 * gb, 10, movie, "too large (40.0 GB)"},
		{"Sintel.2010.1080p.BluRay", 2 * gb, 0, movie, "too few seeders"},
		{"Sintel.2010.2160p.BluRay", 2 * gb, 5, movie, "a higher resolution than wanted"},
		{"Pioneer.One.S01E02.720p", gb, 5, ep, ""},
		{"Pioneer.One.S01E03.720p", gb, 5, ep, "a different episode"},
		{"Pioneer.One.S01.720p", gb, 5, ep, "a different episode"},
		{"Pioneer.One.S01.720p", 20 * gb, 5, pack, ""},
		{"Pioneer.One.S02.720p", 20 * gb, 5, pack, "a different season"},
		{"Pioneer.One.S01E02.720p", gb, 5, pack, "a single episode"},
	} {
		if _, _, why := judge(sites.Result{Title: c.title, Size: c.size, Seeders: c.seeds}, c.w, s); why != c.why {
			t.Errorf("judge(%q) = %q, want %q", c.title, why, c.why)
		}
	}
	score := func(title string, seeds int) float64 {
		v, _, _ := judge(sites.Result{Title: title, Size: gb, Seeders: seeds}, movie, s)
		return v
	}
	if !(score("Sintel 2010 1080p BluRay", 5) > score("Sintel 2010 720p BluRay", 5) && score("Sintel 2010 720p BluRay", 5) > score("Sintel 2010", 5)) {
		t.Error("the wanted resolution must win")
	}
	if !(score("Sintel 2010 1080p BluRay", 50) > score("Sintel 2010 1080p BluRay", 1)) {
		t.Error("more seeders must win")
	}
}

// fakeWeb answers metadata lookups without the internet.
type fakeWeb map[string]string

func (f fakeWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	for k, v := range f {
		if strings.Contains(r.URL.String(), k) {
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader(v)), Request: r}, nil
		}
	}
	return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

func torrentOf(t *testing.T, base, path string) []byte {
	t.Helper()
	info := metainfo.Info{PieceLength: 64 << 10}
	if err := info.BuildFromFilePath(path); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	url := base + "/seed/"
	mi := metainfo.MetaInfo{InfoBytes: ib, UrlList: metainfo.UrlList{url}}
	var b bytes.Buffer
	if err := mi.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The whole way from a request to files in the library. The best looking
// result is a dud without video, so the next one has to be used instead.
func TestRequestToLibrary(t *testing.T) {
	for _, p := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is not installed")
		}
	}
	tmp := t.TempDir()
	seed := filepath.Join(tmp, "seed")
	video := func(rel string) {
		p := filepath.Join(seed, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=1280x720:d=2", "-pix_fmt", "yuv420p", p).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	video("Film.2010.720p/film.mkv")
	video("Film.2010.720p/sample.mkv")
	os.WriteFile(filepath.Join(seed, "Film.2010.720p/film.en.srt"), []byte("1\n00:00:00,000 --> 00:00:01,000\nHi\n"), 0o644)
	os.MkdirAll(filepath.Join(seed, "Film.2010.1080p"), 0o755)
	os.WriteFile(filepath.Join(seed, "Film.2010.1080p/setup.exe"), make([]byte, 100_000), 0o644)
	video("Show.S01/Show.S01E01.mkv")
	video("Show.S01/Show.S01E02.mkv")

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.Handle("/seed/", http.StripPrefix("/seed/", http.FileServer(http.Dir(seed))))
	mux.HandleFunc("/t/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Write(torrentOf(t, srv.URL, filepath.Join(seed, r.PathValue("name"))))
	})
	mux.HandleFunc("/find", func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query().Get("q"); q {
		case "Film 2010":
			fmt.Fprint(w, `{"r":[{"n":"Film.2010.1080p.BluRay","f":"Film.2010.1080p"},{"n":"Film.2010.720p","f":"Film.2010.720p"}]}`)
		case "Show S01":
			fmt.Fprint(w, `{"r":[{"n":"Show.S01.720p","f":"Show.S01"}]}`)
		default:
			fmt.Fprint(w, `{"r":[]}`)
		}
	})

	st, err := store.Open(filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, l := range []*store.Library{{ID: "m", Name: "Films", Type: "movies"}, {ID: "s", Name: "Series", Type: "tvshows"}} {
		l.Paths = []string{filepath.Join(tmp, l.Name)}
		os.MkdirAll(l.Paths[0], 0o755)
		st.PutLibrary(l)
	}
	meta := &library.Metadata{Key: func() string { return "" }, Client: &http.Client{Transport: fakeWeb{
		"wikipedia.org":      `{"query":{"pages":[{"pageid":7,"title":"Film (film)","description":"2010 film by Someone"}]}}`,
		"tvmaze.com/shows/9": `{"id":9,"name":"Show","premiered":"2010-01-01","status":"Ended","_embedded":{"episodes":[{"season":1,"number":1,"airdate":"2010-01-01"},{"season":1,"number":2,"airdate":"2010-01-08"}]}}`,
	}}}
	lib := &library.Library{Store: st, Meta: meta, FFmpeg: "ffmpeg", FFprobe: "ffprobe", CacheDir: filepath.Join(tmp, "cache")}
	m := &Manager{Store: st, Lib: lib, Dir: filepath.Join(tmp, "torrents")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	set := DefaultSettings()
	set.Port = 47113
	st.PutDoc("settings", "downloads", set)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	go lib.Run(ctx, time.Hour)

	if _, err := m.SaveSite(`
id: local
name: Local
links: [`+srv.URL+`]
search:
  paths: [{path: find, response: {type: json}}]
  inputs: {q: "{{ .Keywords }}"}
  rows: {selector: r}
  fields: {title: {selector: n}, _f: {selector: f}, download: {text: "/t/{{ .Result._f }}"}, seeders: {text: 5}}
`, "", nil, true); err != nil {
		t.Fatal(err)
	}
	u := &store.User{ID: "u", Name: "me"}
	if _, err := m.Add(ctx, u, "movie", "Wikipedia", "7", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(ctx, u, "movie", "Wikipedia", "7", nil); err != ErrExists {
		t.Errorf("second request: %v", err)
	}
	if _, err := m.Add(ctx, u, "series", "TvMaze", "9", nil); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(90 * time.Second)
	for {
		left := 0
		for _, r := range m.Requests() {
			if r.Status != Available || !r.Finished {
				left++
			}
		}
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("requests: %+v\ndownloads: %+v", m.Requests(), m.Downloads())
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, f := range []string{
		"Films/Film (2010)/Film (2010) - 720p.mkv",
		"Films/Film (2010)/Film (2010) - 720p.eng.srt",
		"Series/Show (2010) [tvmazeid-9]/Season 01/Show - S01E01 - 720p.mkv",
		"Series/Show (2010) [tvmazeid-9]/Season 01/Show - S01E02 - 720p.mkv",
	} {
		if _, err := os.Stat(filepath.Join(tmp, f)); err != nil {
			t.Error(err)
		}
	}
	if err := lib.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, it := range st.Items(nil) {
		n[it.Type]++
	}
	if n["Movie"] != 1 || n["Series"] != 1 || n["Season"] != 1 || n["Episode"] != 2 {
		t.Errorf("library = %v", n)
	}
}

// After a restart, what is already there gets checked again. That must not look
// like a download that starts over, nor count as speed.
func TestCheckingAfterRestart(t *testing.T) {
	const size, had = 16 << 20, 12 << 20
	tmp := t.TempDir()
	seed, dir := filepath.Join(tmp, "Film"), filepath.Join(tmp, "torrents")
	data := bytes.Repeat([]byte("a film, in bytes"), size/16)
	os.MkdirAll(seed, 0o755)
	os.WriteFile(filepath.Join(seed, "film.mkv"), data, 0o644)
	file := torrentOf(t, "http://127.0.0.1:1", seed)
	mi, err := metainfo.Load(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	hash := mi.HashInfoBytes().HexString()

	set := DefaultSettings()
	set.Port = 47114
	e, err := newEngine(dir, set)
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	os.WriteFile(e.metaFile(hash), file, 0o644)
	part := filepath.Join(dir, hash, "Film", "film.mkv.part")
	os.MkdirAll(filepath.Dir(part), 0o755)
	os.WriteFile(part, data[:had], 0o644)

	m := &Manager{engine: e, settings: set}
	d := &Download{Hash: hash, State: Active, Size: size, Done: had, Moved: time.Now()}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		m.follow(d)
		if d.Done < had || d.Speed > 0 {
			t.Fatalf("while checking: %d of %d bytes, %d bytes/s", d.Done, had, d.Speed)
		}
		if p, ok := e.progress(hash); ok && p.HasInfo && !p.Checking {
			if p.Done != had {
				t.Errorf("found %d bytes, want %d", p.Done, had)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatal("the check does not end")
		}
	}
}
