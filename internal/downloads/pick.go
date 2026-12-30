package downloads

import (
	"fmt"
	"math"
	"sort"

	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/sites"
)

// want describes what a torrent has to contain.
type want struct {
	kind     string // "movie" or "series"
	titles   []string
	year     int
	season   int
	episode  int // 0 for a whole season
	episodes int // number of episodes in the wanted season
}

type candidate struct {
	sites.Result
	info  release.Info
	score float64
	site  *sites.Site
}

// judge scores a search result, or explains why it is unsuitable.
func judge(r sites.Result, w want, s Settings) (score float64, info release.Info, reason string) {
	info = release.Parse(r.Title)
	key := release.Key(info.Title)
	match := false
	for _, t := range w.titles {
		match = match || (t != "" && key == release.Key(t))
	}
	switch {
	case !match:
		return 0, info, "a different title"
	case r.Kind == "other" || (r.Kind != "" && r.Kind != w.kind):
		return 0, info, "a different kind of media"
	case info.LowQuality:
		return 0, info, "a cinema recording"
	case info.Extra:
		return 0, info, "a trailer or other extra"
	case info.ThreeD:
		return 0, info, "3D"
	}

	maxGB := s.MaxMovieGB
	if w.kind == "movie" {
		if info.Season >= 0 || info.FullSeason {
			return 0, info, "an episode, not a film"
		}
		switch {
		case w.year == 0 || info.Year == w.year:
		case info.Year == 0:
			score -= 25
		case abs(info.Year-w.year) == 1:
			score -= 15 // festival and cinema dates differ
		default:
			return 0, info, "a different year"
		}
	} else {
		maxGB = s.MaxEpisodeGB
		if info.Year != 0 && w.year != 0 && abs(info.Year-w.year) > 1 {
			return 0, info, "a different series"
		}
		if info.Season != w.season {
			return 0, info, "a different season"
		}
		if w.episode == 0 {
			if !info.FullSeason {
				return 0, info, "a single episode"
			}
			maxGB *= float64(max(w.episodes, 1))
		} else {
			has := false
			for _, e := range info.Episodes {
				has = has || e == w.episode
			}
			if !has {
				return 0, info, "a different episode"
			}
			maxGB *= float64(len(info.Episodes))
		}
	}

	gb := float64(r.Size) / (1 << 30)
	if maxGB > 0 && gb > maxGB {
		return 0, info, fmt.Sprintf("too large (%.1f GB)", gb)
	}
	if r.Seeders >= 0 && r.Seeders < s.MinSeeders {
		return 0, info, "too few seeders"
	}
	if info.Resolution > s.Resolution && !s.AllowHigher {
		return 0, info, "a higher resolution than wanted"
	}

	switch {
	case info.Resolution == s.Resolution:
		score += 100
	case info.Resolution > s.Resolution:
		score += 60
	case info.Resolution == 0:
		score += 25
	default:
		score += 100 * float64(info.Resolution) / float64(s.Resolution) * 0.9
	}
	score += map[string]float64{"remux": 12, "bluray": 12, "webdl": 12, "bdrip": 9, "brrip": 8, "webrip": 8, "hdtv": 4, "dvdrip": 2, "dvd": 2}[info.Source]
	if info.Proper {
		score += 3
	}
	if info.HDR && s.Resolution < 2160 {
		score -= 10
	}
	if info.Codec == "h264" {
		score += 3 // plays everywhere without conversion
	}
	switch {
	case r.Seeders > 0:
		score += math.Min(30, 6*math.Log2(float64(1+r.Seeders)))
	case r.Seeders < 0:
		score += 5
	}
	return score, info, ""
}

func rank(cs []candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		return cs[i].Seeders > cs[j].Seeders
	})
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
