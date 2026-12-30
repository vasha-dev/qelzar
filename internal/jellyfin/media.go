package jellyfin

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "image/gif"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/store"
)

// imageCache fetches remote artwork once and keeps resized copies on disk.
type imageCache struct {
	s     *Server
	dir   string
	slots chan struct{}
	locks sync.Map
}

func (ic *imageCache) init(s *Server) {
	ic.s, ic.dir, ic.slots = s, filepath.Join(s.CacheDir, "images"), make(chan struct{}, 4)
}

func (ic *imageCache) lock(k string) func() {
	m, _ := ic.locks.LoadOrStore(k, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

// source returns a local file for an image that may live on the web.
func (ic *imageCache) source(ctx context.Context, src string) (string, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return src, nil
	}
	out := filepath.Join(ic.dir, "original", store.HashID(src))
	defer ic.lock(out)()
	if exists(out) {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, "GET", src, nil)
	if err != nil {
		return "", err
	}
	rq.Header.Set("User-Agent", "qelzar/1.0 (https://github.com/vasha-dev/qelzar)")
	res, err := ic.s.Lib.Meta.Client.Do(rq)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("image: %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 30<<20))
	if err != nil {
		return "", err
	}
	return out, writeFile(out, b)
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// sized returns a copy of src that fits the box, or fills it when fill is set.
func (ic *imageCache) sized(src string, w, h int, fill bool, quality int) (string, error) {
	fi, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	out := filepath.Join(ic.dir, "resized", store.HashID(src, fi.ModTime().String(), fmt.Sprint(w, h, fill, quality)))
	defer ic.lock(out)()
	if exists(out) {
		return out, nil
	}
	ic.slots <- struct{}{}
	defer func() { <-ic.slots }()
	b, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	conf, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || conf.Width*conf.Height > 100_000_000 {
		return src, nil // send formats we cannot resize as they are
	}
	fw, fh := 1.0, 1.0
	if w > 0 {
		fw = float64(w) / float64(conf.Width)
	}
	if h > 0 {
		fh = float64(h) / float64(conf.Height)
	}
	f := min(fw, fh)
	if fill && w > 0 && h > 0 {
		f = max(fw, fh)
	}
	if f >= 1 {
		return src, nil
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return src, nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, max(int(float64(conf.Width)*f+0.5), 1), max(int(float64(conf.Height)*f+0.5), 1)))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if format == "png" {
		err = png.Encode(&buf, dst) // keeps logos transparent
	} else {
		err = jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality})
	}
	if err != nil {
		return "", err
	}
	return out, writeFile(out, buf.Bytes())
}

func (s *Server) imageRoutes() {
	add := s.router.add
	add(public, "GET", "/Items/{itemId}/Images/{imageType}", s.itemImage)
	add(public, "GET", "/Items/{itemId}/Images/{imageType}/{imageIndex}", s.itemImage)
	add(public, "GET", "/Items/{itemId}/Images/{imageType}/{imageIndex}/{tag}/{format}/{maxWidth}/{maxHeight}/{percentPlayed}/{unplayedCount}", s.itemImage)
	for p, kind := range map[string]string{"Persons": "person", "Genres": "genre", "Studios": "studio"} {
		h := func(c *Ctx) error { c.P["itemId"] = nameID(kind, c.P["name"]); return s.itemImage(c) }
		add(public, "GET", "/"+p+"/{name}/Images/{imageType}", h)
		add(public, "GET", "/"+p+"/{name}/Images/{imageType}/{imageIndex}", h)
	}
	add(user, "GET", "/Items/{itemId}/Images", func(c *Ctx) error {
		it := s.item(c.ID("itemId"))
		if it == nil {
			return errNotFound
		}
		out := []M{}
		for k, src := range it.Images {
			out = append(out, M{"ImageType": k, "ImageTag": imageTag(src), "Size": 0, "Path": src})
		}
		return c.JSON(out)
	})
	add(public, "GET", "/UserImage", func(*Ctx) error { return errNotFound })
	add(public, "GET", "/Users/{userId}/Images/{imageType}", func(*Ctx) error { return errNotFound })
	add(public, "GET", "/Branding/Splashscreen", func(*Ctx) error { return errNotFound })
}

func (s *Server) itemImage(c *Ctx) error {
	it := s.item(c.ID("itemId"))
	if it == nil {
		return errNotFound
	}
	src := ""
	for k, v := range it.Images {
		if strings.EqualFold(k, c.P["imageType"]) {
			src = v
		}
	}
	if src == "" || (c.P["imageIndex"] != "" && c.P["imageIndex"] != "0") {
		return errNotFound
	}
	path, err := s.images.source(c.R.Context(), src)
	if err != nil {
		if c.R.Context().Err() == nil {
			s.Log.Warn("cannot fetch image", "item", it.Name, "err", err)
		}
		return errNotFound
	}
	w, h := 0, 0
	for _, k := range []string{"maxWidth", "width", "fillWidth"} {
		if n := c.Int(k, 0); n > 0 && (w == 0 || n < w) {
			w = n
		}
	}
	for _, k := range []string{"maxHeight", "height", "fillHeight"} {
		if n := c.Int(k, 0); n > 0 && (h == 0 || n < h) {
			h = n
		}
	}
	if n, err := strconv.Atoi(c.P["maxWidth"]); err == nil && n > 0 {
		w = n
	}
	if n, err := strconv.Atoi(c.P["maxHeight"]); err == nil && n > 0 {
		h = n
	}
	if w > 0 || h > 0 {
		if path, err = s.images.sized(path, min(w, 4000), min(h, 4000), c.Has("fillWidth") && c.Has("fillHeight"), min(max(c.Int("quality", 90), 10), 96)); err != nil {
			return errNotFound
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return errNotFound
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	head := make([]byte, 512)
	n, _ := f.Read(head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	ct := http.DetectContentType(head[:n])
	if !strings.HasPrefix(ct, "image/") {
		return errNotFound
	}
	c.W.Header().Set("Content-Type", ct)
	if c.Has("tag") {
		c.W.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		c.W.Header().Set("Cache-Control", "public, max-age=3600")
	}
	c.W.Header().Set("ETag", `"`+store.HashID(path, fi.ModTime().String())+`"`)
	http.ServeContent(c.W, c.R, "", fi.ModTime(), f)
	return nil
}

// Subtitles

type cue struct {
	start, end float64
	text       string
}

var reVTTTime = regexp.MustCompile(`^(?:(\d+):)?(\d{2}):(\d{2})[.,](\d{3})\s+-->\s+(?:(\d+):)?(\d{2}):(\d{2})[.,](\d{3})`)

// extract converts one subtitle track to the wanted format and caches it.
func (s *Server) extract(ctx context.Context, it *store.Item, index int, format string) (string, error) {
	st := stream(it, "Subtitle", &index)
	if st == nil {
		return "", errNotFound
	}
	if !st.TextSub() {
		return "", fail(400, "Picture subtitles cannot be converted to text.")
	}
	in, sel := it.Path, fmt.Sprintf("0:%d", index)
	stamp := date(it.Modified)
	if st.External {
		in, sel = st.Path, "0:0"
		if fi, err := os.Stat(in); err == nil {
			stamp = date(fi.ModTime())
		}
	}
	out := filepath.Join(s.CacheDir, "subtitles", store.HashID(in, sel, stamp)+"."+format)
	defer s.images.lock(out)()
	if exists(out) {
		return out, nil
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", err
	}
	codec := map[string]string{"vtt": "webvtt", "srt": "srt", "ass": "ass", "ssa": "ass"}[format]
	mux := map[string]string{"vtt": "webvtt", "srt": "srt", "ass": "ass", "ssa": "ass"}[format]
	args := []string{"-v", "error", "-nostdin", "-y"}
	if st.External {
		if b, err := os.ReadFile(in); err == nil && !validUTF8(b) {
			args = append(args, "-sub_charenc", "WINDOWS-1252")
		}
	}
	tmp := out + ".tmp"
	args = append(args, "-i", "file:"+in, "-map", sel, "-c:s", codec, "-f", mux, "file:"+tmp)
	// Reading a whole film takes a while; finish even if the player gives up waiting.
	b, err := proc.CommandContext(context.WithoutCancel(ctx), s.Lib.FFmpeg, args...).CombinedOutput()
	if err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("extracting subtitles: %w: %s", err, strings.TrimSpace(string(b)))
	}
	return out, os.Rename(tmp, out)
}

func validUTF8(b []byte) bool {
	return strings.ToValidUTF8(string(b), "") == string(b) || bytes.HasPrefix(b, []byte{0xff, 0xfe})
}

func (s *Server) subtitle(c *Ctx) error {
	it := s.Store.Item(c.ID("itemId"))
	index, err := strconv.Atoi(c.P["index"])
	if it == nil || err != nil {
		return errNotFound
	}
	format := strings.ToLower(c.P["format"])
	src := map[string]string{"vtt": "vtt", "webvtt": "vtt", "srt": "srt", "subrip": "srt", "ass": "ass", "ssa": "ssa", "js": "vtt", "json": "vtt"}[format]
	if src == "" {
		return fail(400, "Unsupported subtitle format.")
	}
	path, err := s.extract(c.R.Context(), it, index, src)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	switch {
	case format == "js" || format == "json":
		ev := []M{}
		for i, q := range parseVTT(string(b)) {
			ev = append(ev, M{"Id": strconv.Itoa(i + 1), "Text": q.text, "StartPositionTicks": int64(q.start * 1e7), "EndPositionTicks": int64(q.end * 1e7)})
		}
		return c.JSON(M{"TrackEvents": ev})
	case src == "vtt":
		c.W.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		if c.Bool("addVttTimeMap", false) {
			// MPEG-TS segments start 1.4 seconds in; ffmpeg's MPEG-TS writer adds that.
			b = bytes.Replace(b, []byte("WEBVTT\n"), []byte("WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:126000,LOCAL:00:00:00.000\n"), 1)
		}
	case src == "srt":
		c.W.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
	default:
		c.W.Header().Set("Content-Type", "text/x-ssa; charset=utf-8")
	}
	_, err = c.W.Write(b)
	return err
}

func parseVTT(s string) []cue {
	var out []cue
	for _, block := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		for i, l := range lines {
			m := reVTTTime.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			t := func(k int) float64 {
				n := func(j int) float64 { x, _ := strconv.ParseFloat("0"+m[j], 64); return x }
				return n(k)*3600 + n(k+1)*60 + n(k+2) + n(k+3)/1000
			}
			out = append(out, cue{t(1), t(5), strings.Join(lines[i+1:], "\n")})
			break
		}
	}
	return out
}

func (s *Server) subtitlePlaylist(c *Ctx) error {
	it := s.Store.Item(c.ID("itemId"))
	if it == nil {
		return errNotFound
	}
	d := float64(it.Ticks) / 1e7
	return m3u8(c, fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:%d\n#EXT-X-VERSION:3\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXTINF:%.3f,\nStream.vtt?AddVttTimeMap=true\n#EXT-X-ENDLIST\n", int(d)+1, d))
}
