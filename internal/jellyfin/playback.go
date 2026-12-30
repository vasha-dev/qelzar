package jellyfin

import (
	"crypto/rand"
	"fmt"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/store"
)

type condition struct {
	Condition, Property, Value string
	IsRequired                 bool
}

type codecProfile struct {
	Type, Codec, Container, SubContainer string
	Conditions, ApplyConditions          []condition
}

type deviceProfile struct {
	MaxStreamingBitrate *int64
	DirectPlayProfiles  []struct{ Container, AudioCodec, VideoCodec, Type string }
	TranscodingProfiles []transcodingProfile
	ContainerProfiles   []struct {
		Type, Container string
		Conditions      []condition
	}
	CodecProfiles    []codecProfile
	SubtitleProfiles []struct{ Format, Method, Language string }
}

type transcodingProfile struct {
	Container, Type, VideoCodec, AudioCodec, Protocol, Context, MaxAudioChannels string
	MinSegments, SegmentLength                                                   int
	EnableSubtitlesInManifest                                                    bool
}

type playbackRequest struct {
	UserId                                                  string
	MaxStreamingBitrate, StartTimeTicks                     *int64
	AudioStreamIndex, SubtitleStreamIndex, MaxAudioChannels *int
	MediaSourceId                                           string
	DeviceProfile                                           *deviceProfile
	EnableDirectPlay, EnableDirectStream, EnableTranscoding *bool
	AllowVideoStreamCopy, AllowAudioStreamCopy              *bool
	AlwaysBurnInSubtitleWhenTranscoding                     *bool
}

// inList matches a value against a list such as "mp4,m4v" or "-dts" (all but dts).
// An empty list accepts everything.
func inList(list, v string) bool {
	if list == "" {
		return true
	}
	not := strings.HasPrefix(list, "-")
	for _, x := range strings.Split(strings.TrimPrefix(list, "-"), ",") {
		if strings.EqualFold(strings.TrimSpace(x), v) {
			return !not
		}
	}
	return not
}

func containerMatches(list, c string) bool {
	alias := map[string][]string{"mp4": {"mp4", "m4v", "mov"}, "mov": {"mov", "mp4"}, "mkv": {"mkv", "matroska"}, "ts": {"ts", "mpegts", "m2ts"}, "ogv": {"ogv", "ogg"}}
	if a := alias[c]; a != nil && !strings.HasPrefix(list, "-") {
		for _, x := range a {
			if inList(list, x) {
				return true
			}
		}
		return false
	}
	return inList(list, c)
}

// holds tests one profile condition. Unknown values pass unless required.
func (cd condition) holds(vals map[string]string) bool {
	v, ok := vals[strings.ToLower(cd.Property)]
	if !ok || v == "" {
		return !cd.IsRequired
	}
	switch cd.Condition {
	case "Equals":
		return strings.EqualFold(v, cd.Value)
	case "NotEquals":
		return !strings.EqualFold(v, cd.Value)
	case "EqualsAny":
		for _, x := range strings.Split(cd.Value, "|") {
			if strings.EqualFold(v, x) {
				return true
			}
		}
		return false
	}
	a, err1 := strconv.ParseFloat(v, 64)
	b, err2 := strconv.ParseFloat(cd.Value, 64)
	if err1 != nil || err2 != nil {
		return !cd.IsRequired
	}
	switch cd.Condition {
	case "LessThanEqual":
		return a <= b
	case "GreaterThanEqual":
		return a >= b
	}
	return true
}

func allHold(cs []condition, vals map[string]string) bool {
	for _, c := range cs {
		if !c.holds(vals) {
			return false
		}
	}
	return true
}

func streamValues(it *store.Item, st store.Stream) map[string]string {
	n := func(i int) string {
		if i == 0 {
			return ""
		}
		return strconv.Itoa(i)
	}
	_, rng := st.Range()
	v, a := 0, 0
	for _, x := range it.Streams {
		if x.Type == "Video" {
			v++
		}
		if x.Type == "Audio" {
			a++
		}
	}
	m := map[string]string{"numvideostreams": n(v), "numaudiostreams": n(a), "numstreams": n(len(it.Streams))}
	if st.Type == "Video" {
		for k, x := range map[string]string{"width": n(st.Width), "height": n(st.Height), "videolevel": n(st.Level), "videoprofile": st.Profile,
			"videobitdepth": n(st.BitDepth), "videobitrate": n(st.BitRate), "refframes": n(st.RefFrames), "videorangetype": rng, "videocodectag": st.CodecTag,
			"isanamorphic": strconv.FormatBool(st.Anamorphic), "isinterlaced": strconv.FormatBool(st.Interlaced), "isavc": strconv.FormatBool(st.AVC),
			"videoframerate": strconv.FormatFloat(st.FPS, 'f', 3, 64)} {
			m[k] = x
		}
	} else {
		for k, x := range map[string]string{"audiochannels": n(st.Channels), "audiobitrate": n(st.BitRate), "audiosamplerate": n(st.SampleRate), "audioprofile": st.Profile,
			"audiobitdepth": n(st.BitDepth), "issecondaryaudio": strconv.FormatBool(st.Index != defaultStream(it, "Audio"))} {
			m[k] = x
		}
	}
	return m
}

// codecAllowed applies the codec limits a device declares ("h264 up to level 5.1").
func (p *deviceProfile) codecAllowed(it *store.Item, st store.Stream, container string) bool {
	vals := streamValues(it, st)
	for _, cp := range p.CodecProfiles {
		if (st.Type == "Video") != (cp.Type == "Video") || !inList(cp.Codec, st.Codec) || (cp.Container != "" && !containerMatches(cp.Container, container)) {
			continue
		}
		if allHold(cp.ApplyConditions, vals) && !allHold(cp.Conditions, vals) {
			return false
		}
	}
	return true
}

func stream(it *store.Item, typ string, want *int) *store.Stream {
	for i := range it.Streams {
		if st := &it.Streams[i]; want != nil && st.Index == *want && st.Type == typ {
			return st
		}
	}
	if d := defaultStream(it, typ); typ != "Subtitle" && d >= 0 {
		for i := range it.Streams {
			if it.Streams[i].Index == d {
				return &it.Streams[i]
			}
		}
	}
	return nil
}

func enabled(b *bool) bool { return b == nil || *b }

// plan decides how a device should play an item.
func (s *Server) plan(c *Ctx, it *store.Item, rq *playbackRequest, session string) M {
	src := s.mediaSource(it)
	p := rq.DeviceProfile
	if p == nil {
		return src
	}
	video, audio, sub := stream(it, "Video", nil), stream(it, "Audio", rq.AudioStreamIndex), stream(it, "Subtitle", rq.SubtitleStreamIndex)
	limit := int64(math.MaxInt64)
	for _, l := range []*int64{rq.MaxStreamingBitrate, p.MaxStreamingBitrate} {
		if l != nil && *l > 0 {
			limit = min(limit, *l)
		}
	}
	var reasons []string
	why := func(r string) {
		if !contains(reasons, r) {
			reasons = append(reasons, r)
		}
	}

	direct := false
	best := 0
	for _, d := range p.DirectPlayProfiles {
		if d.Type != "Video" {
			continue
		}
		ok := []bool{containerMatches(d.Container, it.Container), video == nil || inList(d.VideoCodec, video.Codec), audio == nil || inList(d.AudioCodec, audio.Codec)}
		score := 1
		for _, o := range ok {
			if o {
				score++
			}
		}
		if score <= best {
			continue
		}
		best, reasons = score, nil
		for i, r := range []string{"ContainerNotSupported", "VideoCodecNotSupported", "AudioCodecNotSupported"} {
			if !ok[i] {
				why(r)
			}
		}
		direct = score == 4
	}
	if best == 0 {
		why("ContainerNotSupported")
	}
	if video != nil && !p.codecAllowed(it, *video, it.Container) {
		direct = false
		why("VideoProfileNotSupported")
	}
	if audio != nil && !p.codecAllowed(it, *audio, it.Container) {
		direct = false
		why("AudioProfileNotSupported")
	}
	for _, cp := range p.ContainerProfiles {
		if cp.Type == "Video" && containerMatches(cp.Container, it.Container) && video != nil && !allHold(cp.Conditions, streamValues(it, *video)) {
			direct = false
			why("ContainerNotSupported")
		}
	}
	if int64(it.Bitrate) > limit {
		direct = false
		why("ContainerBitrateExceedsLimit")
	}
	// Formats that players cannot show at all have to be drawn into the picture.
	method := ""
	if sub != nil {
		if method, _ = p.subtitle(*sub, it.Container, true); method == "Encode" {
			direct = false
			why("SubtitleCodecNotSupported")
		}
	}
	if !enabled(rq.EnableDirectPlay) && !enabled(rq.EnableDirectStream) {
		direct = false
		why("DirectPlayError")
	}
	src["SupportsDirectPlay"] = direct && enabled(rq.EnableDirectPlay)
	src["SupportsDirectStream"] = direct && enabled(rq.EnableDirectStream)
	if audio != nil {
		src["DefaultAudioStreamIndex"] = audio.Index
	}
	if sub != nil {
		src["DefaultSubtitleStreamIndex"] = sub.Index
	} else if rq.SubtitleStreamIndex != nil {
		src["DefaultSubtitleStreamIndex"] = -1
	}

	if !direct && enabled(rq.EnableTranscoding) {
		if tp := p.transcoding(); tp != nil && video != nil {
			s.transcodeURL(c, it, rq, p, tp, video, audio, sub, limit, reasons, session, src)
		} else {
			src["SupportsTranscoding"] = false
		}
	}
	for _, m := range src["MediaStreams"].([]M) {
		if m["Type"] != "Subtitle" {
			continue
		}
		st := stream(it, "Subtitle", ptr(m["Index"].(int)))
		how, format := p.subtitle(*st, it.Container, direct)
		if how == "" {
			continue
		}
		m["DeliveryMethod"] = how
		if how == "External" {
			m["DeliveryUrl"] = fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/0/Stream.%s?ApiKey=%s", it.ID, it.ID, st.Index, format, url.QueryEscape(c.Info.Token))
			m["IsExternalUrl"] = false
		}
	}
	return src
}

func ptr[T any](v T) *T { return &v }

func (p *deviceProfile) transcoding() *transcodingProfile {
	var found *transcodingProfile
	for i := range p.TranscodingProfiles {
		t := &p.TranscodingProfiles[i]
		if t.Type != "Video" || (t.Context != "" && t.Context != "Streaming") {
			continue
		}
		hls := strings.EqualFold(t.Protocol, "hls")
		if hls && strings.EqualFold(t.Container, "ts") {
			return t
		}
		if found == nil || (hls && !strings.EqualFold(found.Protocol, "hls")) {
			found = t
		}
	}
	return found
}

// subtitle picks how a device gets a subtitle track: inside the file, as a
// separate file, or burned into the video.
func (p *deviceProfile) subtitle(st store.Stream, container string, direct bool) (method, format string) {
	same := func(f string) bool {
		n := map[string]string{"srt": "subrip", "vtt": "webvtt", "pgs": "hdmv_pgs_subtitle", "pgssub": "hdmv_pgs_subtitle", "sub": "dvd_subtitle", "dvdsub": "dvd_subtitle", "dvbsub": "dvb_subtitle"}
		f = strings.ToLower(f)
		return f == st.Codec || n[f] == st.Codec
	}
	for _, x := range p.SubtitleProfiles {
		if x.Method == "Embed" && direct && !st.External && same(x.Format) {
			return "Embed", st.Codec
		}
	}
	if st.TextSub() {
		out := map[string]string{"vtt": "vtt", "webvtt": "vtt", "srt": "srt", "subrip": "srt", "ass": "ass", "ssa": "ssa"}
		for _, exact := range []bool{true, false} {
			for _, x := range p.SubtitleProfiles {
				f := out[strings.ToLower(x.Format)]
				if x.Method == "External" && f != "" && (same(x.Format) || (!exact && f != "ass" && f != "ssa")) {
					return "External", f
				}
			}
		}
		for _, x := range p.SubtitleProfiles {
			if x.Method == "Hls" && !direct {
				return "Hls", "vtt"
			}
		}
	}
	return "Encode", ""
}

func (s *Server) transcodeURL(c *Ctx, it *store.Item, rq *playbackRequest, p *deviceProfile, tp *transcodingProfile, video, audio, sub *store.Stream, limit int64, reasons []string, session string, src M) {
	q := url.Values{}
	q.Set("DeviceId", or(c.Info.DeviceID, c.Tok.DeviceID))
	q.Set("MediaSourceId", it.ID)
	q.Set("PlaySessionId", session)
	q.Set("ApiKey", c.Info.Token)
	q.Set("TranscodeReasons", strings.Join(reasons, ","))
	burn := ""
	if sub != nil {
		if m, _ := p.subtitle(*sub, it.Container, false); m == "Encode" || m == "Hls" || (rq.AlwaysBurnInSubtitleWhenTranscoding != nil && *rq.AlwaysBurnInSubtitleWhenTranscoding) {
			if m != "Hls" {
				burn = "Encode"
			}
			q.Set("SubtitleStreamIndex", strconv.Itoa(sub.Index))
			q.Set("SubtitleMethod", or(burn, "Hls"))
		}
	}

	audioRate := 0
	if audio != nil {
		q.Set("AudioStreamIndex", strconv.Itoa(audio.Index))
		ch := audio.Channels
		if n, err := strconv.Atoi(tp.MaxAudioChannels); err == nil && n > 0 {
			ch = min(ch, n)
		}
		if rq.MaxAudioChannels != nil && *rq.MaxAudioChannels > 0 {
			ch = min(ch, *rq.MaxAudioChannels)
		}
		if ch >= 6 {
			ch = 6 // what ffmpeg's encoders handle everywhere
		} else if ch > 2 {
			ch = 2
		}
		inTS := map[string]bool{"aac": true, "mp3": true, "ac3": true, "eac3": true}
		if enabled(rq.AllowAudioStreamCopy) && inList(tp.AudioCodec, audio.Codec) && inTS[audio.Codec] && audio.Channels <= max(ch, 1) && p.codecAllowed(it, *audio, tp.Container) {
			q.Set("AudioCodec", "copy")
			audioRate = audio.BitRate
		} else {
			codec := "aac"
			for _, a := range strings.Split(tp.AudioCodec, ",") {
				if a = strings.ToLower(strings.TrimSpace(a)); a == "aac" || a == "ac3" || a == "mp3" {
					codec = a
					break
				}
			}
			audioRate = map[bool]int{true: 384000, false: 192000}[ch > 2]
			q.Set("AudioCodec", codec)
			q.Set("AudioChannels", strconv.Itoa(max(ch, 1)))
			q.Set("AudioBitrate", strconv.Itoa(audioRate))
		}
	}

	copyable := indexed(it) && (video.Codec == "h264" || video.Codec == "hevc")
	fits := int64(video.BitRate)+int64(audioRate) <= limit
	if burn == "" && enabled(rq.AllowVideoStreamCopy) && copyable && tp.VideoCodec != "" && inList(tp.VideoCodec, video.Codec) && fits && p.codecAllowed(it, *video, tp.Container) &&
		// Browsers cannot play HEVC inside MPEG-TS; only native players list it for ts.
		(video.Codec == "h264" || strings.EqualFold(tp.Container, "ts")) {
		q.Set("VideoCodec", "copy")
	} else {
		// Allow enough for a good picture at this size, even if the source is
		// compressed more tightly than h264 can manage. The encoder aims for a
		// constant quality, so this is a ceiling and not what is normally used.
		rate := max(int64(video.BitRate)*3/2, comfortable(video.Width))
		rate = min(rate, 60_000_000, max(limit-int64(audioRate), 200_000))
		w, h := fit(video.Width, video.Height, rate)
		for _, cp := range p.CodecProfiles {
			if cp.Type == "Video" && inList(cp.Codec, "h264") {
				for _, cd := range cp.Conditions {
					if n, err := strconv.Atoi(cd.Value); err == nil && cd.Condition == "LessThanEqual" && n > 0 {
						switch cd.Property {
						case "Width":
							w, h = scale(w, h, min(w, n), h)
						case "Height":
							w, h = scale(w, h, w, min(h, n))
						}
					}
				}
			}
		}
		q.Set("VideoCodec", "h264")
		q.Set("VideoBitrate", strconv.FormatInt(rate, 10))
		q.Set("MaxWidth", strconv.Itoa(w))
		q.Set("MaxHeight", strconv.Itoa(h))
	}
	src["TranscodingContainer"] = "ts"
	if strings.EqualFold(tp.Protocol, "hls") {
		q.Set("SegmentContainer", "ts")
		src["TranscodingSubProtocol"] = "hls"
		src["TranscodingUrl"] = "/videos/" + it.ID + "/master.m3u8?" + q.Encode()
		return
	}
	ct := "ts"
	for _, x := range strings.Split(strings.ToLower(tp.Container), ",") {
		if x == "mp4" || x == "mkv" || x == "ts" {
			ct = x
			break
		}
	}
	if rq.StartTimeTicks != nil && *rq.StartTimeTicks > 0 {
		q.Set("StartTimeTicks", strconv.FormatInt(*rq.StartTimeTicks, 10))
	}
	src["TranscodingContainer"], src["TranscodingSubProtocol"] = ct, "http"
	src["TranscodingUrl"] = "/videos/" + it.ID + "/stream." + ct + "?" + q.Encode()
}

// comfortable is a bitrate at which h264 looks good at a given width.
func comfortable(width int) int64 {
	switch {
	case width > 1920:
		return 25_000_000
	case width > 1280:
		return 10_000_000
	case width > 854:
		return 5_000_000
	}
	return 2_500_000
}

// fit lowers the picture size when the bitrate is too low for it.
func fit(w, h int, rate int64) (int, int) {
	for _, r := range []struct {
		rate int64
		w, h int
	}{{700_000, 640, 480}, {1_500_000, 854, 576}, {3_000_000, 1280, 720}, {15_000_000, 1920, 1440}} {
		if rate < r.rate {
			return scale(w, h, min(w, r.w), min(h, r.h))
		}
	}
	return scale(w, h, w, h)
}

func scale(w, h, maxW, maxH int) (int, int) {
	if w == 0 || h == 0 {
		return maxW, maxH
	}
	f := math.Min(1, math.Min(float64(maxW)/float64(w), float64(maxH)/float64(h)))
	even := func(x float64) int { return max(int(math.Round(x/2))*2, 2) }
	return even(float64(w) * f), even(float64(h) * f)
}

func (s *Server) playbackInfo(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	it := s.Store.Item(c.ID("itemId"))
	if it == nil || !it.IsVideo() {
		return errNotFound
	}
	var rq playbackRequest
	if err := c.Body(&rq); err != nil {
		return err
	}
	// Older clients put these in the query string.
	if rq.MaxStreamingBitrate == nil && c.Has("maxStreamingBitrate") {
		rq.MaxStreamingBitrate = ptr(c.Int64("maxStreamingBitrate"))
	}
	if rq.StartTimeTicks == nil && c.Has("startTimeTicks") {
		rq.StartTimeTicks = ptr(c.Int64("startTimeTicks"))
	}
	for k, dst := range map[string]**int{"audioStreamIndex": &rq.AudioStreamIndex, "subtitleStreamIndex": &rq.SubtitleStreamIndex, "maxAudioChannels": &rq.MaxAudioChannels} {
		if *dst == nil && c.Has(k) {
			*dst = ptr(c.Int(k, -1))
		}
	}
	for k, dst := range map[string]**bool{"enableDirectPlay": &rq.EnableDirectPlay, "enableDirectStream": &rq.EnableDirectStream, "enableTranscoding": &rq.EnableTranscoding,
		"allowVideoStreamCopy": &rq.AllowVideoStreamCopy, "allowAudioStreamCopy": &rq.AllowAudioStreamCopy} {
		if *dst == nil && c.Has(k) {
			*dst = ptr(c.Bool(k, true))
		}
	}
	s.preferences(uid, it, &rq)
	session := store.NewID()
	return c.JSON(M{"MediaSources": []M{s.plan(c, it, &rq, session)}, "PlaySessionId": session})
}

// preferences fills in the tracks a user likes when the client did not choose.
func (s *Server) preferences(uid string, it *store.Item, rq *playbackRequest) {
	u := s.Store.User(uid)
	if u == nil {
		return
	}
	str := func(k string) string { v, _ := u.Configuration[k].(string); return v }
	same := func(a, b string) bool { return a != "" && library.LangCode(a) == library.LangCode(b) }
	if al := str("AudioLanguagePreference"); rq.AudioStreamIndex == nil && al != "" {
		for _, st := range it.Streams {
			if st.Type == "Audio" && same(al, st.Language) {
				rq.AudioStreamIndex = ptr(st.Index)
				break
			}
		}
	}
	if rq.SubtitleStreamIndex != nil {
		return
	}
	sl, mode := str("SubtitleLanguagePreference"), str("SubtitleMode")
	audio := stream(it, "Audio", rq.AudioStreamIndex)
	for _, st := range it.Streams {
		if st.Type != "Subtitle" {
			continue
		}
		lang := sl == "" || same(sl, st.Language)
		ok := false
		switch mode {
		case "None":
		case "Always":
			ok = lang && !st.Forced
		case "OnlyForced":
			ok = st.Forced && lang
		case "Smart":
			ok = sl != "" && lang && audio != nil && !same(sl, audio.Language)
		default:
			ok = st.Default || st.Forced
		}
		if ok {
			rq.SubtitleStreamIndex = ptr(st.Index)
			return
		}
	}
}

func (s *Server) playbackRoutes() {
	add := s.router.add
	add(user, "GET POST", "/Items/{itemId}/PlaybackInfo", s.playbackInfo)
	for _, k := range []string{"Videos", "Audio"} {
		add(public, "GET", "/"+k+"/{itemId}/stream", s.videoStream)
		add(public, "GET", "/"+k+"/{itemId}/stream.{container}", s.videoStream)
	}
	file := func(c *Ctx) error {
		it := s.Store.Item(c.ID("itemId"))
		if it == nil || !it.IsVideo() {
			return errNotFound
		}
		c.W.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(it.Path)}))
		return serveFile(c, it.Path)
	}
	add(user, "GET", "/Items/{itemId}/Download", file)
	add(user, "GET", "/Items/{itemId}/File", file)
	add(user, "GET", "/Playback/BitrateTest", func(c *Ctx) error {
		n := min(max(c.Int("size", 102400), 1), 100_000_000)
		c.W.Header().Set("Content-Type", "application/octet-stream")
		c.W.Header().Set("Content-Length", strconv.Itoa(n))
		buf := make([]byte, 64<<10)
		rand.Read(buf)
		for n > 0 {
			k := min(n, len(buf))
			if _, err := c.W.Write(buf[:k]); err != nil {
				return nil
			}
			n -= k
		}
		return nil
	})
	add(user, "POST", "/LiveStreams/Open", func(c *Ctx) error { return fail(400, "Live streams are not supported.") })
	add(user, "POST", "/LiveStreams/Close", (*Ctx).NoContent)

	add(user, "GET", "/Videos/{itemId}/master.m3u8", s.hls.master)
	add(user, "GET", "/Videos/{itemId}/main.m3u8", s.hls.main)
	add(user, "GET", "/Videos/{itemId}/hls1/{playlistId}/{segment}", s.hls.segment)
	add(user, "DELETE", "/Videos/ActiveEncodings", func(c *Ctx) error { s.hls.stop(c.Q("playSessionId")); return c.NoContent() })
	add(user, "GET", "/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/subtitles.m3u8", s.subtitlePlaylist)
	add(public, "GET", "/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/Stream.{format}", s.subtitle)
	add(public, "GET", "/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/{start}/Stream.{format}", s.subtitle)
}

var mimes = map[string]string{"mkv": "video/x-matroska", "mp4": "video/mp4", "webm": "video/webm", "ts": "video/mp2t", "avi": "video/x-msvideo",
	"mov": "video/quicktime", "wmv": "video/x-ms-wmv", "mpg": "video/mpeg", "ogv": "video/ogg", "flv": "video/x-flv"}

func serveFile(c *Ctx, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return errNotFound
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	if t := mimes[map[string]string{"m4v": "mp4", "m2ts": "ts", "mpeg": "mpg"}[ext]]; t != "" {
		c.W.Header().Set("Content-Type", t)
	} else if t := mimes[ext]; t != "" {
		c.W.Header().Set("Content-Type", t)
	}
	http.ServeContent(c.W, c.R, "", fi.ModTime(), f)
	return nil
}

// videoStream sends the original file, or a live conversion for devices that
// cannot use HLS.
func (s *Server) videoStream(c *Ctx) error {
	it := s.Store.Item(c.ID("itemId"))
	if it == nil || !it.IsVideo() {
		return errNotFound
	}
	if c.Bool("static", false) || !c.Has("videoCodec") {
		return serveFile(c, it.Path)
	}
	if c.User == nil {
		return fail(401, "Unauthorized")
	}
	j := newJob(c, it)
	ct := strings.ToLower(or(c.P["container"], "ts"))
	format := map[string][]string{"ts": {"-f", "mpegts"}, "mkv": {"-f", "matroska"}, "mp4": {"-f", "mp4", "-movflags", "frag_keyframe+empty_moov+default_base_moof"}}[ct]
	if format == nil {
		return fail(400, "Unsupported container.")
	}
	c.W.Header().Set("Content-Type", mimes[ct])
	c.W.Header().Set("Accept-Ranges", "none")
	if c.R.Method == http.MethodHead {
		return nil
	}
	at := float64(c.Int64("startTimeTicks")) / 1e7
	args := append(j.input(at), j.codecs(s, at)...)
	args = append(append(args, format...), "pipe:1")
	cmd := proc.CommandContext(c.R.Context(), s.Lib.FFmpeg, args...)
	cmd.Stdout = c.W
	var log tail
	cmd.Stderr = &log
	if err := cmd.Run(); err != nil && c.R.Context().Err() == nil {
		s.Log.Error("conversion failed", "path", it.Path, "err", err, "ffmpeg", log.String())
	}
	return nil
}
