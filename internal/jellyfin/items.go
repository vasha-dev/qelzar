package jellyfin

import (
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vasha-dev/qelzar/internal/release"
	"github.com/vasha-dev/qelzar/internal/store"
)

func (s *Server) itemRoutes() {
	add := s.router.add
	add(user, "GET", "/Items", s.getItems)
	add(user, "GET", "/Users/{userId}/Items", s.getItems)
	add(admin, "DELETE", "/Items", s.deleteItems)
	add(user, "GET", "/Items/{itemId}", s.getItem)
	add(user, "GET", "/Users/{userId}/Items/{itemId}", s.getItem)
	add(admin, "DELETE", "/Items/{itemId}", s.deleteItems)
	add(admin, "POST", "/Items/{itemId}", s.editItem)
	add(admin, "POST", "/Items/{itemId}/Refresh", s.refreshItem)
	add(admin, "GET", "/Items/{itemId}/MetadataEditor", func(c *Ctx) error {
		return c.JSON(M{"ParentalRatingOptions": []M{}, "Countries": []M{}, "Cultures": []M{}, "ExternalIdInfos": []M{}, "ContentType": nil, "ContentTypeOptions": []M{}})
	})
	add(user, "GET", "/Items/Root", s.getRoot)
	add(user, "GET", "/Users/{userId}/Items/Root", s.getRoot)
	add(user, "GET", "/Items/Counts", s.itemCounts)
	add(user, "GET", "/Items/Latest", s.latest)
	add(user, "GET", "/Users/{userId}/Items/Latest", s.latest)
	add(user, "GET", "/UserItems/Resume", s.resume)
	add(user, "GET", "/Users/{userId}/Items/Resume", s.resume)
	add(user, "GET", "/Items/Suggestions", s.suggestions)
	add(user, "GET", "/Users/{userId}/Suggestions", s.suggestions)
	add(user, "GET", "/UserViews", s.getViews)
	add(user, "GET", "/Users/{userId}/Views", s.getViews)
	for _, p := range []string{"/UserViews/GroupingOptions", "/Users/{userId}/GroupingOptions"} {
		add(user, "GET", p, func(c *Ctx) error {
			out := []M{}
			for _, l := range s.libraries() {
				out = append(out, M{"Name": l.Name, "Id": l.ID})
			}
			return c.JSON(out)
		})
	}
	add(user, "GET", "/Items/{itemId}/Ancestors", s.ancestors)
	add(user, "GET", "/Items/{itemId}/Collections", func(c *Ctx) error {
		var sets []*store.Item
		for _, id := range s.idx().inSets[c.ID("itemId")] {
			sets = append(sets, s.Store.Item(id))
		}
		return s.result(c, sets)
	})
	for _, p := range []string{"Items", "Movies", "Shows", "Trailers", "Albums", "Artists"} {
		add(user, "GET", "/"+p+"/{itemId}/Similar", s.similar)
	}
	add(user, "GET", "/Items/{itemId}/ThemeMedia", func(c *Ctx) error {
		e := M{"Items": []M{}, "TotalRecordCount": 0, "StartIndex": 0, "OwnerId": c.ID("itemId")}
		return c.JSON(M{"ThemeVideosResult": e, "ThemeSongsResult": e, "SoundtrackSongsResult": e})
	})
	for _, k := range []string{"ThemeSongs", "ThemeVideos"} {
		add(user, "GET", "/Items/{itemId}/"+k, func(c *Ctx) error {
			return c.JSON(M{"Items": []M{}, "TotalRecordCount": 0, "StartIndex": 0, "OwnerId": c.ID("itemId")})
		})
	}
	for _, k := range []string{"LocalTrailers", "SpecialFeatures"} {
		add(user, "GET", "/Items/{itemId}/"+k, emptyList)
		add(user, "GET", "/Users/{userId}/Items/{itemId}/"+k, emptyList)
	}
	add(user, "GET", "/Items/{itemId}/Intros", emptyResult)
	add(user, "GET", "/Users/{userId}/Items/{itemId}/Intros", emptyResult)
	add(user, "GET", "/Items/{itemId}/InstantMix", emptyResult)
	add(user, "GET", "/Items/{itemId}/ExternalIdInfos", emptyList)
	add(user, "GET", "/Items/{itemId}/RemoteImages", func(c *Ctx) error {
		return c.JSON(M{"Images": []M{}, "TotalRecordCount": 0, "Providers": []string{}})
	})
	add(user, "GET", "/Items/{itemId}/RemoteImages/Providers", emptyList)
	add(user, "GET", "/Items/{itemId}/RemoteSearch/Subtitles/{language}", emptyList)

	add(user, "GET", "/Items/Filters", s.filters)
	add(user, "GET", "/Items/Filters2", s.filters2)
	for path, kind := range map[string]string{"Genres": "genre", "Studios": "studio", "Persons": "person"} {
		add(user, "GET", "/"+path, func(c *Ctx) error { return s.listNamed(c, kind) })
		add(user, "GET", "/"+path+"/{name}", func(c *Ctx) error { return s.getNamed(c, kind) })
	}
	add(user, "GET", "/Years", s.years)
	add(user, "GET", "/Search/Hints", s.searchHints)
	add(user, "GET", "/Movies/Recommendations", s.recommendations)

	add(user, "GET", "/Shows/{seriesId}/Seasons", s.seasons)
	add(user, "GET", "/Shows/{seriesId}/Episodes", s.episodes)
	add(user, "GET", "/Shows/NextUp", s.nextUp)
	add(user, "GET", "/Shows/Upcoming", emptyResult)

	s.userDataRoutes()
	s.collectionRoutes()
}

func emptyList(c *Ctx) error { return c.JSON([]M{}) }
func emptyResult(c *Ctx) error {
	return c.JSON(M{"Items": []M{}, "TotalRecordCount": 0, "StartIndex": 0})
}

// page applies StartIndex and Limit.
func page[T any](c *Ctx, in []T) []T {
	from := min(max(c.Int("startIndex", 0), 0), len(in))
	to := len(in)
	if n := c.Int("limit", -1); n >= 0 {
		to = min(from+n, to)
	}
	return in[from:to]
}

func (s *Server) dtos(c *Ctx, uid string, in []*store.Item) []M {
	fields := c.Set("fields")
	out := make([]M, 0, len(in))
	for _, it := range in {
		m := s.dto(it, uid, fields, false)
		if !c.Bool("enableUserData", true) {
			delete(m, "UserData")
		}
		out = append(out, m)
	}
	return out
}

// result answers with one page of items.
func (s *Server) result(c *Ctx, in []*store.Item) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	return c.JSON(M{"Items": s.dtos(c, uid, page(c, in)), "TotalRecordCount": len(in), "StartIndex": c.Int("startIndex", 0)})
}

func (s *Server) getItem(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	it := s.item(c.ID("itemId"))
	if it == nil || !visible(it, uid) {
		return errNotFound
	}
	return c.JSON(s.dto(it, uid, nil, true))
}

func (s *Server) getRoot(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	return c.JSON(s.dto(s.item(rootID), uid, nil, true))
}

func (s *Server) getViews(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	out := []M{}
	for _, v := range s.views(uid) {
		out = append(out, s.dto(v, uid, nil, true))
	}
	return c.JSON(M{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
}

// scope collects the items below a parent before filters are applied.
func (s *Server) scope(uid, parent string, recursive bool) ([]*store.Item, error) {
	if parent == "" || parent == rootID {
		if !recursive {
			return s.views(uid), nil
		}
		return s.Store.Items(func(it *store.Item) bool { return visible(it, uid) }), nil
	}
	p := s.item(parent)
	if p == nil {
		return nil, errNotFound
	}
	if !visible(p, uid) {
		return nil, errNotFound
	}
	if p.Type == "CollectionFolder" && recursive && parent != boxsetsID {
		return s.Store.Items(func(it *store.Item) bool { return it.LibraryID == parent }), nil
	}
	if recursive && p.Type == "Series" {
		return append(append([]*store.Item{}, s.idx().children[p.ID]...), s.idx().episodes[p.ID]...), nil
	}
	switch p.Type {
	case "Genre", "Studio", "Person":
		return s.Store.Items(func(it *store.Item) bool { return hasName(it, p.Type, p.ID) }), nil
	}
	return append([]*store.Item{}, s.childrenOf(p, uid)...), nil
}

func hasName(it *store.Item, typ, id string) bool {
	switch typ {
	case "Genre":
		for _, g := range it.Genres {
			if nameID("genre", g) == id {
				return true
			}
		}
	case "Studio":
		for _, g := range it.Studios {
			if nameID("studio", g) == id {
				return true
			}
		}
	case "Person":
		for _, p := range it.People {
			if nameID("person", p.Name) == id {
				return true
			}
		}
	}
	return false
}

func anyIn(set map[string]bool, vals []string) bool {
	for _, v := range vals {
		if set[strings.ToLower(v)] {
			return true
		}
	}
	return false
}

func (s *Server) getItems(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.query(c, uid)
	if err != nil {
		return err
	}
	return s.result(c, items)
}

func (s *Server) query(c *Ctx, uid string) ([]*store.Item, error) {
	search := release.Key(c.Q("searchTerm"))
	ids := c.List("ids")
	include, exclude := c.Set("includeItemTypes"), c.Set("excludeItemTypes")
	recursive := c.Bool("recursive", false) || search != ""
	var items []*store.Item
	if len(ids) > 0 {
		for _, id := range ids {
			if it := s.item(store.CleanID(id)); it != nil && visible(it, uid) {
				items = append(items, it)
			}
		}
	} else {
		var err error
		if items, err = s.scope(uid, store.CleanID(c.Q("parentId")), recursive); err != nil {
			return nil, err
		}
	}

	filters := c.Set("filters")
	tri := func(param, yes, no string) *bool {
		t, f := true, false
		switch {
		case filters[yes]:
			return &t
		case no != "" && filters[no]:
			return &f
		case c.Has(param):
			b := c.Bool(param, false)
			return &b
		}
		return nil
	}
	played, fav := tri("isPlayed", "isplayed", "isunplayed"), tri("isFavorite", "isfavorite", "")
	resumable, folder := tri("isResumable", "isresumable", ""), tri("isFolder", "isfolder", "isnotfolder")
	genres, studios, tags := c.Set("genres"), c.Set("studios"), c.Set("tags")
	genreIDs, studioIDs, personIDs := cleanSet(c.List("genreIds")), cleanSet(c.List("studioIds")), cleanSet(c.List("personIds"))
	years, ratings, media := c.Set("years"), c.Set("officialRatings"), c.Set("mediaTypes")
	status, skip := c.Set("seriesStatus"), cleanSet(c.List("excludeItemIds"))
	person := strings.ToLower(c.Q("person"))
	starts, from, before := strings.ToLower(c.Q("nameStartsWith")), strings.ToLower(c.Q("nameStartsWithOrGreater")), strings.ToLower(c.Q("nameLessThan"))
	minRating, _ := strconv.ParseFloat(c.Q("minCommunityRating"), 64)

	out := items[:0:0]
	for _, it := range items {
		typ := strings.ToLower(it.Type)
		if (include != nil && !include[typ]) || exclude[typ] || skip[it.ID] {
			continue
		}
		if search != "" && (!strings.Contains(release.Key(it.Name), search) && !strings.Contains(release.Key(it.OriginalTitle), search)) {
			continue
		}
		if media != nil && !(media["video"] && it.IsVideo()) {
			continue
		}
		if (genres != nil && !anyIn(genres, it.Genres)) || (studios != nil && !anyIn(studios, it.Studios)) || (tags != nil && !anyIn(tags, it.Tags)) ||
			(genreIDs != nil && !anyName(it, "Genre", genreIDs)) || (studioIDs != nil && !anyName(it, "Studio", studioIDs)) ||
			(personIDs != nil && !anyName(it, "Person", personIDs)) {
			continue
		}
		if person != "" && !hasName(it, "Person", nameID("person", person)) {
			continue
		}
		if (years != nil && !years[strconv.Itoa(it.Year)]) || (ratings != nil && !ratings[strings.ToLower(it.OfficialRating)]) ||
			(status != nil && !status[strings.ToLower(it.Status)]) || it.Rating < minRating {
			continue
		}
		if (starts != "" && !strings.HasPrefix(it.SortName, starts)) || it.SortName < from || (before != "" && it.SortName >= before) {
			continue
		}
		if folder != nil && it.IsFolder() != *folder {
			continue
		}
		if played != nil || fav != nil || resumable != nil {
			d := s.Store.UserData(uid, it.ID)
			if it.IsFolder() && played != nil {
				d.Played, _ = s.userData(uid, it)["Played"].(bool)
			}
			if (played != nil && d.Played != *played) || (fav != nil && d.Favorite != *fav) || (resumable != nil && (d.Position > 0) != *resumable) {
				continue
			}
		}
		if !s.videoFilters(c, it) {
			continue
		}
		out = append(out, it)
	}

	if adj := store.CleanID(c.Q("adjacentTo")); adj != "" {
		return adjacent(s.idx().episodes, s.Store.Item(adj)), nil
	}
	// Playlists, collections and explicit ids keep their own order.
	p := s.Store.Item(store.CleanID(c.Q("parentId")))
	ordered := len(ids) > 0 || (p != nil && (p.Type == "Playlist" || p.Type == "BoxSet"))
	if c.Has("sortBy") || !ordered {
		s.sort(out, uid, c.List("sortBy"), c.List("sortOrder"))
	}
	return out, nil
}

func cleanSet(ids []string) map[string]bool {
	var out map[string]bool
	for _, id := range ids {
		if out == nil {
			out = map[string]bool{}
		}
		out[store.CleanID(id)] = true
	}
	return out
}

func anyName(it *store.Item, typ string, ids map[string]bool) bool {
	for id := range ids {
		if hasName(it, typ, id) {
			return true
		}
	}
	return false
}

func (s *Server) videoFilters(c *Ctx, it *store.Item) bool {
	if !c.Has("isHd") && !c.Has("is4K") && !c.Has("hasSubtitles") {
		return true
	}
	w, subs := 0, false
	for _, st := range it.Streams {
		if st.Type == "Video" {
			w = max(w, st.Width)
		}
		subs = subs || st.Type == "Subtitle"
	}
	return (!c.Has("isHd") || c.Bool("isHd", false) == (w >= 1200)) && (!c.Has("is4K") || c.Bool("is4K", false) == (w >= 3800)) &&
		(!c.Has("hasSubtitles") || c.Bool("hasSubtitles", false) == subs)
}

func adjacent(eps map[string][]*store.Item, it *store.Item) []*store.Item {
	if it == nil {
		return nil
	}
	list := eps[it.SeriesID]
	for i, e := range list {
		if e.ID == it.ID {
			return list[max(i-1, 0):min(i+2, len(list))]
		}
	}
	return nil
}

func (s *Server) sort(items []*store.Item, uid string, by, order []string) {
	if len(by) == 0 {
		by = []string{"SortName"}
	}
	type key struct {
		num float64
		str string
	}
	keys := map[string][]key{}
	for _, it := range items {
		ks := make([]key, len(by))
		for i, b := range by {
			switch strings.ToLower(b) {
			case "sortname", "name", "default":
				ks[i].str = it.SortName
			case "random":
				ks[i].num = rand.Float64()
			case "datecreated":
				ks[i].num = float64(it.Created.UnixMicro())
			case "datelastcontentadded":
				ks[i].num = float64(it.Created.UnixMicro())
				for _, l := range s.leaves(it) {
					ks[i].num = max(ks[i].num, float64(l.Created.UnixMicro()))
				}
			case "premieredate":
				ks[i].num = float64(it.Premiere.Unix())
			case "productionyear":
				ks[i].num = float64(it.Year)
			case "communityrating", "criticrating":
				ks[i].num = it.Rating
			case "runtime":
				ks[i].num = float64(it.Ticks)
			case "officialrating":
				ks[i].str = it.OfficialRating
			case "indexnumber":
				ks[i].num = float64(deref(it.Index))
			case "parentindexnumber":
				ks[i].num = float64(deref(it.ParentIndex))
			case "seriessortname":
				ks[i].str = it.SortName
				if sr := s.Store.Item(it.SeriesID); sr != nil {
					ks[i].str = sr.SortName
				}
			case "dateplayed", "seriesdateplayed":
				ks[i].num = float64(s.Store.UserData(uid, it.ID).LastPlayed.Unix())
				for _, l := range s.leaves(it) {
					ks[i].num = max(ks[i].num, float64(s.Store.UserData(uid, l.ID).LastPlayed.Unix()))
				}
			case "playcount":
				ks[i].num = float64(s.Store.UserData(uid, it.ID).PlayCount)
			case "isfavoriteorliked":
				if !s.Store.UserData(uid, it.ID).Favorite {
					ks[i].num = 1
				}
			case "isplayed":
				if s.Store.UserData(uid, it.ID).Played {
					ks[i].num = 1
				}
			case "isunplayed":
				if !s.Store.UserData(uid, it.ID).Played {
					ks[i].num = 1
				}
			case "isfolder":
				if !it.IsFolder() {
					ks[i].num = 1
				}
			case "airedepisodeorder":
				ks[i].num = float64(deref(it.ParentIndex)*100000 + deref(it.Index))
			}
		}
		keys[it.ID] = ks
	}
	desc := func(i int) bool {
		if len(order) == 0 {
			return false
		}
		return strings.HasPrefix(strings.ToLower(order[min(i, len(order)-1)]), "desc")
	}
	sort.SliceStable(items, func(a, b int) bool {
		x, y := keys[items[a].ID], keys[items[b].ID]
		for i := range by {
			if x[i] == y[i] {
				continue
			}
			lt := x[i].num < y[i].num || (x[i].num == y[i].num && x[i].str < y[i].str)
			return lt != desc(i)
		}
		return less(items[a], items[b])
	})
}

func (s *Server) itemCounts(c *Ctx) error {
	n := map[string]int{}
	total := 0
	for _, it := range s.Store.Items(nil) {
		n[it.Type]++
		total++
	}
	return c.JSON(M{"MovieCount": n["Movie"], "SeriesCount": n["Series"], "EpisodeCount": n["Episode"], "ArtistCount": 0, "ProgramCount": 0,
		"TrailerCount": 0, "SongCount": 0, "AlbumCount": 0, "MusicVideoCount": 0, "BoxSetCount": n["BoxSet"], "BookCount": 0, "ItemCount": total})
}

// latest lists new films, and new episodes grouped under their series.
func (s *Server) latest(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.scope(uid, store.CleanID(c.Q("parentId")), true)
	if err != nil {
		return err
	}
	include := c.Set("includeItemTypes")
	hide := !c.Has("isPlayed")
	if u := s.Store.User(uid); u != nil {
		if v, ok := u.Configuration["HidePlayedInLatest"].(bool); ok && !v {
			hide = false
		}
	}
	list := []*store.Item{}
	for _, it := range items {
		if !it.IsVideo() || (include != nil && !include[strings.ToLower(it.Type)] && !(it.Type == "Episode" && include["series"])) {
			continue
		}
		p := s.Store.UserData(uid, it.ID).Played
		if (hide && p) || (c.Has("isPlayed") && p != c.Bool("isPlayed", false)) {
			continue
		}
		list = append(list, it)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Created.After(list[j].Created) })
	limit := c.Int("limit", 20)
	fields := c.Set("fields")
	out := []M{}
	at := map[string]int{}
	count := map[string]int{}
	for _, it := range list {
		if it.Type == "Episode" && c.Bool("groupItems", true) {
			count[it.SeriesID]++
			if i, ok := at[it.SeriesID]; ok {
				// More than one new episode: show the series instead.
				if sr := s.Store.Item(it.SeriesID); sr != nil && count[it.SeriesID] == 2 {
					out[i] = s.dto(sr, uid, fields, false)
				}
				if i < len(out) {
					out[i]["ChildCount"] = count[it.SeriesID]
				}
				continue
			}
			if len(out) >= limit {
				continue
			}
			at[it.SeriesID] = len(out)
		}
		if len(out) < limit {
			out = append(out, s.dto(it, uid, fields, false))
		}
	}
	return c.JSON(out)
}

func (s *Server) resume(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.scope(uid, store.CleanID(c.Q("parentId")), true)
	if err != nil {
		return err
	}
	media, include := c.Set("mediaTypes"), c.Set("includeItemTypes")
	out := items[:0:0]
	for _, it := range items {
		if it.IsVideo() && (media == nil || media["video"]) && (include == nil || include[strings.ToLower(it.Type)]) && s.Store.UserData(uid, it.ID).Position > 0 {
			out = append(out, it)
		}
	}
	s.sort(out, uid, []string{"DatePlayed"}, []string{"Descending"})
	return s.result(c, out)
}

func (s *Server) suggestions(c *Ctx) error {
	types := c.Set("type")
	if types == nil {
		types = map[string]bool{"movie": true, "series": true}
	}
	out := s.Store.Items(func(it *store.Item) bool { return types[strings.ToLower(it.Type)] })
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return s.result(c, out)
}

func (s *Server) ancestors(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	it := s.item(c.ID("itemId"))
	if it == nil {
		return errNotFound
	}
	out := []M{}
	for it.ParentID != "" {
		if it = s.item(it.ParentID); it == nil {
			break
		}
		out = append(out, s.dto(it, uid, nil, true))
	}
	return c.JSON(out)
}

func (s *Server) similar(c *Ctx) error {
	src := s.Store.Item(c.ID("itemId"))
	if src == nil {
		return emptyResult(c)
	}
	score := map[string]int{}
	g := map[string]bool{}
	for _, x := range append(append([]string{}, src.Genres...), src.Tags...) {
		g[x] = true
	}
	for _, p := range src.People {
		g["p:"+p.Name] = true
	}
	out := s.Store.Items(func(it *store.Item) bool {
		if it.Type != src.Type || it.ID == src.ID {
			return false
		}
		n := 0
		for _, x := range append(append([]string{}, it.Genres...), it.Tags...) {
			if g[x] {
				n += 2
			}
		}
		for _, p := range it.People {
			if g["p:"+p.Name] {
				n += 3
			}
		}
		score[it.ID] = n
		return n > 0
	})
	sort.Slice(out, func(i, j int) bool {
		if score[out[i].ID] != score[out[j].ID] {
			return score[out[i].ID] > score[out[j].ID]
		}
		return less(out[i], out[j])
	})
	return s.result(c, out[:min(len(out), 24)])
}

func (s *Server) recommendations(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	watched := s.Store.Items(func(it *store.Item) bool { return it.Type == "Movie" && s.Store.UserData(uid, it.ID).Played })
	s.sort(watched, uid, []string{"DatePlayed"}, []string{"Descending"})
	out := []M{}
	for _, w := range watched[:min(len(watched), c.Int("categoryLimit", 5))] {
		g := map[string]bool{}
		for _, x := range w.Genres {
			g[strings.ToLower(x)] = true
		}
		items := s.Store.Items(func(it *store.Item) bool { return it.Type == "Movie" && it.ID != w.ID && anyIn(g, it.Genres) })
		if len(items) > 0 {
			s.sort(items, uid, []string{"CommunityRating"}, []string{"Descending"})
			out = append(out, M{"Items": s.dtos(c, uid, items[:min(len(items), c.Int("itemLimit", 8))]), "RecommendationType": "SimilarToRecentlyPlayed",
				"BaselineItemName": w.Name, "CategoryId": w.ID})
		}
	}
	return c.JSON(out)
}

func (s *Server) filters2(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.scope(uid, store.CleanID(c.Q("parentId")), true)
	if err != nil {
		return err
	}
	g, t, _, _ := facets(items, c.Set("includeItemTypes"))
	return c.JSON(M{"Genres": pairs("genre", g), "Tags": t, "AudioLanguages": []M{}, "SubtitleLanguages": []M{}})
}

func (s *Server) filters(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.scope(uid, store.CleanID(c.Q("parentId")), true)
	if err != nil {
		return err
	}
	g, t, r, y := facets(items, c.Set("includeItemTypes"))
	return c.JSON(M{"Genres": g, "Tags": t, "OfficialRatings": r, "Years": y})
}

func facets(items []*store.Item, include map[string]bool) (genres, tags, ratings []string, years []int) {
	g, t, r, y := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[int]bool{}
	for _, it := range items {
		if include != nil && !include[strings.ToLower(it.Type)] {
			continue
		}
		for _, x := range it.Genres {
			g[x] = true
		}
		for _, x := range it.Tags {
			t[x] = true
		}
		if it.OfficialRating != "" {
			r[it.OfficialRating] = true
		}
		if it.Year != 0 {
			y[it.Year] = true
		}
	}
	years = []int{}
	for x := range y {
		years = append(years, x)
	}
	sort.Ints(years)
	return sortedKeys(g), sortedKeys(t), sortedKeys(r), years
}

func sortedKeys(m map[string]bool) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Server) listNamed(c *Ctx, kind string) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.scope(uid, store.CleanID(c.Q("parentId")), true)
	if err != nil {
		return err
	}
	include := c.Set("includeItemTypes")
	search := release.Key(c.Q("searchTerm"))
	have := map[string]bool{}
	for _, it := range items {
		if include != nil && !include[strings.ToLower(it.Type)] {
			continue
		}
		switch kind {
		case "genre":
			for _, g := range it.Genres {
				have[nameID(kind, g)] = true
			}
		case "studio":
			for _, g := range it.Studios {
				have[nameID(kind, g)] = true
			}
		case "person":
			for _, p := range it.People {
				have[nameID(kind, p.Name)] = true
			}
		}
	}
	typ := map[string]string{"genre": "Genre", "studio": "Studio", "person": "Person"}[kind]
	out := []*store.Item{}
	for id := range have {
		n := s.idx().names[kind][id]
		if n.ID == "" || (search != "" && !strings.Contains(release.Key(n.Name), search)) {
			continue
		}
		if c.Has("isFavorite") && s.Store.UserData(uid, id).Favorite != c.Bool("isFavorite", false) {
			continue
		}
		out = append(out, namedItem(typ, n))
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i], out[j]) })
	return s.result(c, out)
}

func (s *Server) getNamed(c *Ctx, kind string) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	it := s.item(nameID(kind, c.P["name"]))
	if it == nil {
		return errNotFound
	}
	return c.JSON(s.dto(it, uid, nil, true))
}

func (s *Server) years(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	items, err := s.scope(uid, store.CleanID(c.Q("parentId")), true)
	if err != nil {
		return err
	}
	_, _, _, ys := facets(items, c.Set("includeItemTypes"))
	out := []*store.Item{}
	for _, y := range ys {
		n := strconv.Itoa(y)
		out = append(out, &store.Item{ID: nameID("year", n), Type: "Year", Name: n, SortName: n})
	}
	return s.result(c, out)
}

func (s *Server) searchHints(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	if !c.Has("includeItemTypes") {
		c.q.Set("includeitemtypes", "Movie,Series,Episode,Video,BoxSet,Playlist")
	}
	items, err := s.query(c, uid)
	if err != nil {
		return err
	}
	hints := []M{}
	for _, it := range page(c, items) {
		h := M{"ItemId": it.ID, "Id": it.ID, "Name": it.Name, "Type": it.Type, "MediaType": "Unknown", "Artists": []string{}, "ChannelId": nil, "IsFolder": it.IsFolder()}
		if it.IsVideo() {
			h["MediaType"], h["RunTimeTicks"] = "Video", it.Ticks
		}
		if it.Year != 0 {
			h["ProductionYear"] = it.Year
		}
		if p := it.Images["Primary"]; p != "" {
			h["PrimaryImageTag"], h["PrimaryImageAspectRatio"] = imageTag(p), primaryAspect(it)
		}
		if b := it.Images["Backdrop"]; b != "" {
			h["BackdropImageTag"], h["BackdropImageItemId"] = imageTag(b), it.ID
		}
		if sr := s.Store.Item(it.SeriesID); sr != nil {
			h["Series"] = sr.Name
			h["IndexNumber"], h["ParentIndexNumber"] = deref(it.Index), deref(it.ParentIndex)
		}
		hints = append(hints, h)
	}
	return c.JSON(M{"SearchHints": hints, "TotalRecordCount": len(items)})
}

func (s *Server) seasons(c *Ctx) error {
	id := c.ID("seriesId")
	if s.Store.Item(id) == nil {
		return errNotFound
	}
	out := []*store.Item{}
	for _, it := range s.idx().children[id] {
		if it.Type == "Season" && !(c.Has("isSpecialSeason") && c.Bool("isSpecialSeason", false) != (deref(it.Index) == 0)) {
			out = append(out, it)
		}
	}
	return s.result(c, out)
}

func (s *Server) episodes(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	id := c.ID("seriesId")
	if s.Store.Item(id) == nil {
		return errNotFound
	}
	if sid := store.CleanID(c.Q("seasonId")); sid != "" {
		id = sid
	}
	out := []*store.Item{}
	for _, it := range s.idx().episodes[id] {
		if c.Has("season") && deref(it.ParentIndex) != c.Int("season", -1) {
			continue
		}
		out = append(out, it)
	}
	if adj := store.CleanID(c.Q("adjacentTo")); adj != "" {
		out = adjacent(s.idx().episodes, s.Store.Item(adj))
	}
	if c.Has("sortBy") {
		s.sort(out, uid, c.List("sortBy"), c.List("sortOrder"))
	}
	if start := store.CleanID(c.Q("startItemId")); start != "" {
		for i, it := range out {
			if it.ID == start {
				out = out[i:]
				break
			}
		}
	}
	return s.result(c, out)
}

// nextUp offers, for every series being watched, the episode after the last one seen.
func (s *Server) nextUp(c *Ctx) error {
	uid, err := c.UserID()
	if err != nil {
		return err
	}
	only, parent := store.CleanID(c.Q("seriesId")), store.CleanID(c.Q("parentId"))
	resumable := c.Bool("enableResumable", true)
	type cand struct {
		ep *store.Item
		at time.Time
	}
	var cs []cand
	for _, sr := range s.Store.Items(func(it *store.Item) bool {
		return it.Type == "Series" && (only == "" || it.ID == only) && (parent == "" || it.LibraryID == parent || it.ID == parent)
	}) {
		var at time.Time
		last := -1
		eps := s.idx().episodes[sr.ID]
		for i, e := range eps {
			d := s.Store.UserData(uid, e.ID)
			if d.Played && deref(e.ParentIndex) != 0 && !d.LastPlayed.Before(at) {
				at, last = d.LastPlayed, i
			}
		}
		if last < 0 && only == "" {
			continue
		}
		for _, e := range eps[last+1:] {
			d := s.Store.UserData(uid, e.ID)
			if d.Played || deref(e.ParentIndex) == 0 {
				continue
			}
			if d.Position == 0 || resumable {
				cs = append(cs, cand{e, at})
			}
			break
		}
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].at.After(cs[j].at) })
	out := []*store.Item{}
	for _, x := range cs {
		out = append(out, x.ep)
	}
	return s.result(c, out)
}

func (s *Server) refreshItem(c *Ctx) error {
	it := s.Store.Item(c.ID("itemId"))
	if it != nil && (it.Type == "Movie" || it.Type == "Series") {
		go func() {
			if err := s.Lib.Refresh(s.ctx, it.ID, nil); err != nil {
				s.Log.Warn("refresh failed", "title", it.Name, "err", err)
			}
		}()
	} else {
		s.Lib.Kick()
	}
	return c.NoContent()
}

func (s *Server) editItem(c *Ctx) error {
	it := s.Store.Item(c.ID("itemId"))
	if it == nil {
		return errNotFound
	}
	var b struct {
		Name, OriginalTitle, Overview, OfficialRating *string
		ProductionYear                                *int
		CommunityRating                               *float64
		Genres, Tags                                  []string
		ProviderIds                                   map[string]string
	}
	if err := c.Body(&b); err != nil {
		return err
	}
	str := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	str(&it.Name, b.Name)
	str(&it.OriginalTitle, b.OriginalTitle)
	str(&it.Overview, b.Overview)
	str(&it.OfficialRating, b.OfficialRating)
	if it.Type == "Movie" || it.Type == "Series" {
		it.SortName = release.SortName(it.Name)
	}
	if b.ProductionYear != nil {
		it.Year = *b.ProductionYear
	}
	if b.CommunityRating != nil {
		it.Rating = *b.CommunityRating
	}
	if b.Genres != nil {
		it.Genres = b.Genres
	}
	if b.Tags != nil {
		it.Tags = b.Tags
	}
	if b.ProviderIds != nil {
		it.ProviderIDs = b.ProviderIds
	}
	if err := s.Store.PutItem(it); err != nil {
		return err
	}
	return c.NoContent()
}

// deleteItems removes items and their files.
func (s *Server) deleteItems(c *Ctx) error {
	ids := c.List("ids")
	if id := c.ID("itemId"); id != "" {
		ids = []string{id}
	}
	for _, id := range ids {
		it := s.Store.Item(store.CleanID(id))
		if it == nil {
			return errNotFound
		}
		gone := []string{it.ID}
		files := s.leaves(it)
		if it.Type == "BoxSet" || it.Type == "Playlist" {
			files = nil
		}
		if it.IsVideo() {
			files = []*store.Item{it}
		}
		for _, f := range files {
			s.hls.release(f.ID)
			if err := os.Remove(f.Path); err != nil && !os.IsNotExist(err) {
				var pe *os.PathError
				if errors.As(err, &pe) {
					err = pe.Err
				}
				return fail(500, "Cannot delete "+filepath.Base(f.Path)+": "+err.Error())
			}
			for _, st := range f.Streams {
				if st.External {
					os.Remove(st.Path)
				}
			}
			gone = append(gone, f.ID)
			s.pruneEmpty(f)
		}
		if it.Type == "Series" {
			for _, ch := range s.idx().children[it.ID] {
				gone = append(gone, ch.ID)
			}
		}
		if err := s.Store.DeleteItems(gone); err != nil {
			return err
		}
		s.LibraryChanged(nil, nil, gone)
	}
	s.Lib.Kick()
	return c.NoContent()
}

// pruneEmpty removes folders left empty by a deletion, up to the library root.
func (s *Server) pruneEmpty(it *store.Item) {
	l := s.Store.Library(it.LibraryID)
	if l == nil {
		return
	}
	for d := filepath.Dir(it.Path); ; d = filepath.Dir(d) {
		for _, root := range l.Paths {
			if r, err := filepath.Rel(root, d); err == nil && r == "." {
				return
			}
		}
		if os.Remove(d) != nil || d == filepath.Dir(d) { // fails when not empty
			return
		}
	}
}
