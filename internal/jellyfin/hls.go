package jellyfin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/store"
)

const (
	segmentSeconds = 6.0
	// A request this far beyond the segment being written restarts ffmpeg there;
	// anything closer is waited for.
	maxWaitSegments = 8
	// ffmpeg pauses when it is this far ahead of the player, and segments this far
	// behind are deleted.
	maxAhead    = 20
	maxBehind   = 50
	idleTimeout = 90 * time.Second
)

// transcoder turns files into HLS segments on demand. The playlist is complete
// from the start, so players can seek anywhere; ffmpeg is restarted at the
// requested place when a jump leaves the part already converted.
type transcoder struct {
	s        *Server
	dir      string
	tonemap  func() bool // whether ffmpeg can turn HDR into normal video
	mu       sync.Mutex
	jobs     map[string]*hlsJob
	keys     map[string][]float64
	keyLocks map[string]*sync.Mutex
}

type job struct {
	it                     *store.Item
	vcodec, acodec         string
	vrate, arate, channels int
	width, height          int
	audio, sub             int
	burn                   bool
}

type hlsJob struct {
	job
	id     string
	dir    string
	times  []float64 // segment boundaries, starting at 0 and ending at the duration
	mu     sync.Mutex
	used   time.Time
	closed bool
	ready  map[int]string // finished segments
	wanted int            // the segment asked for last

	// The current ffmpeg run. Each writes to its own folder, so that its files
	// cannot be confused with those of an earlier one.
	cmd    *exec.Cmd
	killed *atomic.Bool // whether we ended it, rather than some error
	runs   int
	runDir string
	next   int // the segment being written
	paused bool
	done   chan struct{}
	err    error // set before done is closed
}

type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

func (t *transcoder) init(s *Server) {
	t.s, t.dir = s, filepath.Join(s.CacheDir, "transcodes")
	t.jobs, t.keys, t.keyLocks = map[string]*hlsJob{}, map[string][]float64{}, map[string]*sync.Mutex{}
	os.RemoveAll(t.dir) // left over from an earlier run
	t.tonemap = sync.OnceValue(func() bool {
		out, _ := proc.Command(s.Lib.FFmpeg, "-hide_banner", "-filters").Output()
		return strings.Contains(string(out), " zscale ") && strings.Contains(string(out), " tonemap ")
	})
	// The first run of ffmpeg can take many seconds while Windows inspects it.
	go t.tonemap()
	go func() {
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				t.mu.Lock()
				defer t.mu.Unlock()
				for _, j := range t.jobs {
					j.close()
				}
				return
			case <-tick.C:
				t.mu.Lock()
				for id, j := range t.jobs {
					j.mu.Lock()
					idle := time.Since(j.used) > idleTimeout
					j.harvest()
					j.pace()
					j.mu.Unlock()
					if idle {
						delete(t.jobs, id)
						go j.close()
					}
				}
				t.mu.Unlock()
			}
		}
	}()
}

func newJob(c *Ctx, it *store.Item) job {
	j := job{it: it, vcodec: "h264", acodec: "aac", vrate: c.Int("videoBitrate", 8_000_000), arate: c.Int("audioBitrate", 192_000),
		channels: c.Int("audioChannels", c.Int("transcodingMaxAudioChannels", 2)), width: c.Int("maxWidth", c.Int("width", 0)), height: c.Int("maxHeight", c.Int("height", 0)),
		audio: c.Int("audioStreamIndex", -1), sub: c.Int("subtitleStreamIndex", -1)}
	video := stream(it, "Video", nil)
	pick := func(list string, ok map[string]bool, def string) string {
		for _, x := range strings.Split(strings.ToLower(list), ",") {
			if ok[x] {
				return x
			}
		}
		return def
	}
	j.vcodec = pick(c.Q("videoCodec"), map[string]bool{"copy": true, "h264": true}, "h264")
	j.acodec = pick(c.Q("audioCodec"), map[string]bool{"copy": true, "aac": true, "mp3": true, "ac3": true}, "aac")
	if a := stream(it, "Audio", ptr(j.audio)); a != nil {
		j.audio = a.Index
	} else {
		j.audio = -1
	}
	if video != nil && (j.width == 0 || j.height == 0) {
		j.width, j.height = scale(video.Width, video.Height, orInt(j.width, video.Width), orInt(j.height, video.Height))
	}
	j.vrate = min(max(j.vrate, 100_000), 120_000_000)
	j.arate = min(max(j.arate, 32_000), 640_000)
	j.channels = min(max(j.channels, 1), 6)
	j.burn = j.sub >= 0 && strings.EqualFold(c.Q("subtitleMethod"), "Encode") && stream(it, "Subtitle", ptr(j.sub)) != nil
	if j.burn || !indexed(it) {
		j.vcodec = "h264"
	}
	return j
}

// indexed reports whether ffmpeg can jump to an exact key frame in a file, which
// copying the video in pieces depends on. Recordings (.ts), .avi and the like
// only allow approximate jumps, so their video is always converted.
func indexed(it *store.Item) bool {
	switch it.Container {
	case "mkv", "webm", "mp4", "mov":
		return true
	}
	return false
}

func orInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

func secs(f float64) string { return strconv.FormatFloat(f, 'f', 6, 64) }

// input builds the ffmpeg arguments up to the input file.
func (j *job) input(at float64) []string {
	a := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
	if at > 0 {
		if j.vcodec == "copy" {
			a = append(a, "-noaccurate_seek")
		}
		a = append(a, "-ss", secs(at+j.overshoot()))
	}
	return append(a, "-i", "file:"+j.it.Path)
}

// overshoot is how far past the wanted key frame to seek when copying video, so
// that ffmpeg reliably goes back to that key frame and not the one before.
func (j *job) overshoot() float64 {
	if j.vcodec == "copy" {
		return 0.2
	}
	return 0
}

// codecs builds the stream selection and encoding arguments for a run that
// starts at the given time.
func (j *job) codecs(s *Server, at float64) []string {
	video := stream(j.it, "Video", nil)
	var a, filters []string
	out := fmt.Sprintf("0:%d", video.Index)
	if j.vcodec != "copy" {
		if video.Interlaced {
			filters = append(filters, "yadif")
		}
		filters = append(filters, fmt.Sprintf("scale=%d:%d", j.width, j.height), "setsar=1")
		if rng, _ := video.Range(); rng == "HDR" && s.hls.tonemap() {
			filters = append(filters, "zscale=t=linear:npl=100", "format=gbrpf32le", "zscale=p=bt709", "tonemap=hable:desat=0", "zscale=t=bt709:m=bt709:r=tv")
		}
		filters = append(filters, "format=yuv420p")
		chain := strings.Join(filters, ",")
		if j.burn {
			st := stream(j.it, "Subtitle", ptr(j.sub))
			if st.TextSub() {
				path, rel := j.it.Path, 0
				if st.External {
					path = st.Path
				} else {
					for _, x := range j.it.Streams {
						if x.Type == "Subtitle" && !x.External && x.Index < st.Index {
							rel++
						}
					}
				}
				esc := strings.NewReplacer(`\`, `\\\\`, `'`, `\\\'`, `:`, `\\:`, `,`, `\,`, `[`, `\[`, `]`, `\]`, `;`, `\;`).Replace(filepath.ToSlash(path))
				// The filter reads the subtitles itself and matches them against frame
				// times, which start at zero in every run.
				chain = fmt.Sprintf("setpts=PTS+%[1]s/TB,subtitles=filename=%[2]s:si=%[3]d,setpts=PTS-%[1]s/TB,%[4]s", secs(at), esc, rel, chain)
				a = append(a, "-vf", chain)
			} else {
				a = append(a, "-filter_complex", fmt.Sprintf("[0:%d]scale=%d:%d[sub];[0:%d][sub]overlay=eof_action=pass,%s[v]", st.Index, video.Width, video.Height, video.Index, chain))
				out = "[v]"
			}
		} else {
			a = append(a, "-vf", chain)
		}
	}
	a = append(a, "-map", out)
	if j.audio >= 0 {
		a = append(a, "-map", fmt.Sprintf("0:%d", j.audio))
	}
	a = append(a, "-map_metadata", "-1", "-map_chapters", "-1", "-sn", "-dn")

	switch enc := s.Store.Setting("encoder"); {
	case j.vcodec == "copy":
		a = append(a, "-c:v", "copy")
		if j.it.Container != "ts" {
			a = append(a, "-bsf:v", video.Codec+"_mp4toannexb")
		}
	case enc == "h264_nvenc":
		a = append(a, "-c:v", enc, "-preset", "p4", "-b:v", strconv.Itoa(j.vrate), "-maxrate", strconv.Itoa(j.vrate), "-bufsize", strconv.Itoa(2*j.vrate), "-forced-idr", "1", "-profile:v", "high")
	default:
		a = append(a, "-c:v", "libx264", "-preset", or(s.Store.Setting("encoder_preset"), "veryfast"), "-crf", "21", "-maxrate", strconv.Itoa(j.vrate), "-bufsize", strconv.Itoa(2*j.vrate),
			"-profile:v", "high", "-threads", strconv.Itoa(max(runtime.NumCPU()-1, 1)))
	}
	if j.audio >= 0 {
		switch j.acodec {
		case "copy":
			a = append(a, "-c:a", "copy")
		default:
			a = append(a, "-c:a", map[string]string{"aac": "aac", "ac3": "ac3", "mp3": "libmp3lame"}[j.acodec], "-b:a", strconv.Itoa(j.arate), "-ac", strconv.Itoa(j.channels), "-ar", "48000")
		}
	}
	return a
}

// boundaries splits the timeline into segments. Copied video can only be cut at
// existing key frames, so those have to be known in advance.
func (t *transcoder) boundaries(ctx context.Context, j *job) ([]float64, error) {
	dur := float64(j.it.Ticks) / 1e7
	if dur <= 0 {
		return nil, fail(500, "The length of this file is unknown.")
	}
	out := []float64{0}
	if j.vcodec != "copy" {
		for x := segmentSeconds; x < dur-0.5; x += segmentSeconds {
			out = append(out, x)
		}
		return append(out, dur), nil
	}
	keys, err := t.keyframes(ctx, j.it)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if k-out[len(out)-1] >= segmentSeconds-0.001 && k < dur-0.5 {
			out = append(out, k)
		}
	}
	return append(out, dur), nil
}

func (t *transcoder) keyframes(ctx context.Context, it *store.Item) ([]float64, error) {
	key := store.HashID(it.ID, date(it.Modified))
	t.mu.Lock()
	if k, ok := t.keys[key]; ok {
		t.mu.Unlock()
		return k, nil
	}
	l := t.keyLocks[key]
	if l == nil {
		l = &sync.Mutex{}
		t.keyLocks[key] = l
	}
	t.mu.Unlock()
	l.Lock()
	defer l.Unlock()
	file := filepath.Join(t.s.CacheDir, "keyframes", key+".json")
	var ks []float64
	if b, err := os.ReadFile(file); err != nil || json.Unmarshal(b, &ks) != nil {
		video := stream(it, "Video", nil)
		cmd := proc.CommandContext(ctx, t.s.Lib.FFprobe, "-v", "error", "-select_streams", strconv.Itoa(video.Index), "-show_entries", "packet=pts_time,flags:format=start_time", "-of", "csv=p=0", "file:"+it.Path)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(out)
		begin := 0.0
		for sc.Scan() {
			at, flags, packet := strings.Cut(sc.Text(), ",")
			f, err := strconv.ParseFloat(at, 64)
			switch {
			case err != nil:
			case !packet:
				begin = f
			case strings.HasPrefix(flags, "K"):
				ks = append(ks, f)
			}
		}
		// Recordings often start at some arbitrary time; players count from zero.
		for i := range ks {
			ks[i] -= begin
		}
		if err := cmd.Wait(); err != nil {
			return nil, fmt.Errorf("reading key frames: %w", err)
		}
		sort.Float64s(ks)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err == nil {
			b, _ := json.Marshal(ks)
			os.WriteFile(file, b, 0o644)
		}
	}
	t.mu.Lock()
	t.keys[key] = ks
	delete(t.keyLocks, key)
	t.mu.Unlock()
	return ks, nil
}

func (t *transcoder) open(c *Ctx) (*hlsJob, error) {
	it := t.s.Store.Item(c.ID("itemId"))
	if it == nil || !it.IsVideo() {
		return nil, errNotFound
	}
	base := newJob(c, it)
	// The same viewer may switch tracks or quality, which needs a separate job.
	id := store.HashID("hls", c.Q("playSessionId"), c.Q("deviceId"), fmt.Sprintf("%s %s %s %d %d %d %d %d %d %d %t", it.ID, base.vcodec, base.acodec, base.vrate, base.arate,
		base.channels, base.width, base.height, base.audio, base.sub, base.burn))
	t.mu.Lock()
	j := t.jobs[id]
	t.mu.Unlock()
	if j == nil {
		times, err := t.boundaries(c.R.Context(), &base)
		if err != nil {
			return nil, err
		}
		n := &hlsJob{job: base, id: c.Q("playSessionId"), dir: filepath.Join(t.dir, id), times: times, used: time.Now(), ready: map[int]string{}}
		t.mu.Lock()
		if j = t.jobs[id]; j == nil {
			if err := os.MkdirAll(n.dir, 0o755); err != nil {
				t.mu.Unlock()
				return nil, err
			}
			t.jobs[id], j = n, n
		}
		t.mu.Unlock()
	}
	j.mu.Lock()
	j.used = time.Now()
	j.mu.Unlock()
	return j, nil
}

func (t *transcoder) ping(session string) {
	if session == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, j := range t.jobs {
		if j.id == session {
			j.mu.Lock()
			j.used = time.Now()
			j.mu.Unlock()
		}
	}
}

func (t *transcoder) stop(session string) {
	if session == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, j := range t.jobs {
		if j.id == session {
			delete(t.jobs, k)
			go j.close()
		}
	}
}

// release ends all conversions of an item. Windows does not delete files that
// are being read.
func (t *transcoder) release(item string) {
	t.mu.Lock()
	var jobs []*hlsJob
	for k, j := range t.jobs {
		if j.it.ID == item {
			delete(t.jobs, k)
			jobs = append(jobs, j)
		}
	}
	t.mu.Unlock()
	for _, j := range jobs {
		j.close()
	}
}

func (t *transcoder) info(session string) M {
	if session == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, j := range t.jobs {
		if j.id == session {
			a, v := j.acodec, j.vcodec
			if st := stream(j.it, "Audio", ptr(j.audio)); a == "copy" && st != nil {
				a = st.Codec
			}
			if st := stream(j.it, "Video", nil); v == "copy" && st != nil {
				v = st.Codec
			}
			return M{"AudioCodec": a, "VideoCodec": v, "Container": "ts", "IsVideoDirect": j.vcodec == "copy", "IsAudioDirect": j.acodec == "copy",
				"Width": j.width, "Height": j.height, "AudioChannels": j.channels, "Bitrate": j.vrate + j.arate, "TranscodeReasons": []string{}, "HardwareAccelerationType": "none"}
		}
	}
	return nil
}

func (j *hlsJob) close() {
	j.mu.Lock()
	j.closed = true
	j.kill()
	j.mu.Unlock()
	os.RemoveAll(j.dir)
}

// The methods below expect j.mu to be held.

func (j *hlsJob) kill() {
	if j.cmd != nil {
		j.harvest()
		j.killed.Store(true)
		j.cmd.Process.Kill()
		<-j.done
		j.cmd, j.paused = nil, false
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// harvest collects the segments the current run has finished: those followed by
// another one, and the last one once ffmpeg has ended normally.
func (j *hlsJob) harvest() {
	if j.done == nil {
		return
	}
	ended := false
	select {
	case <-j.done:
		ended = j.err == nil
	default:
	}
	file := func(n int) string { return filepath.Join(j.runDir, fmt.Sprintf("%d.ts", n)) }
	for exists(file(j.next)) && (ended || exists(file(j.next+1))) {
		j.ready[j.next] = file(j.next)
		j.next++
	}
}

// pace keeps ffmpeg from converting much more than is being watched.
func (j *hlsJob) pace() {
	for n, f := range j.ready {
		if n < j.wanted-maxBehind {
			os.Remove(f)
			delete(j.ready, n)
		}
	}
	if j.cmd == nil {
		return
	}
	if ahead := j.next - j.wanted; !j.paused && ahead > maxAhead {
		j.paused = proc.Suspend(j.cmd.Process) == nil
	} else if j.paused && ahead < maxAhead/2 {
		j.paused = proc.Resume(j.cmd.Process) != nil
	}
}

// run starts ffmpeg at segment n.
func (j *hlsJob) run(s *Server, n int) error {
	j.kill()
	j.runs++
	j.runDir = filepath.Join(j.dir, strconv.Itoa(j.runs))
	if err := os.MkdirAll(j.runDir, 0o755); err != nil {
		return err
	}
	// Audio priming makes ffmpeg versions disagree about the start of a file by a
	// few hundredths of a second, hence the generous segment_time_delta. Key frames
	// are never that close together here.
	//
	// Every run starts at zero and gets its place on the timeline through
	// initial_offset. With -copyts, ffmpeg versions disagree about whether
	// segment_times count from zero or from the first frame.
	from := j.times[n]
	args := append(j.input(j.times[n]), j.codecs(s, j.times[n])...)
	cuts := []string{}
	for _, t := range j.times[n+1 : len(j.times)-1] {
		cuts = append(cuts, secs(t-from))
	}
	if j.vcodec != "copy" {
		args = append(args, "-force_key_frames", strings.Join(append([]string{"0"}, cuts...), ","), "-g", "1000", "-keyint_min", "1", "-sc_threshold", "0")
	}
	args = append(args, "-max_muxing_queue_size", "2048", "-f", "segment", "-segment_format", "mpegts", "-segment_start_number", strconv.Itoa(n), "-segment_time_delta", "0.15", "-avoid_negative_ts", "make_zero", "-initial_offset", secs(from), "-break_non_keyframes", "0")
	if len(cuts) > 0 {
		args = append(args, "-segment_times", strings.Join(cuts, ","))
	} else {
		args = append(args, "-segment_time", "1000000")
	}
	args = append(args, filepath.Join(j.runDir, "%d.ts"))
	cmd := proc.Command(s.Lib.FFmpeg, args...)
	log := &tail{}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		return err
	}
	proc.Tie(cmd.Process)
	done, killed := make(chan struct{}), new(atomic.Bool)
	j.cmd, j.killed, j.done, j.next, j.err = cmd, killed, done, n, nil
	go func() {
		if err := cmd.Wait(); err != nil {
			j.err = fmt.Errorf("ffmpeg: %w: %s", err, log.String())
			if !killed.Load() {
				s.Log.Error("conversion failed", "path", j.it.Path, "err", j.err)
			}
		}
		close(done)
	}()
	return nil
}

// want returns the path of segment n once it is complete.
func (j *hlsJob) want(ctx context.Context, s *Server, n int) (string, error) {
	deadline := time.Now().Add(time.Minute)
	restarted := false
	for {
		path, err := func() (string, error) {
			j.mu.Lock()
			defer j.mu.Unlock()
			if j.closed {
				return "", errNotFound
			}
			j.used, j.wanted = time.Now(), n
			// Look at ffmpeg before its files: the other way round, a run that ends
			// in between would seem to have left its last segment out.
			ended := j.done == nil
			if !ended {
				select {
				case <-j.done:
					ended = true
				default:
				}
			}
			j.harvest()
			j.pace()
			if f := j.ready[n]; f != "" {
				return f, nil
			}
			if ended && restarted {
				if j.err != nil {
					return "", j.err
				}
				return "", errNotFound
			}
			if ended || n < j.next || n > j.next+maxWaitSegments {
				if restarted {
					return "", nil // another viewer action moved on; wait for the deadline
				}
				restarted = true
				return "", j.run(s, n)
			}
			return "", nil
		}()
		if path != "" || err != nil {
			return path, err
		}
		if time.Now().After(deadline) {
			return "", fail(504, "The conversion is too slow.")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func m3u8(c *Ctx, body string) error {
	c.W.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	c.W.Header().Set("Cache-Control", "no-cache")
	_, err := c.W.Write([]byte(body))
	return err
}

func (t *transcoder) master(c *Ctx) error {
	it := t.s.Store.Item(c.ID("itemId"))
	if it == nil || !it.IsVideo() {
		return errNotFound
	}
	j := newJob(c, it)
	video := stream(it, "Video", nil)
	if video == nil {
		return errNotFound
	}
	w, h, rate := j.width, j.height, j.vrate+j.arate
	vtag := "avc1.640029"
	rng := "SDR"
	if j.vcodec == "copy" {
		w, h, rate = video.Width, video.Height, orInt(it.Bitrate, rate)
		switch _, r := video.Range(); r {
		case "HLG", "DOVIWithHLG":
			rng = "HLG"
		case "SDR", "DOVIWithSDR":
		default:
			rng = "PQ"
		}
		if video.Codec == "hevc" {
			vtag = map[bool]string{true: "hvc1.2.4.L", false: "hvc1.1.6.L"}[video.BitDepth > 8] + strconv.Itoa(orInt(video.Level, 120)) + ".B0"
		} else {
			prof := map[string]string{"Baseline": "4200", "Constrained Baseline": "42E0", "Main": "4D00", "High": "6400", "High 10": "6E00"}[video.Profile]
			vtag = "avc1." + or(prof, "6400") + fmt.Sprintf("%02X", orInt(video.Level, 41))
		}
	}
	codecs := vtag
	if a := stream(it, "Audio", ptr(j.audio)); a != nil {
		name := j.acodec
		if name == "copy" {
			name = a.Codec
		}
		codecs += "," + or(map[string]string{"aac": "mp4a.40.2", "mp3": "mp4a.40.34", "ac3": "ac-3", "eac3": "ec-3"}[name], "mp4a.40.2")
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n")
	subs := ""
	if strings.EqualFold(c.Q("subtitleMethod"), "Hls") {
		for _, st := range it.Streams {
			if !st.TextSub() {
				continue
			}
			def := map[bool]string{true: "YES", false: "NO"}
			name := strings.ReplaceAll(fmt.Sprint(mediaStream(st)["DisplayTitle"]), `"`, "'")
			fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",NAME=\"%s\",DEFAULT=%s,FORCED=%s,AUTOSELECT=YES,LANGUAGE=\"%s\",URI=\"%s/Subtitles/%d/subtitles.m3u8?ApiKey=%s\"\n",
				name, def[st.Index == j.sub], def[st.Forced], or(st.Language, "und"), it.ID, st.Index, url.QueryEscape(c.Info.Token))
			subs = `,SUBTITLES="subs"`
		}
	}
	fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,VIDEO-RANGE=%s,CODECS=\"%s\",RESOLUTION=%dx%d", rate, rate, rng, codecs, w, h)
	if video.FPS > 0 {
		fmt.Fprintf(&b, ",FRAME-RATE=%.3f", video.FPS)
	}
	fmt.Fprintf(&b, "%s\nmain.m3u8?%s\n", subs, c.R.URL.RawQuery)
	return m3u8(c, b.String())
}

func (t *transcoder) main(c *Ctx) error {
	j, err := t.open(c)
	if err != nil {
		return err
	}
	longest := 0.0
	for i := 1; i < len(j.times); i++ {
		longest = math.Max(longest, j.times[i]-j.times[i-1])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n", int(math.Ceil(longest)))
	for i := 0; i < len(j.times)-1; i++ {
		fmt.Fprintf(&b, "#EXTINF:%.6f, nodesc\nhls1/main/%d.ts?%s\n", j.times[i+1]-j.times[i], i, c.R.URL.RawQuery)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return m3u8(c, b.String())
}

func (t *transcoder) segment(c *Ctx) error {
	n, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(c.P["segment"]), ".ts"))
	if err != nil {
		return errNotFound
	}
	j, err := t.open(c)
	if err != nil {
		return err
	}
	if n < 0 || n >= len(j.times)-1 {
		return errNotFound
	}
	path, err := j.want(c.R.Context(), t.s, n)
	if err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "video/mp2t")
	return serveFile(c, path)
}
