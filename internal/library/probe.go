package library

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/store"
)

type probeOut struct {
	Format struct {
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
	Chapters []struct {
		Start string            `json:"start_time"`
		Tags  map[string]string `json:"tags"`
	} `json:"chapters"`
	Streams []struct {
		Index          int               `json:"index"`
		CodecType      string            `json:"codec_type"`
		CodecName      string            `json:"codec_name"`
		CodecTag       string            `json:"codec_tag_string"`
		Profile        string            `json:"profile"`
		Level          int               `json:"level"`
		Width          int               `json:"width"`
		Height         int               `json:"height"`
		SAR            string            `json:"sample_aspect_ratio"`
		DAR            string            `json:"display_aspect_ratio"`
		PixFmt         string            `json:"pix_fmt"`
		Refs           int               `json:"refs"`
		FieldOrder     string            `json:"field_order"`
		IsAVC          string            `json:"is_avc"`
		TimeBase       string            `json:"time_base"`
		AvgFrameRate   string            `json:"avg_frame_rate"`
		RFrameRate     string            `json:"r_frame_rate"`
		BitRate        string            `json:"bit_rate"`
		BitsRaw        string            `json:"bits_per_raw_sample"`
		Channels       int               `json:"channels"`
		ChannelLayout  string            `json:"channel_layout"`
		SampleRate     string            `json:"sample_rate"`
		ColorRange     string            `json:"color_range"`
		ColorSpace     string            `json:"color_space"`
		ColorTransfer  string            `json:"color_transfer"`
		ColorPrimaries string            `json:"color_primaries"`
		Tags           map[string]string `json:"tags"`
		Disposition    map[string]int    `json:"disposition"`
		SideData       []struct {
			DvProfile int `json:"dv_profile"`
		} `json:"side_data_list"`
	} `json:"streams"`
}

// Probe fills in the technical details of a video item from its file.
func (l *Library) Probe(ctx context.Context, it *store.Item) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := proc.CommandContext(ctx, l.FFprobe, "-v", "error", "-of", "json",
		"-show_format", "-show_streams", "-show_chapters", "file:"+it.Path).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("ffprobe: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return err
	}
	var p probeOut
	if err := json.Unmarshal(out, &p); err != nil {
		return err
	}
	dur, _ := strconv.ParseFloat(p.Format.Duration, 64)
	it.Ticks = int64(dur * 1e7)
	it.Bitrate = atoi(p.Format.BitRate)
	it.Container = container(it.Path)
	it.Streams, it.Chapters = nil, nil
	for _, c := range p.Chapters {
		s, _ := strconv.ParseFloat(c.Start, 64)
		it.Chapters = append(it.Chapters, store.Chapter{Start: int64(s * 1e7), Name: c.Tags["title"]})
	}
	known := 0
	for _, s := range p.Streams {
		st := store.Stream{Index: s.Index, Codec: s.CodecName, Profile: s.Profile, TimeBase: s.TimeBase,
			Language: tag(s.Tags, "language"), Title: tag(s.Tags, "title"), BitRate: atoi(s.BitRate),
			Default: s.Disposition["default"] == 1, Forced: s.Disposition["forced"] == 1,
			HearingImpaired: s.Disposition["hearing_impaired"] == 1}
		if st.Language == "und" {
			st.Language = ""
		}
		if !strings.HasPrefix(s.CodecTag, "[") {
			st.CodecTag = s.CodecTag
		}
		if st.BitRate == 0 {
			st.BitRate = atoi(tag(s.Tags, "BPS"))
		}
		switch s.CodecType {
		case "video":
			st.Type = "Video"
			if s.Disposition["attached_pic"] == 1 {
				st.Type = "EmbeddedImage"
			}
			st.Width, st.Height, st.Level, st.RefFrames, st.PixFmt = s.Width, s.Height, s.Level, s.Refs, s.PixFmt
			st.AVC = s.IsAVC == "true"
			st.Interlaced = s.FieldOrder != "" && s.FieldOrder != "progressive" && s.FieldOrder != "unknown"
			st.Anamorphic = s.SAR != "" && s.SAR != "1:1" && s.SAR != "0:1"
			st.AspectRatio = s.DAR
			if st.AspectRatio == "" && s.Height > 0 {
				st.AspectRatio = aspect(s.Width, s.Height)
			}
			st.ColorRange, st.ColorSpace, st.ColorTransfer, st.ColorPrimaries = s.ColorRange, s.ColorSpace, s.ColorTransfer, s.ColorPrimaries
			if st.FPS = ratio(s.AvgFrameRate); st.FPS == 0 {
				st.FPS = ratio(s.RFrameRate)
			}
			switch {
			case atoi(s.BitsRaw) > 0:
				st.BitDepth = atoi(s.BitsRaw)
			case strings.Contains(s.PixFmt, "12"):
				st.BitDepth = 12
			case strings.Contains(s.PixFmt, "10"):
				st.BitDepth = 10
			default:
				st.BitDepth = 8
			}
			for _, d := range s.SideData {
				if d.DvProfile > 0 {
					st.DvProfile = d.DvProfile
				}
			}
		case "audio":
			st.Type = "Audio"
			st.Channels, st.ChannelLayout, st.SampleRate = s.Channels, s.ChannelLayout, atoi(s.SampleRate)
		case "subtitle":
			st.Type = "Subtitle"
		default:
			continue
		}
		known += st.BitRate
		it.Streams = append(it.Streams, st)
	}
	hasVideo := false
	for i := range it.Streams {
		if it.Streams[i].Type == "Video" {
			hasVideo = true
			if it.Streams[i].BitRate == 0 && it.Bitrate > known {
				it.Streams[i].BitRate = it.Bitrate - known
			}
			break
		}
	}
	if !hasVideo {
		return fmt.Errorf("no video stream in %s", filepath.Base(it.Path))
	}
	it.Streams = append(it.Streams, externalSubs(it.Path, nextIndex(it.Streams))...)
	return nil
}

func nextIndex(st []store.Stream) int {
	n := 0
	for _, s := range st {
		if !s.External {
			n = max(n, s.Index+1)
		}
	}
	return n
}

// externalSubs finds "Movie.en.forced.srt" style files next to the video.
func externalSubs(video string, index int) []store.Stream {
	base := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	ents, err := os.ReadDir(filepath.Dir(video))
	if err != nil {
		return nil
	}
	var out []store.Stream
	for _, e := range ents {
		n := e.Name()
		ext := filepath.Ext(n)
		if e.IsDir() || !release.IsSubtitle(ext) || !strings.HasPrefix(strings.ToLower(n), strings.ToLower(base)) {
			continue
		}
		rest := strings.TrimSuffix(n[len(base):], ext)
		if rest != "" && !strings.ContainsAny(rest[:1], ".-_ ") {
			continue
		}
		s := store.Stream{Index: index, Type: "Subtitle", External: true, Path: filepath.Join(filepath.Dir(video), n),
			Codec: map[string]string{".srt": "subrip", ".ass": "ass", ".ssa": "ssa", ".vtt": "webvtt"}[strings.ToLower(ext)]}
		for _, p := range strings.FieldsFunc(rest, func(r rune) bool { return strings.ContainsRune(".-_ ", r) }) {
			switch p = strings.ToLower(p); p {
			case "forced":
				s.Forced = true
			case "default":
				s.Default = true
			case "sdh", "cc", "hi":
				s.HearingImpaired = true
			default:
				if c := LangCode(p); c != "" {
					s.Language = c
				} else {
					s.Title = p
				}
			}
		}
		out = append(out, s)
		index++
	}
	return out
}

func container(path string) string {
	switch e := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."); e {
	case "m4v":
		return "mp4"
	case "m2ts":
		return "ts"
	case "mpeg":
		return "mpg"
	default:
		return e
	}
}

func tag(m map[string]string, k string) string {
	for x, v := range m {
		if strings.EqualFold(x, k) {
			return v
		}
	}
	return ""
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func ratio(s string) float64 {
	a, b, ok := strings.Cut(s, "/")
	x, _ := strconv.ParseFloat(a, 64)
	if !ok {
		return x
	}
	if y, _ := strconv.ParseFloat(b, 64); y != 0 {
		return x / y
	}
	return 0
}

func aspect(w, h int) string {
	a, b := w, h
	for b != 0 {
		a, b = b, a%b
	}
	return fmt.Sprintf("%d:%d", w/a, h/a)
}
