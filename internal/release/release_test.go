package release

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	for _, c := range []struct {
		in, title string
		year, s   int
		eps       []int
		res       int
		full, low bool
	}{
		{"Big.Buck.Bunny.2008.1080p.BluRay.x264-GRP", "Big Buck Bunny", 2008, -1, nil, 1080, false, false},
		{"Sintel (2010) [tmdbid-45745]", "Sintel", 2010, -1, nil, 0, false, false},
		{"2012 (2009) 720p", "2012", 2009, -1, nil, 720, false, false},
		{"1917.2019.2160p.WEB-DL.HEVC", "1917", 2019, -1, nil, 2160, false, false},
		{"Blade.Runner.2049.2017.1080p", "Blade Runner 2049", 2017, -1, nil, 1080, false, false},
		{"Pioneer.One.S01E02.720p.WEB", "Pioneer One", 0, 1, []int{2}, 720, false, false},
		{"Pioneer One S01E02E03 1080p", "Pioneer One", 0, 1, []int{2, 3}, 1080, false, false},
		{"Pioneer One S01E02-E04", "Pioneer One", 0, 1, []int{2, 3, 4}, 0, false, false},
		{"Pioneer One - S01E02 - 1080p", "Pioneer One", 0, 1, []int{2}, 1080, false, false},
		{"Pioneer One S01E02 90 Minutes", "Pioneer One", 0, 1, []int{2}, 0, false, false},
		{"Pioneer One 1x05", "Pioneer One", 0, 1, []int{5}, 0, false, false},
		{"Pioneer.One.S01.COMPLETE.720p", "Pioneer One", 0, 1, nil, 720, true, false},
		{"Pioneer One Season 2 1080p", "Pioneer One", 0, 2, nil, 1080, true, false},
		{"[Group] Some Film 2020 HDCAM x264", "Some Film", 2020, -1, nil, 0, false, true},
		{"Some Film HDCAM", "Some Film", 0, -1, nil, 0, false, true},
		{"The Web 2013 720p", "The Web", 2013, -1, nil, 720, false, false},
		{"Movie Without Year 1080p x265", "Movie Without Year", 0, -1, nil, 1080, false, false},
	} {
		r := Parse(c.in)
		if r.Title != c.title || r.Year != c.year || r.Season != c.s || !reflect.DeepEqual(r.Episodes, c.eps) ||
			r.Resolution != c.res || r.FullSeason != c.full || r.LowQuality != c.low {
			t.Errorf("Parse(%q) = %+v", c.in, r)
		}
	}
	if m := Parse("Show S01-S04 1080p"); m.Season != -1 || m.FullSeason {
		t.Errorf("multi-season pack must not look like one season: %+v", m)
	}
}

func TestParseExtra(t *testing.T) {
	for in, want := range map[string]bool{"A Trip to the moon 1902 in Color trailer (1080p HD)": true, "Some Film 2020 OST FLAC": true,
		"Trailer Park 2001 720p": false, "Some Film 2020 1080p": false} {
		if got := Parse(in).Extra; got != want {
			t.Errorf("Parse(%q).Extra = %v", in, got)
		}
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"Alien: What? (1/2)": "Alien What (1 2)", "Con": "_Con", "Conan": "Conan", "What...": "What", "???": "Unknown"} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
	if !IsExtra(`Film\Sample\a.mkv`) || !IsExtra("Film/sample.mkv") || IsExtra("Film/Samples of Life.mkv") {
		t.Error("samples are not recognised")
	}
}

func TestKey(t *testing.T) {
	if Key("The Amélie & Friend's") != Key("Amelie and Friends") {
		t.Errorf("%q != %q", Key("The Amélie & Friend's"), Key("Amelie and Friends"))
	}
}
