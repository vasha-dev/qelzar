package jellyfin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/store"
)

type rig struct {
	t   *testing.T
	s   *Server
	url string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	lib := &library.Library{Store: st, FFmpeg: "ffmpeg", FFprobe: "ffprobe", CacheDir: t.TempDir(), Meta: &library.Metadata{Key: func() string { return "" }}}
	s := &Server{Store: st, Lib: lib, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CacheDir: lib.CacheDir}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler(http.NotFoundHandler()))
	t.Cleanup(srv.Close)
	return &rig{t, s, srv.URL}
}

func (r *rig) call(method, path, body string, hdr ...string) (int, []byte) {
	r.t.Helper()
	rq, err := http.NewRequest(method, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		rq.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(rq)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (r *rig) login(name, pw string) (token, id string) {
	r.t.Helper()
	code, b := r.call("POST", "/Users/AuthenticateByName", fmt.Sprintf(`{"Username":%q,"Pw":%q}`, name, pw),
		"Authorization", `MediaBrowser Client="test", Device="d", DeviceId="`+name+`", Version="1"`)
	var v struct {
		AccessToken string
		User        struct{ Id string }
	}
	if code != 200 || json.Unmarshal(b, &v) != nil {
		r.t.Fatalf("login: %d %s", code, b)
	}
	return v.AccessToken, v.User.Id
}

func (r *rig) users() (admin, user, adminID, userID string) {
	r.t.Helper()
	if err := r.s.CreateFirstUser("boss", "secret"); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.s.CreateUser("kid", "pw", false); err != nil {
		r.t.Fatal(err)
	}
	r.s.Store.SetSetting("setup_done", "1")
	admin, adminID = r.login("BOSS", "secret")
	user, userID = r.login("kid", "pw")
	return
}

func TestAccess(t *testing.T) {
	r := newRig(t)
	admin, user, adminID, userID := r.users()
	for _, c := range []struct {
		method, path       string
		anon, kid, manager int
	}{
		{"GET", "/System/Info/Public", 200, 200, 200},
		{"GET", "/Items", 401, 200, 200},
		{"GET", "/Users", 401, 200, 200},
		{"GET", "/Library/VirtualFolders", 401, 401, 200},
		{"GET", "/Environment/DirectoryContents?path=/&includeDirectories=true", 401, 401, 200},
		{"POST", "/Startup/User", 401, 401, 400},
		{"POST", "/Library/Refresh", 401, 403, 204},
		{"POST", "/Users/New", 401, 403, 400},
		{"DELETE", "/Users/" + adminID, 401, 403, 403}, // the last administrator stays
		{"GET", "/Auth/Keys", 401, 403, 200},
		{"GET", "/Users/" + adminID, 401, 403, 200},
		{"GET", "/Items?userId=" + userID, 401, 200, 200},
		{"GET", "/Items?userId=" + adminID, 401, 403, 200},
		{"POST", "/Users/" + userID + "/Policy", 401, 403, 204},
	} {
		for who, want := range map[string]int{"": c.anon, user: c.kid, admin: c.manager} {
			body := "{}"
			if got, b := r.call(c.method, c.path, body, "X-Emby-Token", who); got != want {
				t.Errorf("%s %s = %d, want %d: %s", c.method, c.path, got, want, b)
			}
		}
	}
	if code, _ := r.call("POST", "/Users/AuthenticateByName", `{"Username":"boss","Pw":"wrong"}`); code != 401 {
		t.Errorf("wrong password = %d", code)
	}
}

// Clients differ in how they write addresses and present their token.
func TestClientStyles(t *testing.T) {
	r := newRig(t)
	token, _, id, _ := r.users()
	for name, c := range map[string][]string{
		"authorization": {"/Items/Counts", "Authorization", `MediaBrowser Client="Some App", Device="My%20TV", DeviceId="x=y", Version="1", Token="` + token + `"`},
		"old header":    {"/Items/Counts", "X-Emby-Authorization", `MediaBrowser Token="` + token + `"`},
		"token header":  {"/Items/Counts", "X-MediaBrowser-Token", token},
		"api_key":       {"/Items/Counts?api_key=" + token},
		"ApiKey":        {"/Items/Counts?ApiKey=" + token},
		"case":          {"/items/COUNTS?APIKEY=" + token},
		"emby prefix":   {"/emby/Items/Counts?api_key=" + token},
		"old route":     {"/Users/" + id + "/Items?Recursive=true&api_key=" + token},
		"dashed id":     {fmt.Sprintf("/Users/%s-%s-%s-%s-%s?api_key=%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:], token)},
	} {
		if code, b := r.call("GET", c[0], "", c[1:]...); code != 200 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
}

func item(container, video, audio string, bitrate int) *store.Item {
	return &store.Item{ID: "0123456789abcdef0123456789abcdef", Type: "Movie", Name: "Film", Path: "/x/film." + container, Container: container, Ticks: 6e10, Bitrate: bitrate,
		Streams: []store.Stream{{Index: 0, Type: "Video", Codec: video, AVC: video == "h264", Width: 1920, Height: 1080, BitDepth: 8, Level: 40, Profile: "High", BitRate: bitrate - 200_000},
			{Index: 1, Type: "Audio", Codec: audio, Channels: 6, BitRate: 200_000, Default: true}, {Index: 2, Type: "Subtitle", Codec: "hdmv_pgs_subtitle"}, {Index: 3, Type: "Subtitle", Codec: "subrip"}}}
}

func TestPlaybackDecisions(t *testing.T) {
	r := newRig(t)
	token, _, _, _ := r.users()
	// Numbers as strings, as the official web client sends them.
	const profile = `"DeviceProfile":{"DirectPlayProfiles":[{"Container":"mp4,m4v","Type":"Video","VideoCodec":"h264","AudioCodec":"aac"}],
		"TranscodingProfiles":[{"Container":"ts","Type":"Video","VideoCodec":"h264","AudioCodec":"aac","Protocol":"hls","Context":"Streaming","MaxAudioChannels":"2","MinSegments":"1"}],
		"CodecProfiles":[{"Type":"Video","Codec":"h264","Conditions":[{"Condition":"LessThanEqual","Property":"VideoLevel","Value":"41","IsRequired":"false"}]}],
		"SubtitleProfiles":[{"Format":"vtt","Method":"External"}]}`
	for _, c := range []struct {
		name         string
		it           *store.Item
		extra        string
		direct       bool
		video, audio string
		width        string
	}{
		{"plays as it is", item("mp4", "h264", "aac", 8e6), "", true, "", "", ""},
		{"wrong container", item("mkv", "h264", "aac", 8e6), "", false, "copy", "aac", ""}, // 5.1 becomes stereo
		{"wrong audio", item("mp4", "h264", "ac3", 8e6), "", false, "copy", "aac", ""},
		{"wrong video", item("mkv", "hevc", "aac", 2e6), "", false, "h264", "aac", "1920"},
		{"slow connection", item("mp4", "h264", "aac", 8e6), `"MaxStreamingBitrate":"2000000",`, false, "h264", "aac", "1280"},
		{"no index to seek by", item("ts", "h264", "aac", 8e6), "", false, "h264", "aac", "1920"},
		{"picture subtitles", item("mp4", "h264", "aac", 8e6), `"SubtitleStreamIndex":"2",`, false, "h264", "aac", "1920"},
		{"text subtitles", item("mp4", "h264", "aac", 8e6), `"SubtitleStreamIndex":3,`, true, "", "", ""},
	} {
		r.s.Store.PutItem(c.it)
		code, b := r.call("POST", "/Items/"+c.it.ID+"/PlaybackInfo", "{"+c.extra+profile+"}", "X-Emby-Token", token)
		var v struct {
			MediaSources []struct {
				SupportsDirectPlay bool
				TranscodingUrl     string
				MediaStreams       []struct{ DeliveryMethod, DeliveryUrl string }
			}
		}
		if err := json.Unmarshal(b, &v); code != 200 || err != nil || len(v.MediaSources) != 1 {
			t.Fatalf("%s: %d %s", c.name, code, b)
		}
		m := v.MediaSources[0]
		u, _ := url.Parse(m.TranscodingUrl)
		q := u.Query()
		if m.SupportsDirectPlay != c.direct || q.Get("VideoCodec") != c.video || q.Get("AudioCodec") != c.audio || q.Get("MaxWidth") != c.width {
			t.Errorf("%s: direct=%v %s", c.name, m.SupportsDirectPlay, m.TranscodingUrl)
		}
		if s := m.MediaStreams[3]; s.DeliveryMethod != "External" || !strings.Contains(s.DeliveryUrl, "/Subtitles/3/0/Stream.vtt") {
			t.Errorf("%s: text subtitles delivered as %+v", c.name, s)
		}
	}
}

// Every segment has to hold exactly its part of the film, in whatever order a
// player jumps around, whether the video is copied or converted.
func TestSeeking(t *testing.T) {
	for _, p := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is not installed")
		}
	}
	r := newRig(t)
	token, _, _, _ := r.users()
	path := filepath.Join(t.TempDir(), "film.mkv")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:r=24:d=40", "-f", "lavfi", "-i", "sine=d=40",
		"-c:v", "libx264", "-g", "48", "-pix_fmt", "yuv420p", "-c:a", "aac", path).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	it := &store.Item{ID: store.NewID(), Type: "Movie", Name: "Film", Path: path}
	if err := r.s.Lib.Probe(context.Background(), it); err != nil {
		t.Fatal(err)
	}
	r.s.Store.PutItem(it)

	for _, codec := range []string{"copy", "h264"} {
		q := "?ApiKey=" + token + "&PlaySessionId=" + codec + "&VideoCodec=" + codec + "&AudioCodec=aac&MediaSourceId=" + it.ID
		_, b := r.call("GET", "/videos/"+it.ID+"/main.m3u8"+q, "")
		var lengths []float64
		var segs []string
		for _, l := range strings.Split(string(b), "\n") {
			if n, ok := strings.CutPrefix(l, "#EXTINF:"); ok {
				f, _ := strconv.ParseFloat(strings.Split(n, ",")[0], 64)
				lengths = append(lengths, f)
			} else if l != "" && l[0] != '#' {
				segs = append(segs, l)
			}
		}
		if len(segs) != 7 {
			t.Fatalf("%s: %d segments: %s", codec, len(segs), b)
		}
		for _, n := range []int{3, 4, 0, 6, 1, 2, 5, 3} {
			code, data := r.call("GET", "/videos/"+it.ID+"/"+segs[n], "")
			if code != 200 {
				t.Fatalf("%s: segment %d = %d %s", codec, n, code, data)
			}
			f := filepath.Join(t.TempDir(), "s.ts")
			os.WriteFile(f, data, 0o644)
			out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0", f).Output()
			if err != nil {
				t.Fatal(err)
			}
			lo, hi := math.Inf(1), math.Inf(-1)
			for _, l := range strings.Fields(string(out)) {
				if v, err := strconv.ParseFloat(strings.Trim(l, ","), 64); err == nil {
					lo, hi = min(lo, v-1.4), max(hi, v-1.4)
				}
			}
			start := 0.0
			for _, d := range lengths[:n] {
				start += d
			}
			if math.Abs(lo-start) > 0.2 || math.Abs(hi-start-lengths[n]) > 0.2 {
				t.Errorf("%s: segment %d covers %.2f to %.2f, want %.2f to %.2f", codec, n, lo, hi, start, start+lengths[n])
			}
		}
		r.call("DELETE", "/Videos/ActiveEncodings?playSessionId="+codec+"&ApiKey="+token, "")
	}
}

func TestResume(t *testing.T) {
	r := newRig(t)
	token, _, id, _ := r.users()
	it := item("mp4", "h264", "aac", 8e6) // 100 minutes
	r.s.Store.PutItem(it)
	for _, c := range []struct {
		percent int64
		played  bool
		resume  int64
	}{{2, false, 0}, {50, false, 3e10}, {95, true, 0}} {
		body := fmt.Sprintf(`{"ItemId":%q,"PositionTicks":%d}`, it.ID, it.Ticks*c.percent/100)
		if code, b := r.call("POST", "/Sessions/Playing/Stopped", body, "X-Emby-Token", token); code != 204 {
			t.Fatalf("%d %s", code, b)
		}
		if d := r.s.Store.UserData(id, it.ID); d.Played != c.played || d.Position != c.resume {
			t.Errorf("stopped at %d%%: %+v", c.percent, d)
		}
	}
}
