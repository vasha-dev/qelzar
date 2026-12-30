// Package release understands the names people give to video files and torrents.
package release

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

type Info struct {
	Title      string
	Year       int
	Season     int // -1 when absent
	Episodes   []int
	FullSeason bool
	Resolution int
	Source     string
	Codec      string
	HDR        bool
	Proper     bool
	LowQuality bool // cinema recordings, screeners and the like
	ThreeD     bool
	Extra      bool // a trailer, clip, soundtrack or other companion to the real thing
}

var (
	reIDTag    = regexp.MustCompile(`(?i)[\[{(](tmdb|tvdb|imdb|tvmaze)(?:id)?[-=]([a-z0-9]+)[\]})]`)
	reYear     = regexp.MustCompile(`(?:^|[\s(\[])((?:19|20)\d{2})(?:$|[\s)\]])`)
	reSE       = regexp.MustCompile(`(?i)\bS(\d{1,2})[\s-]?E(\d{1,3})((?:-?E\d{1,3}|\s?-\s?E?\d{1,3}\b)*)`)
	reSEMore   = regexp.MustCompile(`(?i)(-?)\s*(E?)(\d{1,3})`)
	reX        = regexp.MustCompile(`\b(\d{1,2})x(\d{2,3})\b`)
	reSeason   = regexp.MustCompile(`(?i)\b(?:S|Season\s?)(\d{1,2})\b`)
	reMulti    = regexp.MustCompile(`(?i)\b(?:S\d{1,2}\s?-\s?S?\d{1,2}|Seasons?\s\d{1,2}\s?(?:-|to|&)\s?\d{1,2}|complete\sseries)\b`)
	reRes      = regexp.MustCompile(`(?i)\b(2160|1080|720|576|480)[pi]\b`)
	re4K       = regexp.MustCompile(`(?i)\b(4k|uhd)\b`)
	reLow      = regexp.MustCompile(`(?i)\b(cam|camrip|hdcam|ts|hdts|telesync|telecine|hdtc|scr|screener|dvdscr|workprint)\b`)
	reSource   = regexp.MustCompile(`(?i)\b(remux|blu-?ray|bdrip|brrip|web-?dl|web-?rip|hdtv|dvdrip|dvd)\b`)
	reWeb      = regexp.MustCompile(`(?i)\bweb\b`)
	reCodec    = regexp.MustCompile(`(?i)\b(x265|h\s?265|hevc|x264|h\s?264|avc|av1|xvid|divx)\b`)
	reHDR      = regexp.MustCompile(`(?i)\b(hdr|hdr10|hdr10plus|dv|dovi|dolby\svision|hlg)\b`)
	reProper   = regexp.MustCompile(`(?i)\b(proper|repack|rerip)\b`)
	re3D       = regexp.MustCompile(`(?i)\b(3d|hsbs|half-?sbs|hou)\b`)
	reBonus    = regexp.MustCompile(`(?i)\b(trailers?|teaser|sample|clips?|featurettes?|making\sof|behind\sthe\sscenes|deleted\sscenes|review|reaction|soundtrack|ost|score|commentary\sonly)\b`)
	reSeps     = regexp.MustCompile(`[._]+`)
	reSpace    = regexp.MustCompile(`\s+`)
	reLeadTag  = regexp.MustCompile(`^\s*\[[^\]]*\]\s*`)
	reNonAlnum = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	reUnsafe   = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)
	reDevice   = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com\d|lpt\d)(\.|$)`) // names Windows reserves
	reExtra    = regexp.MustCompile(`(?i)(^|[\s._\-/])(sample|trailer|featurette|behindthescenes|deleted|interview|extras?)([\s._\-/]|$)`)
)

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// Parse reads the title and technical details out of a release or file name
// (without extension). The title ends where the first recognised detail starts.
func Parse(name string) Info {
	r := Info{Season: -1}
	s := reIDTag.ReplaceAllString(name, " ")
	s = reSpace.ReplaceAllString(reSeps.ReplaceAllString(s, " "), " ")
	if t := reLeadTag.ReplaceAllString(s, ""); t != "" {
		s = t
	}
	s = strings.TrimSpace(s)
	end := len(s)
	cut := func(loc []int) {
		if loc != nil && loc[0] > 0 && loc[0] < end {
			end = loc[0]
		}
	}

	if m := reSE.FindStringSubmatchIndex(s); m != nil {
		r.Season = atoi(s[m[2]:m[3]])
		r.Episodes = episodes(atoi(s[m[4]:m[5]]), s[m[6]:m[7]])
		cut(m)
	} else if m := reX.FindStringSubmatchIndex(s); m != nil {
		r.Season, r.Episodes = atoi(s[m[2]:m[3]]), []int{atoi(s[m[4]:m[5]])}
		cut(m)
	} else if m := reMulti.FindStringIndex(s); m != nil {
		cut(m)
	} else if m := reSeason.FindStringSubmatchIndex(s); m != nil {
		r.Season, r.FullSeason = atoi(s[m[2]:m[3]]), true
		cut(m)
	}

	if m := reRes.FindStringSubmatchIndex(s); m != nil {
		r.Resolution = atoi(s[m[2]:m[3]])
		cut(m)
	} else if m := re4K.FindStringIndex(s); m != nil && m[0] > 0 {
		r.Resolution = 2160
		cut(m)
	}
	if m := reSource.FindStringIndex(s); m != nil {
		r.Source = strings.ToLower(strings.ReplaceAll(s[m[0]:m[1]], "-", ""))
		cut(m)
	}
	if m := reCodec.FindStringIndex(s); m != nil {
		switch c := strings.ToLower(strings.ReplaceAll(s[m[0]:m[1]], " ", "")); c {
		case "x265", "h265", "hevc":
			r.Codec = "hevc"
		case "x264", "h264", "avc":
			r.Codec = "h264"
		default:
			r.Codec = c
		}
		cut(m)
	}

	// The last year before the details is the release year: "1917 2019 1080p".
	for off := 0; off < end; {
		m := reYear.FindStringSubmatchIndex(s[off:])
		if m == nil || off+m[2] >= end {
			break
		}
		if off+m[0] > 0 {
			r.Year = atoi(s[off+m[2] : off+m[3]])
		}
		off += m[3]
	}
	if r.Year != 0 {
		end = strings.LastIndex(s[:min(end+1, len(s))], strconv.Itoa(r.Year))
	}

	details := s[end:]
	if r.Source == "" && reWeb.MatchString(details) {
		r.Source = "webdl"
	}
	r.LowQuality = reLow.MatchString(details)
	r.HDR = reHDR.MatchString(details)
	r.Proper = reProper.MatchString(details)
	r.ThreeD = re3D.MatchString(details)
	r.Extra = reBonus.MatchString(details)
	r.Title = strings.Trim(s[:end], " -([{,")
	if r.Year == 0 && r.LowQuality == false && end == len(s) {
		// Nothing marks the end of the title: a cinema tag may still be present.
		if m := reLow.FindStringIndex(s); m != nil && m[0] > 0 && s[m[0]:m[1]] == strings.ToUpper(s[m[0]:m[1]]) {
			r.LowQuality, r.Title = true, strings.Trim(s[:m[0]], " -([{,")
		}
	}
	return r
}

func episodes(first int, more string) []int {
	out := []int{first}
	for _, x := range reSEMore.FindAllStringSubmatch(more, -1) {
		n, last := atoi(x[3]), out[len(out)-1]
		if n <= last || n-last > 50 {
			continue
		}
		if x[1] == "-" || strings.Contains(more, "-") {
			for i := last + 1; i < n; i++ {
				out = append(out, i)
			}
		}
		out = append(out, n)
	}
	return out
}

// IDTag extracts provider ids from names such as "Title (2008) [tmdbid-123]".
func IDTag(name string) map[string]string {
	out := map[string]string{}
	for _, m := range reIDTag.FindAllStringSubmatch(name, -1) {
		k := map[string]string{"tmdb": "Tmdb", "tvdb": "Tvdb", "imdb": "Imdb", "tvmaze": "TvMaze"}[strings.ToLower(m[1])]
		out[k] = m[2]
	}
	return out
}

// Key reduces a title to a form in which spelling variants compare equal.
func Key(title string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	if s, _, err := transform.String(t, title); err == nil {
		title = s
	}
	title = strings.NewReplacer("&", " and ", "'", "", "’", "").Replace(strings.ToLower(title))
	f := strings.Fields(reNonAlnum.ReplaceAllString(title, " "))
	if len(f) > 1 && f[0] == "the" {
		f = f[1:]
	}
	return strings.Join(f, " ")
}

// SortName is the form used for alphabetical ordering.
func SortName(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	for _, p := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(s, p) && len(s) > len(p) {
			return s[len(p):]
		}
	}
	return s
}

// SafeName makes a title usable as a file name on Linux and Windows drives.
func SafeName(s string) string {
	s = reSpace.ReplaceAllString(reUnsafe.ReplaceAllString(s, " "), " ")
	if s = strings.Trim(s, " ."); s == "" {
		return "Unknown"
	}
	if reDevice.MatchString(s) {
		return "_" + s
	}
	return s
}

var videoExt = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true, ".ts": true,
	".m2ts": true, ".webm": true, ".wmv": true, ".mpg": true, ".mpeg": true, ".ogv": true, ".flv": true}
var subExt = map[string]bool{".srt": true, ".ass": true, ".ssa": true, ".vtt": true}

func IsVideo(ext string) bool    { return videoExt[strings.ToLower(ext)] }
func IsSubtitle(ext string) bool { return subExt[strings.ToLower(ext)] }

// IsExtra reports whether a path (relative to its title folder) is a sample or bonus clip.
func IsExtra(rel string) bool { return reExtra.MatchString(strings.ReplaceAll(rel, `\`, "/")) }
