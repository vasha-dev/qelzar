package jellyfin

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/store"
)

const zeroDate = "0001-01-01T00:00:00.0000000Z"

func date(t time.Time) string {
	if t.IsZero() {
		return zeroDate
	}
	return t.UTC().Format("2006-01-02T15:04:05.0000000Z")
}

// Fixed ids for the folders that are not on disk.
var (
	rootID      = store.HashID("view", "root")
	playlistsID = store.HashID("view", "playlists")
	boxsetsID   = store.HashID("view", "boxsets")
)

func nameID(kind, name string) string { return store.HashID(kind, strings.ToLower(name)) }

// index holds lookups derived from the library, rebuilt when it changes.
type index struct {
	version  int64
	children map[string][]*store.Item // by parent id, in natural order
	episodes map[string][]*store.Item // by series id and by season id
	names    map[string]map[string]named
	inSets   map[string][]string // item id -> collection ids
}

type named struct{ ID, Name, Image string }

func (s *Server) idx() *index {
	v := s.Store.Version()
	s.idxMu.Lock()
	defer s.idxMu.Unlock()
	if s.index != nil && s.index.version == v {
		return s.index
	}
	x := &index{version: v, children: map[string][]*store.Item{}, episodes: map[string][]*store.Item{},
		names: map[string]map[string]named{"genre": {}, "studio": {}, "person": {}}, inSets: map[string][]string{}}
	all := s.Store.Items(nil)
	sort.Slice(all, func(i, j int) bool { return less(all[i], all[j]) })
	for _, it := range all {
		x.children[it.ParentID] = append(x.children[it.ParentID], it)
		if it.Type == "Episode" {
			x.episodes[it.SeriesID] = append(x.episodes[it.SeriesID], it)
			x.episodes[it.SeasonID] = append(x.episodes[it.SeasonID], it)
		}
		add := func(kind, name, image string) {
			id := nameID(kind, name)
			if old, ok := x.names[kind][id]; !ok || old.Image == "" {
				x.names[kind][id] = named{id, name, image}
			}
		}
		for _, g := range it.Genres {
			add("genre", g, "")
		}
		for _, g := range it.Studios {
			add("studio", g, "")
		}
		for _, p := range it.People {
			add("person", p.Name, p.Image)
		}
		if it.Type == "BoxSet" {
			for _, c := range it.Children {
				x.inSets[c] = append(x.inSets[c], it.ID)
			}
		}
	}
	s.index = x
	return x
}

// less is the natural order: seasons and episodes by number, the rest by name.
func less(a, b *store.Item) bool {
	if x, y := deref(a.ParentIndex), deref(b.ParentIndex); a.Type == "Episode" && b.Type == "Episode" && x != y {
		return x < y
	}
	if a.Index != nil && b.Index != nil && *a.Index != *b.Index {
		return *a.Index < *b.Index
	}
	if a.SortName != b.SortName {
		return a.SortName < b.SortName
	}
	return a.ID < b.ID
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// view describes a library as the top level folder clients show.
func (s *Server) view(l *store.Library) *store.Item {
	return &store.Item{ID: l.ID, Type: "CollectionFolder", Name: l.Name, SortName: strings.ToLower(l.Name), ParentID: rootID,
		Path: filepath.Join(s.Store.Dir, "root", l.Name), Created: l.Created, Tags: []string{}}
}

func (s *Server) libraries() []*store.Library {
	ls := s.Store.Libraries()
	sort.Slice(ls, func(i, j int) bool { return ls[i].Created.Before(ls[j].Created) })
	return ls
}

func (s *Server) views(uid string) []*store.Item {
	out := []*store.Item{}
	for _, l := range s.libraries() {
		out = append(out, s.view(l))
	}
	for _, v := range []struct{ id, name, kind string }{{boxsetsID, "Collections", "BoxSet"}, {playlistsID, "Playlists", "Playlist"}} {
		if len(s.Store.Items(func(it *store.Item) bool { return it.Type == v.kind && visible(it, uid) })) > 0 {
			out = append(out, s.item(v.id))
		}
	}
	return out
}

func visible(it *store.Item, uid string) bool {
	return it.Type != "Playlist" || it.OwnerID == uid || it.OwnerID == ""
}

func (s *Server) collectionType(id string) string {
	switch id {
	case playlistsID:
		return "playlists"
	case boxsetsID:
		return "boxsets"
	}
	if l := s.Store.Library(id); l != nil {
		if l.Type == "" {
			return "homevideos"
		}
		return l.Type
	}
	return ""
}

// item finds anything that has an id: library items, folders, genres, people...
func (s *Server) item(id string) *store.Item {
	if it := s.Store.Item(id); it != nil {
		return it
	}
	switch id {
	case rootID:
		return &store.Item{ID: id, Type: "UserRootFolder", Name: "Media Folders", SortName: "media folders", Path: filepath.Join(s.Store.Dir, "root")}
	case playlistsID:
		return &store.Item{ID: id, Type: "ManualPlaylistsFolder", Name: "Playlists", SortName: "playlists", ParentID: rootID}
	case boxsetsID:
		return &store.Item{ID: id, Type: "CollectionFolder", Name: "Collections", SortName: "collections", ParentID: rootID}
	}
	if l := s.Store.Library(id); l != nil {
		return s.view(l)
	}
	for kind, typ := range map[string]string{"genre": "Genre", "studio": "Studio", "person": "Person"} {
		if n, ok := s.idx().names[kind][id]; ok {
			return namedItem(typ, n)
		}
	}
	return nil
}

func namedItem(typ string, n named) *store.Item {
	it := &store.Item{ID: n.ID, Type: typ, Name: n.Name, SortName: strings.ToLower(n.Name), Images: map[string]string{}}
	if n.Image != "" {
		it.Images["Primary"] = n.Image
	}
	return it
}

func imageTag(src string) string { return store.HashID("img", src) }

var playedTypes = map[string]bool{"Movie": true, "Episode": true, "Video": true}

// leaves are the playable items below a folder.
func (s *Server) leaves(it *store.Item) []*store.Item {
	switch it.Type {
	case "Series", "Season":
		return s.idx().episodes[it.ID]
	case "BoxSet", "Playlist":
		var out []*store.Item
		for _, id := range it.Children {
			if c := s.Store.Item(id); c != nil {
				if c.IsFolder() && c.Type != it.Type {
					out = append(out, s.leaves(c)...)
				} else if !c.IsFolder() {
					out = append(out, c)
				}
			}
		}
		return out
	}
	return nil
}

func (s *Server) userData(uid string, it *store.Item) M {
	d := s.Store.UserData(uid, it.ID)
	m := M{"PlaybackPositionTicks": d.Position, "PlayCount": d.PlayCount, "IsFavorite": d.Favorite, "Played": d.Played, "Key": it.ID, "ItemId": it.ID}
	if d.Likes != nil {
		m["Likes"] = *d.Likes
	}
	if d.Rating != nil {
		m["Rating"] = *d.Rating
	}
	if !d.LastPlayed.IsZero() {
		m["LastPlayedDate"] = date(d.LastPlayed)
	}
	if d.Position > 0 && it.Ticks > 0 {
		m["PlayedPercentage"] = float64(d.Position) * 100 / float64(it.Ticks)
	}
	if ls := s.leaves(it); it.IsFolder() && len(ls) > 0 {
		left := 0
		for _, l := range ls {
			if !s.Store.UserData(uid, l.ID).Played {
				left++
			}
		}
		m["UnplayedItemCount"] = left
		m["Played"] = left == 0
		m["PlayedPercentage"] = float64(len(ls)-left) * 100 / float64(len(ls))
	}
	return m
}

// dto renders an item. fields is nil for the full form used by single item requests.
func (s *Server) dto(it *store.Item, uid string, fields map[string]bool, full bool) M {
	want := func(f string) bool { return full || fields[strings.ToLower(f)] }
	m := M{"Name": it.Name, "ServerId": s.ID, "Id": it.ID, "Type": it.Type, "ChannelId": nil, "IsFolder": it.IsFolder(),
		"LocationType": "FileSystem", "MediaType": "Unknown", "UserData": s.userData(uid, it)}
	set := func(k string, v any, ok bool) {
		if ok {
			m[k] = v
		}
	}
	if it.IsVideo() {
		m["MediaType"], m["VideoType"], m["Container"], m["HasSubtitles"] = "Video", "VideoFile", it.Container, false
		for _, st := range it.Streams {
			if st.Type == "Subtitle" {
				m["HasSubtitles"] = true
			}
			if st.Type == "Video" && want("Width") {
				m["Width"], m["Height"], m["IsHD"] = st.Width, st.Height, st.Width >= 1200
			}
		}
	}
	set("PremiereDate", date(it.Premiere), !it.Premiere.IsZero())
	set("EndDate", date(it.EndDate), !it.EndDate.IsZero())
	set("ProductionYear", it.Year, it.Year != 0)
	set("CommunityRating", it.Rating, it.Rating != 0)
	set("OfficialRating", it.OfficialRating, it.OfficialRating != "")
	set("RunTimeTicks", it.Ticks, it.Ticks != 0)
	set("IndexNumber", deref(it.Index), it.Index != nil)
	set("IndexNumberEnd", deref(it.IndexEnd), it.IndexEnd != nil)
	set("ParentIndexNumber", deref(it.ParentIndex), it.ParentIndex != nil)
	set("Status", it.Status, it.Type == "Series" && it.Status != "")
	set("AirDays", []string{}, it.Type == "Series")
	set("CollectionType", s.collectionType(it.ID), s.collectionType(it.ID) != "")

	tags, blur := M{}, M{}
	backdrops := []string{}
	for k, src := range it.Images {
		if k == "Backdrop" {
			backdrops = append(backdrops, imageTag(src))
		} else {
			tags[k] = imageTag(src)
		}
	}
	m["ImageTags"], m["BackdropImageTags"], m["ImageBlurHashes"] = tags, backdrops, blur
	set("PrimaryImageAspectRatio", primaryAspect(it), it.Images["Primary"] != "" && want("PrimaryImageAspectRatio"))

	if it.Type == "Episode" || it.Type == "Season" {
		m["SeriesId"] = it.SeriesID
		if sr := s.Store.Item(it.SeriesID); sr != nil {
			m["SeriesName"] = sr.Name
			set("SeriesPrimaryImageTag", imageTag(sr.Images["Primary"]), sr.Images["Primary"] != "")
			set("ParentPrimaryImageItemId", sr.ID, sr.Images["Primary"] != "")
			set("ParentPrimaryImageTag", imageTag(sr.Images["Primary"]), sr.Images["Primary"] != "")
			set("ParentLogoItemId", sr.ID, sr.Images["Logo"] != "")
			set("ParentLogoImageTag", imageTag(sr.Images["Logo"]), sr.Images["Logo"] != "")
			set("ParentBackdropItemId", sr.ID, sr.Images["Backdrop"] != "")
			set("ParentBackdropImageTags", []string{imageTag(sr.Images["Backdrop"])}, sr.Images["Backdrop"] != "")
			set("SeriesStudio", first(sr.Studios), want("SeriesStudio") && len(sr.Studios) > 0)
		}
		if sn := s.Store.Item(it.SeasonID); sn != nil {
			m["SeasonId"], m["SeasonName"] = sn.ID, sn.Name
		}
	}

	if it.IsFolder() {
		n := len(s.childrenOf(it, uid))
		set("ChildCount", n, want("ChildCount"))
		set("RecursiveItemCount", len(s.leaves(it)), want("RecursiveItemCount"))
	}
	set("Overview", it.Overview, want("Overview") && it.Overview != "")
	set("Path", it.Path, want("Path") && it.Path != "")
	set("SortName", it.SortName, want("SortName"))
	set("OriginalTitle", it.OriginalTitle, want("OriginalTitle") && it.OriginalTitle != "")
	set("DateCreated", date(it.Created), want("DateCreated"))
	set("DateLastMediaAdded", date(it.Created), want("DateLastMediaAdded") && it.IsFolder())
	set("Etag", store.HashID(it.ID, date(it.Modified), date(it.MetaAt)), want("Etag"))
	set("ParentId", it.ParentID, want("ParentId") && it.ParentID != "")
	set("CanDelete", it.Path != "" && it.Type != "CollectionFolder" && it.Type != "UserRootFolder", want("CanDelete"))
	set("CanDownload", it.IsVideo(), want("CanDownload"))
	set("Genres", nonNil(it.Genres), want("Genres"))
	set("Tags", nonNil(it.Tags), want("Tags"))
	set("ProviderIds", nonNilMap(it.ProviderIDs), want("ProviderIds"))
	set("ExternalUrls", externalURLs(it), want("ExternalUrls"))
	set("DisplayPreferencesId", store.HashID("prefs", it.ID), want("DisplayPreferencesId"))
	set("PlayAccess", "Full", want("PlayAccess"))
	set("EnableMediaSourceDisplay", true, want("EnableMediaSourceDisplay"))
	if want("Taglines") {
		m["Taglines"] = []string{}
		if it.Tagline != "" {
			m["Taglines"] = []string{it.Tagline}
		}
	}
	if want("Genres") {
		m["GenreItems"] = pairs("genre", it.Genres)
	}
	if want("Studios") {
		m["Studios"] = pairs("studio", it.Studios)
	}
	if want("RemoteTrailers") {
		ts := []M{}
		for _, t := range it.Trailers {
			ts = append(ts, M{"Url": t, "Name": "Trailer"})
		}
		m["RemoteTrailers"] = ts
	}
	if want("People") {
		src := it.People
		if sr := s.Store.Item(it.SeriesID); len(src) == 0 && sr != nil {
			src = sr.People
		}
		ps := []M{}
		for _, p := range src {
			x := M{"Name": p.Name, "Id": nameID("person", p.Name), "Role": p.Role, "Type": p.Type, "ImageBlurHashes": M{}}
			if p.Image != "" {
				x["PrimaryImageTag"] = imageTag(p.Image)
			}
			ps = append(ps, x)
		}
		m["People"] = ps
	}
	if full {
		m["LocalTrailerCount"], m["SpecialFeatureCount"], m["LockData"], m["LockedFields"] = 0, 0, false, []string{}
		m["ProductionLocations"] = []string{}
	}
	if want("Chapters") {
		m["Chapters"] = chapters(it)
	}
	if it.IsVideo() {
		if want("MediaSources") {
			m["MediaSources"] = []M{s.mediaSource(it)}
		}
		if want("MediaStreams") {
			m["MediaStreams"] = mediaStreams(it)
		}
	}
	return m
}

func primaryAspect(it *store.Item) float64 {
	switch it.Type {
	case "Episode", "Video", "CollectionFolder":
		return 16.0 / 9
	}
	if strings.Contains(it.Images["Primary"], string(filepath.Separator)+"frames"+string(filepath.Separator)) {
		return 16.0 / 9
	}
	return 2.0 / 3
}

func (s *Server) childrenOf(it *store.Item, uid string) []*store.Item {
	switch it.ID {
	case rootID:
		return s.views(uid)
	case playlistsID, boxsetsID:
		typ := map[string]string{playlistsID: "Playlist", boxsetsID: "BoxSet"}[it.ID]
		return s.Store.Items(func(x *store.Item) bool { return x.Type == typ && visible(x, uid) })
	}
	if it.Type == "BoxSet" || it.Type == "Playlist" {
		out := []*store.Item{}
		for _, id := range it.Children {
			if c := s.Store.Item(id); c != nil {
				out = append(out, c)
			}
		}
		return out
	}
	return s.idx().children[it.ID]
}

func pairs(kind string, names []string) []M {
	out := []M{}
	for _, n := range names {
		out = append(out, M{"Name": n, "Id": nameID(kind, n)})
	}
	return out
}

func chapters(it *store.Item) []M {
	out := []M{}
	for i, c := range it.Chapters {
		n := c.Name
		if n == "" {
			n = fmt.Sprintf("Chapter %d", i+1)
		}
		out = append(out, M{"StartPositionTicks": c.Start, "Name": n, "ImageDateModified": zeroDate})
	}
	return out
}

func externalURLs(it *store.Item) []M {
	out := []M{}
	tv := it.Type == "Series"
	if id := it.ProviderIDs["Imdb"]; id != "" {
		out = append(out, M{"Name": "IMDb", "Url": "https://www.imdb.com/title/" + id})
	}
	if id := it.ProviderIDs["Tmdb"]; id != "" {
		k := "movie/"
		if tv {
			k = "tv/"
		}
		out = append(out, M{"Name": "TMDB", "Url": "https://www.themoviedb.org/" + k + id})
	}
	if id := it.ProviderIDs["TvMaze"]; id != "" {
		out = append(out, M{"Name": "TVmaze", "Url": "https://www.tvmaze.com/shows/" + id})
	}
	if id := it.ProviderIDs["Wikipedia"]; id != "" {
		out = append(out, M{"Name": "Wikipedia", "Url": "https://en.wikipedia.org/?curid=" + id})
	}
	return out
}

func (s *Server) mediaSource(it *store.Item) M {
	m := M{"Protocol": "File", "Id": it.ID, "Path": it.Path, "Type": "Default", "Container": it.Container, "Size": it.Size,
		"Name":     strings.TrimSuffix(filepath.Base(it.Path), filepath.Ext(it.Path)),
		"IsRemote": false, "ETag": store.HashID(it.ID, date(it.Modified)), "RunTimeTicks": it.Ticks,
		"ReadAtNativeFramerate": false, "IgnoreDts": false, "IgnoreIndex": false, "GenPtsInput": false,
		"SupportsTranscoding": true, "SupportsDirectStream": true, "SupportsDirectPlay": true, "IsInfiniteStream": false,
		"UseMostCompatibleTranscodingProfile": false, "RequiresOpening": false, "RequiresClosing": false, "RequiresLooping": false,
		"SupportsProbing": true, "VideoType": "VideoFile", "MediaStreams": mediaStreams(it), "MediaAttachments": []M{}, "Formats": []string{},
		"Bitrate": it.Bitrate, "RequiredHttpHeaders": M{}, "TranscodingSubProtocol": "http", "HasSegments": false}
	if a := defaultStream(it, "Audio"); a >= 0 {
		m["DefaultAudioStreamIndex"] = a
	}
	for _, st := range it.Streams {
		if st.Type == "Subtitle" && (st.Default || st.Forced) {
			m["DefaultSubtitleStreamIndex"] = st.Index
			break
		}
	}
	return m
}

func defaultStream(it *store.Item, typ string) int {
	found := -1
	for _, st := range it.Streams {
		if st.Type == typ {
			if st.Default {
				return st.Index
			}
			if found < 0 {
				found = st.Index
			}
		}
	}
	return found
}

func mediaStreams(it *store.Item) []M {
	out := []M{}
	for _, st := range it.Streams {
		out = append(out, mediaStream(st))
	}
	return out
}

func mediaStream(st store.Stream) M {
	rng, rngType := st.Range()
	m := M{"Codec": st.Codec, "Type": st.Type, "Index": st.Index, "IsDefault": st.Default, "IsForced": st.Forced,
		"IsHearingImpaired": st.HearingImpaired, "IsOriginal": false, "IsExternal": st.External, "IsInterlaced": st.Interlaced,
		"IsTextSubtitleStream": st.TextSub(), "SupportsExternalStream": st.TextSub(), "VideoRange": rng, "VideoRangeType": rngType,
		"AudioSpatialFormat": "None"}
	str := map[string]string{"CodecTag": st.CodecTag, "Language": st.Language, "Title": st.Title, "Profile": st.Profile, "TimeBase": st.TimeBase,
		"PixelFormat": st.PixFmt, "AspectRatio": st.AspectRatio, "ChannelLayout": st.ChannelLayout, "ColorRange": st.ColorRange,
		"ColorSpace": st.ColorSpace, "ColorTransfer": st.ColorTransfer, "ColorPrimaries": st.ColorPrimaries, "Path": st.Path}
	for k, v := range str {
		if v != "" {
			m[k] = v
		}
	}
	num := map[string]int{"Width": st.Width, "Height": st.Height, "Level": st.Level, "BitRate": st.BitRate, "BitDepth": st.BitDepth,
		"RefFrames": st.RefFrames, "Channels": st.Channels, "SampleRate": st.SampleRate, "DvProfile": st.DvProfile}
	for k, v := range num {
		if v > 0 {
			m[k] = v
		}
	}
	lang := library.LangName(st.Language)
	if st.Language != "" {
		m["LocalizedLanguage"] = lang
	}
	var parts []string
	switch st.Type {
	case "Video":
		m["IsAVC"], m["IsAnamorphic"] = st.AVC, st.Anamorphic
		if st.FPS > 0 {
			m["AverageFrameRate"], m["RealFrameRate"], m["ReferenceFrameRate"] = st.FPS, st.FPS, st.FPS
		}
		if st.AVC {
			m["NalLengthSize"] = "4"
		}
		parts = []string{resolution(st.Width, st.Height), strings.ToUpper(st.Codec), rngType}
	case "Audio":
		m["LocalizedDefault"], m["LocalizedExternal"], m["LocalizedOriginal"] = "Default", "External", "Original"
		if st.Language != "" {
			parts = append(parts, lang)
		}
		parts = append(parts, audioName(st), channelName(st))
	case "Subtitle":
		m["LocalizedUndefined"], m["LocalizedDefault"], m["LocalizedForced"] = "Undefined", "Default", "Forced"
		m["LocalizedExternal"], m["LocalizedHearingImpaired"] = "External", "Hearing Impaired"
		if st.Language == "" {
			lang = "Undefined"
		}
		parts = append(parts, lang)
		for _, f := range []struct {
			on   bool
			name string
		}{{st.HearingImpaired, "Hearing Impaired"}, {st.Default, "Default"}, {st.Forced, "Forced"}} {
			if f.on {
				parts = append(parts, f.name)
			}
		}
		parts = append(parts, strings.ToUpper(st.Codec))
		if st.External {
			parts = append(parts, "External")
		}
	}
	sep := " - "
	if st.Type == "Video" {
		sep = " "
	}
	title := strings.Join(parts, sep)
	if st.Title != "" && st.Type != "Video" {
		title = st.Title + sep + title
	}
	if title != "" {
		m["DisplayTitle"] = title
	}
	return m
}

func resolution(w, h int) string {
	for _, r := range []struct {
		w, h int
		n    string
	}{{854, 480, "480p"}, {1024, 576, "576p"}, {1280, 962, "720p"}, {1920, 1440, "1080p"}, {4096, 3072, "4K"}, {8192, 6144, "8K"}} {
		if w <= r.w && h <= r.h {
			return r.n
		}
	}
	return strconv.Itoa(h) + "p"
}

func audioName(st store.Stream) string {
	n := map[string]string{"ac3": "Dolby Digital", "eac3": "Dolby Digital+", "truehd": "Dolby TrueHD", "dts": "DTS"}[st.Codec]
	if n == "" {
		return strings.ToUpper(st.Codec)
	}
	if st.Codec == "dts" && st.Profile != "" {
		return st.Profile
	}
	return n
}

func channelName(st store.Stream) string {
	switch st.Channels {
	case 1:
		return "Mono"
	case 2:
		return "Stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	}
	return fmt.Sprintf("%d ch", st.Channels)
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
