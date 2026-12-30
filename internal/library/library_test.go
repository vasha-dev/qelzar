package library

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vasha-dev/qelzar/internal/store"
)

type offline struct{}

func (offline) RoundTrip(*http.Request) (*http.Response, error) { return nil, http.ErrServerClosed }

func TestScan(t *testing.T) {
	for _, p := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is not installed")
		}
	}
	root := t.TempDir()
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:d=1", "-pix_fmt", "yuv420p", clip).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	data, _ := os.ReadFile(clip)
	add := func(rel string) string {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, data, 0o644)
		return p
	}
	film := add("films/Some Film (2010) [tmdbid-42]/whatever.name.mkv")
	add("films/Some Film (2010) [tmdbid-42]/sample/sample.mkv")
	os.WriteFile(filepath.Join(filepath.Dir(film), "whatever.name.en.forced.srt"), []byte("1\n00:00:00,000 --> 00:00:01,000\nHi\n"), 0o644)
	add("shows/A Show (2012)/Season 02/A.Show.S02E03E04.mkv")
	add("shows/A Show (2012)/Specials/A.Show.S00E01.mkv")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.PutLibrary(&store.Library{ID: "f", Name: "F", Type: "movies", Paths: []string{filepath.Join(root, "films")}})
	st.PutLibrary(&store.Library{ID: "s", Name: "S", Type: "tvshows", Paths: []string{filepath.Join(root, "shows")}})
	l := &Library{Store: st, FFmpeg: "ffmpeg", FFprobe: "ffprobe", CacheDir: t.TempDir(),
		Meta: &Metadata{Key: func() string { return "" }, Client: &http.Client{Transport: offline{}}}}
	scan := func() map[string][]*store.Item {
		t.Helper()
		l.Scan(context.Background())
		out := map[string][]*store.Item{}
		for _, it := range st.Items(nil) {
			out[it.Type] = append(out[it.Type], it)
		}
		return out
	}

	got := scan()
	if len(got["Movie"]) != 1 || len(got["Series"]) != 1 || len(got["Season"]) != 2 || len(got["Episode"]) != 2 {
		t.Fatalf("found %v", got)
	}
	m := got["Movie"][0]
	if m.Name != "Some Film" || m.Year != 2010 || m.ProviderIDs["Tmdb"] != "42" {
		t.Errorf("film = %+v", m)
	}
	if s := m.Streams[len(m.Streams)-1]; !s.External || s.Language != "eng" || !s.Forced {
		t.Errorf("subtitles = %+v", s)
	}
	for _, e := range got["Episode"] {
		if *e.ParentIndex == 2 && (*e.Index != 3 || e.IndexEnd == nil || *e.IndexEnd != 4) {
			t.Errorf("episode = %+v", e)
		}
	}

	// An unplugged disk looks like a missing or an empty folder.
	films, away := filepath.Join(root, "films"), filepath.Join(root, "away")
	os.Rename(films, away)
	if n := len(scan()["Movie"]); n != 1 {
		t.Errorf("%d films left while the disk is missing", n)
	}
	os.Mkdir(films, 0o755)
	if n := len(scan()["Movie"]); n != 1 {
		t.Errorf("%d films left while the folder is empty", n)
	}
	os.Remove(films)
	os.Rename(away, films)

	add("films/Other (2011).mkv")
	os.Remove(film)
	if g := scan()["Movie"]; len(g) != 1 || g[0].Name != "Other" {
		t.Errorf("after deleting a film: %+v", g)
	}
}
