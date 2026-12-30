package jellyfin

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/vasha-dev/qelzar/internal/store"
)

const (
	minResumePct     = 5
	maxResumePct     = 90
	minResumeSeconds = 300
)

// session is one signed-in device.
type session struct {
	id, userID, userName, client, device, deviceID, version, ip string
	active, checkIn                                             time.Time
	caps                                                        M
	item                                                        string
	play                                                        playReport
	socks                                                       map[*socket]bool
}

type socket struct {
	conn     *websocket.Conn
	out      chan []byte
	sessions bool // wants regular session updates
}

type sessions struct {
	s    *Server
	mu   sync.Mutex
	byID map[string]*session
}

// playReport is what clients send while playing.
type playReport struct {
	ItemId, MediaSourceId, PlaySessionId, PlayMethod, RepeatMode, PlaybackOrder string
	PositionTicks                                                               *int64
	AudioStreamIndex, SubtitleStreamIndex, VolumeLevel                          *int
	CanSeek, IsPaused, IsMuted, Failed                                          bool
}

func (ss *sessions) touch(c *Ctx) *session {
	if c.Tok == nil || c.Tok.APIKey {
		return nil
	}
	id := store.HashID("session", c.Tok.UserID, c.Tok.DeviceID, c.Tok.Client)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.byID == nil {
		ss.byID = map[string]*session{}
	}
	x := ss.byID[id]
	if x == nil {
		x = &session{id: id, socks: map[*socket]bool{}}
		ss.byID[id] = x
	}
	x.userID, x.userName, x.client, x.device, x.deviceID, x.version = c.Tok.UserID, c.User.Name, c.Tok.Client, c.Tok.Device, c.Tok.DeviceID, c.Tok.Version
	x.active, x.ip = time.Now(), c.RemoteIP()
	return x
}

func (ss *sessions) expire(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ss.mu.Lock()
		for id, x := range ss.byID {
			// A client that vanished while playing never says it stopped.
			if x.item != "" && time.Since(x.checkIn) > 5*time.Minute && !x.play.IsPaused {
				x.item = ""
			}
			if len(x.socks) == 0 && time.Since(x.active) > 30*time.Minute {
				delete(ss.byID, id)
			}
		}
		ss.mu.Unlock()
	}
}

// Playing reports whether someone is watching something.
func (s *Server) Playing() bool {
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	for _, x := range s.sessions.byID {
		if x.item != "" && !x.play.IsPaused {
			return true
		}
	}
	return false
}

func (ss *sessions) dto(x *session, uid string) M {
	if x == nil {
		return nil
	}
	ss.mu.Lock()
	c := *x
	live := len(x.socks) > 0
	ss.mu.Unlock()
	caps := M{"PlayableMediaTypes": []string{}, "SupportedCommands": []string{}, "SupportsMediaControl": false, "SupportsPersistentIdentifier": true}
	for k, v := range c.caps {
		if v != nil {
			caps[k] = v
		}
	}
	control := live && caps["SupportsMediaControl"] == true
	ps := M{"CanSeek": c.play.CanSeek, "IsPaused": c.play.IsPaused, "IsMuted": c.play.IsMuted, "RepeatMode": or(c.play.RepeatMode, "RepeatNone"), "PlaybackOrder": or(c.play.PlaybackOrder, "Default")}
	m := M{"PlayState": ps, "AdditionalUsers": []M{}, "Capabilities": caps, "RemoteEndPoint": c.ip, "PlayableMediaTypes": caps["PlayableMediaTypes"],
		"Id": c.id, "UserId": c.userID, "UserName": c.userName, "Client": c.client, "LastActivityDate": date(c.active), "LastPlaybackCheckIn": date(c.checkIn),
		"DeviceName": c.device, "DeviceId": c.deviceID, "ApplicationVersion": c.version, "IsActive": true, "SupportsMediaControl": control,
		"SupportsRemoteControl": control, "NowPlayingQueue": []M{}, "NowPlayingQueueFullItems": []M{}, "HasCustomDeviceName": false, "ServerId": ss.s.ID,
		"SupportedCommands": caps["SupportedCommands"]}
	if it := ss.s.Store.Item(c.item); it != nil {
		m["NowPlayingItem"] = ss.s.dto(it, uid, map[string]bool{"mediastreams": true, "overview": true, "chapters": true}, false)
		if c.play.PositionTicks != nil {
			ps["PositionTicks"] = *c.play.PositionTicks
		}
		ps["MediaSourceId"], ps["PlayMethod"] = or(c.play.MediaSourceId, it.ID), or(c.play.PlayMethod, "DirectPlay")
		if c.play.AudioStreamIndex != nil {
			ps["AudioStreamIndex"] = *c.play.AudioStreamIndex
		}
		if c.play.SubtitleStreamIndex != nil {
			ps["SubtitleStreamIndex"] = *c.play.SubtitleStreamIndex
		}
		if c.play.VolumeLevel != nil {
			ps["VolumeLevel"] = *c.play.VolumeLevel
		}
		if t := ss.s.hls.info(c.play.PlaySessionId); t != nil {
			m["TranscodingInfo"] = t
		}
	}
	return m
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (ss *sessions) list(u *store.User) []*session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	out := []*session{}
	for _, x := range ss.byID {
		if u.Admin || x.userID == u.ID {
			out = append(out, x)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].active.After(out[j].active) })
	return out
}

func message(typ string, data any) []byte {
	m := M{"MessageId": store.NewID(), "MessageType": typ}
	if data != nil {
		m["Data"] = data
	}
	b, _ := json.Marshal(m)
	return b
}

func (k *socket) send(b []byte) {
	select {
	case k.out <- b:
	default: // a stuck client must not hold up the server
	}
}

// broadcast sends to every connection of a user, or of everyone when uid is empty.
func (ss *sessions) broadcast(uid, typ string, data any) {
	b := message(typ, data)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	for _, x := range ss.byID {
		if uid == "" || x.userID == uid {
			for k := range x.socks {
				k.send(b)
			}
		}
	}
}

func (s *Server) sessionDTOs(u *store.User) []M {
	out := []M{}
	for _, x := range s.sessions.list(u) {
		out = append(out, s.sessions.dto(x, u.ID))
	}
	return out
}

func (s *Server) socket(c *Ctx) error {
	x := s.sessions.touch(c)
	if x == nil {
		return fail(403, "Forbidden")
	}
	u := c.User
	conn, err := websocket.Accept(c.W, c.R, &websocket.AcceptOptions{InsecureSkipVerify: true}) // tokens, not cookies, prove identity
	if err != nil {
		return nil // Accept has already answered
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	k := &socket{conn: conn, out: make(chan []byte, 64)}
	s.sessions.mu.Lock()
	x.socks[k] = true
	s.sessions.mu.Unlock()
	defer func() {
		s.sessions.mu.Lock()
		delete(x.socks, k)
		s.sessions.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	k.send(message("ForceKeepAlive", 60))
	go func() {
		defer cancel()
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			var b []byte
			select {
			case <-ctx.Done():
				return
			case b = <-k.out:
			case <-tick.C:
				s.sessions.mu.Lock()
				want := k.sessions
				s.sessions.mu.Unlock()
				if !want {
					continue
				}
				b = message("Sessions", s.sessionDTOs(u))
			}
			wctx, done := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Write(wctx, websocket.MessageText, b)
			done()
			if err != nil {
				return
			}
		}
	}()
	for {
		rctx, done := context.WithTimeout(ctx, 3*time.Minute)
		_, b, err := conn.Read(rctx)
		done()
		if err != nil {
			return nil
		}
		var m struct{ MessageType string }
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		s.sessions.mu.Lock()
		x.active = time.Now()
		switch m.MessageType {
		case "SessionsStart":
			k.sessions = true
		case "SessionsStop":
			k.sessions = false
		}
		s.sessions.mu.Unlock()
		if m.MessageType == "KeepAlive" {
			k.send(message("KeepAlive", nil))
		}
	}
}

func (s *Server) sessionRoutes() {
	add := s.router.add
	add(user, "GET", "/socket", s.socket)
	add(user, "GET", "/embywebsocket", s.socket)
	add(user, "GET", "/Sessions", func(c *Ctx) error {
		out := []M{}
		for _, m := range s.sessionDTOs(c.User) {
			if (c.Has("deviceId") && m["DeviceId"] != c.Q("deviceId")) || (c.Has("controllableByUserId") && m["SupportsRemoteControl"] != true) {
				continue
			}
			out = append(out, m)
		}
		return c.JSON(out)
	})
	add(user, "POST", "/Sessions/Logout", func(c *Ctx) error {
		if err := s.Store.DeleteToken(c.Info.Token); err != nil {
			return err
		}
		return c.NoContent()
	})
	add(user, "POST", "/Sessions/Capabilities/Full", func(c *Ctx) error {
		var b M
		if err := c.Body(&b); err != nil {
			return err
		}
		delete(b, "DeviceProfile")
		s.setCaps(c, b)
		return c.NoContent()
	})
	add(user, "POST", "/Sessions/Capabilities", func(c *Ctx) error {
		s.setCaps(c, M{"PlayableMediaTypes": nonNil(c.List("playableMediaTypes")), "SupportedCommands": nonNil(c.List("supportedCommands")),
			"SupportsMediaControl": c.Bool("supportsMediaControl", false), "SupportsPersistentIdentifier": c.Bool("supportsPersistentIdentifier", true)})
		return c.NoContent()
	})
	add(user, "POST", "/Sessions/Viewing", (*Ctx).NoContent)

	// Remote control: hand the command to the target device.
	add(user, "POST", "/Sessions/{sessionId}/Playing", func(c *Ctx) error {
		m := M{"ItemIds": nonNil(c.List("itemIds")), "PlayCommand": or(c.Q("playCommand"), "PlayNow"), "ControllingUserId": c.User.ID}
		for _, k := range []string{"StartPositionTicks", "AudioStreamIndex", "SubtitleStreamIndex", "StartIndex"} {
			if c.Has(k) {
				m[k] = c.Int64(k)
			}
		}
		if c.Has("mediaSourceId") {
			m["MediaSourceId"] = c.Q("mediaSourceId")
		}
		return s.control(c, "Play", m)
	})
	add(user, "POST", "/Sessions/{sessionId}/Playing/{command}", func(c *Ctx) error {
		m := M{"Command": c.P["command"], "ControllingUserId": c.User.ID}
		if c.Has("seekPositionTicks") {
			m["SeekPositionTicks"] = c.Int64("seekPositionTicks")
		}
		return s.control(c, "Playstate", m)
	})
	add(user, "POST", "/Sessions/{sessionId}/Command", func(c *Ctx) error {
		m := M{}
		if err := c.Body(&m); err != nil {
			return err
		}
		m["ControllingUserId"] = c.User.ID
		if m["Arguments"] == nil {
			m["Arguments"] = M{}
		}
		return s.control(c, "GeneralCommand", m)
	})
	for _, p := range []string{"Command", "System"} {
		add(user, "POST", "/Sessions/{sessionId}/"+p+"/{command}", func(c *Ctx) error {
			return s.control(c, "GeneralCommand", M{"Name": c.P["command"], "Arguments": M{}, "ControllingUserId": c.User.ID})
		})
	}
	add(user, "POST", "/Sessions/{sessionId}/Message", func(c *Ctx) error {
		m := M{}
		if err := c.Body(&m); err != nil {
			return err
		}
		return s.control(c, "GeneralCommand", M{"Name": "DisplayMessage", "Arguments": m, "ControllingUserId": c.User.ID})
	})
	add(user, "POST", "/Sessions/{sessionId}/Viewing", func(c *Ctx) error {
		return s.control(c, "GeneralCommand", M{"Name": "DisplayContent", "ControllingUserId": c.User.ID,
			"Arguments": M{"ItemId": c.Q("itemId"), "ItemName": c.Q("itemName"), "ItemType": c.Q("itemType")}})
	})

	// Playback reports, in current and older forms
	report := func(event string) handler {
		return func(c *Ctx) error {
			var b playReport
			if err := c.Body(&b); err != nil {
				return err
			}
			return s.report(c, event, b)
		}
	}
	add(user, "POST", "/Sessions/Playing", report("start"))
	add(user, "POST", "/Sessions/Playing/Progress", report("progress"))
	add(user, "POST", "/Sessions/Playing/Stopped", report("stop"))
	add(user, "POST", "/Sessions/Playing/Ping", func(c *Ctx) error { s.hls.ping(c.Q("playSessionId")); return c.NoContent() })
	legacy := func(event string) handler {
		return func(c *Ctx) error {
			b := playReport{ItemId: c.P["itemId"], MediaSourceId: c.Q("mediaSourceId"), PlaySessionId: c.Q("playSessionId"), PlayMethod: c.Q("playMethod"),
				CanSeek: c.Bool("canSeek", true), IsPaused: c.Bool("isPaused", false), IsMuted: c.Bool("isMuted", false)}
			if c.Has("positionTicks") {
				t := c.Int64("positionTicks")
				b.PositionTicks = &t
			}
			return s.report(c, event, b)
		}
	}
	for _, p := range []string{"/Users/{userId}/PlayingItems/{itemId}", "/PlayingItems/{itemId}"} {
		add(user, "POST", p, legacy("start"))
		add(user, "DELETE", p, legacy("stop"))
		add(user, "POST", p+"/Progress", legacy("progress"))
	}
}

func (s *Server) setCaps(c *Ctx, m M) {
	if x := s.sessions.touch(c); x != nil {
		s.sessions.mu.Lock()
		x.caps = m
		s.sessions.mu.Unlock()
	}
}

func (s *Server) control(c *Ctx, typ string, data any) error {
	b := message(typ, data)
	s.sessions.mu.Lock()
	defer s.sessions.mu.Unlock()
	x := s.sessions.byID[c.P["sessionId"]]
	if x == nil {
		return errNotFound
	}
	if x.userID != c.User.ID && !c.User.Admin {
		return fail(403, "Forbidden")
	}
	for k := range x.socks {
		k.send(b)
	}
	c.W.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) report(c *Ctx, event string, b playReport) error {
	id := store.CleanID(b.ItemId)
	it := s.Store.Item(id)
	if it == nil {
		return errNotFound
	}
	now := time.Now()
	if x := s.sessions.touch(c); x != nil {
		s.sessions.mu.Lock()
		x.checkIn, x.item = now, id
		if b.PositionTicks == nil && event != "start" {
			b.PositionTicks = x.play.PositionTicks
		}
		x.play = b
		if event == "stop" {
			x.item, x.play = "", playReport{}
		}
		s.sessions.mu.Unlock()
	}
	s.hls.ping(b.PlaySessionId)
	if c.User.ID == "" {
		return c.NoContent()
	}
	_, err := s.Store.UpdateUserData(c.User.ID, id, func(d *store.UserData) {
		d.LastPlayed = now
		if event == "start" {
			d.PlayCount++
			return
		}
		if b.PositionTicks == nil || b.Failed {
			return
		}
		pos := *b.PositionTicks
		pct := float64(0)
		if it.Ticks > 0 {
			pct = float64(pos) * 100 / float64(it.Ticks)
		}
		switch {
		case it.Ticks > 0 && pct >= maxResumePct:
			d.Position, d.Played = 0, true
		case pct < minResumePct:
			d.Position = 0
		case it.Ticks < minResumeSeconds*1e7:
			d.Position = 0
			d.Played = d.Played || event == "stop"
		default:
			d.Position, d.Played = pos, false
		}
	})
	if err != nil {
		return err
	}
	if event == "stop" {
		s.hls.stop(b.PlaySessionId)
	}
	if event != "progress" {
		s.userDataChanged(c.User.ID, it)
	}
	return c.NoContent()
}

func (s *Server) userDataChanged(uid string, it *store.Item) {
	list := []M{s.userData(uid, it)}
	for _, id := range []string{it.SeasonID, it.SeriesID} {
		if p := s.Store.Item(id); p != nil {
			list = append(list, s.userData(uid, p))
		}
	}
	s.sessions.broadcast(uid, "UserDataChanged", M{"UserId": uid, "UserDataList": list})
}

func (s *Server) userDataRoutes() {
	add := s.router.add
	change := func(fn func(*Ctx, *store.UserData)) handler {
		return func(c *Ctx) error {
			uid, err := c.UserID()
			if err != nil {
				return err
			}
			it := s.item(c.ID("itemId"))
			if it == nil {
				return errNotFound
			}
			if _, err := s.Store.UpdateUserData(uid, it.ID, func(d *store.UserData) { fn(c, d) }); err != nil {
				return err
			}
			s.userDataChanged(uid, it)
			return c.JSON(s.userData(uid, it))
		}
	}
	played := func(on bool) handler {
		return func(c *Ctx) error {
			uid, err := c.UserID()
			if err != nil {
				return err
			}
			it := s.item(c.ID("itemId"))
			if it == nil {
				return errNotFound
			}
			at := time.Now()
			if t, err := time.Parse(time.RFC3339, c.Q("datePlayed")); err == nil {
				at = t
			}
			targets := []*store.Item{it}
			if it.IsFolder() {
				targets = s.leaves(it)
			}
			for _, t := range targets {
				if _, err := s.Store.UpdateUserData(uid, t.ID, func(d *store.UserData) {
					d.Played, d.Position = on, 0
					if on {
						d.PlayCount, d.LastPlayed = max(d.PlayCount, 1), at
					} else {
						d.PlayCount, d.LastPlayed = 0, time.Time{}
					}
				}); err != nil {
					return err
				}
			}
			s.userDataChanged(uid, it)
			return c.JSON(s.userData(uid, it))
		}
	}
	fav := func(on bool) handler { return change(func(_ *Ctx, d *store.UserData) { d.Favorite = on }) }
	rate := change(func(c *Ctx, d *store.UserData) { l := c.Bool("likes", false); d.Likes = &l })
	unrate := change(func(_ *Ctx, d *store.UserData) { d.Likes = nil })
	for _, p := range []struct{ now, old string }{{"/UserPlayedItems/{itemId}", "/Users/{userId}/PlayedItems/{itemId}"}} {
		for _, q := range []string{p.now, p.old} {
			add(user, "POST", q, played(true))
			add(user, "DELETE", q, played(false))
		}
	}
	for _, q := range []string{"/UserFavoriteItems/{itemId}", "/Users/{userId}/FavoriteItems/{itemId}"} {
		add(user, "POST", q, fav(true))
		add(user, "DELETE", q, fav(false))
	}
	for _, q := range []string{"/UserItems/{itemId}/Rating", "/Users/{userId}/Items/{itemId}/Rating"} {
		add(user, "POST", q, rate)
		add(user, "DELETE", q, unrate)
	}
	for _, q := range []string{"/UserItems/{itemId}/UserData", "/Users/{userId}/Items/{itemId}/UserData"} {
		add(user, "GET", q, func(c *Ctx) error {
			uid, err := c.UserID()
			if err != nil {
				return err
			}
			it := s.item(c.ID("itemId"))
			if it == nil {
				return errNotFound
			}
			return c.JSON(s.userData(uid, it))
		})
		add(user, "POST", q, func(c *Ctx) error {
			var b struct {
				PlaybackPositionTicks     *int64
				PlayCount                 *int
				IsFavorite, Played, Likes *bool
				LastPlayedDate            *time.Time
				Rating                    *float64
			}
			if err := c.Body(&b); err != nil {
				return err
			}
			return change(func(_ *Ctx, d *store.UserData) {
				if b.PlaybackPositionTicks != nil {
					d.Position = *b.PlaybackPositionTicks
				}
				if b.PlayCount != nil {
					d.PlayCount = *b.PlayCount
				}
				if b.IsFavorite != nil {
					d.Favorite = *b.IsFavorite
				}
				if b.Played != nil {
					d.Played = *b.Played
				}
				if b.Likes != nil {
					d.Likes = b.Likes
				}
				if b.LastPlayedDate != nil {
					d.LastPlayed = *b.LastPlayedDate
				}
				if b.Rating != nil {
					d.Rating = b.Rating
				}
			})(c)
		})
	}
}

// Playlists and collections are items whose children are listed explicitly.
func (s *Server) collectionRoutes() {
	add := s.router.add
	owned := func(c *Ctx, param, typ string) (*store.Item, error) {
		it := s.Store.Item(c.ID(param))
		if it == nil || it.Type != typ || !visible(it, c.User.ID) {
			return nil, errNotFound
		}
		return it, nil
	}
	create := func(typ, owner, name string, ids []string) (*store.Item, error) {
		if strings.TrimSpace(name) == "" {
			return nil, fail(400, "A name is required.")
		}
		parent := map[string]string{"Playlist": playlistsID, "BoxSet": boxsetsID}[typ]
		it := &store.Item{ID: store.NewID(), Type: typ, Name: name, SortName: strings.ToLower(name), ParentID: parent, OwnerID: owner, Created: time.Now(), Children: s.existing(ids)}
		return it, s.Store.PutItem(it)
	}
	add(user, "POST", "/Playlists", func(c *Ctx) error {
		var b struct {
			Name string
			Ids  []string
		}
		if err := c.Body(&b); err != nil {
			return err
		}
		if b.Name == "" {
			b.Name = c.Q("name")
		}
		it, err := create("Playlist", c.User.ID, b.Name, append(b.Ids, c.List("ids")...))
		if err != nil {
			return err
		}
		return c.JSON(M{"Id": it.ID})
	})
	add(admin, "POST", "/Collections", func(c *Ctx) error {
		it, err := create("BoxSet", "", c.Q("name"), c.List("ids"))
		if err != nil {
			return err
		}
		return c.JSON(M{"Id": it.ID})
	})
	add(user, "GET", "/Playlists/{playlistId}", func(c *Ctx) error {
		it, err := owned(c, "playlistId", "Playlist")
		if err != nil {
			return err
		}
		return c.JSON(M{"OpenAccess": false, "Shares": []M{}, "ItemIds": nonNil(it.Children)})
	})
	add(user, "POST", "/Playlists/{playlistId}", func(c *Ctx) error {
		it, err := owned(c, "playlistId", "Playlist")
		if err != nil {
			return err
		}
		var b struct {
			Name *string
			Ids  []string
		}
		if err := c.Body(&b); err != nil {
			return err
		}
		if b.Name != nil && *b.Name != "" {
			it.Name, it.SortName = *b.Name, strings.ToLower(*b.Name)
		}
		if b.Ids != nil {
			it.Children = s.existing(b.Ids)
		}
		if err := s.Store.PutItem(it); err != nil {
			return err
		}
		return c.NoContent()
	})
	add(user, "GET", "/Playlists/{playlistId}/Items", func(c *Ctx) error {
		it, err := owned(c, "playlistId", "Playlist")
		if err != nil {
			return err
		}
		uid, err := c.UserID()
		if err != nil {
			return err
		}
		kids := s.childrenOf(it, uid)
		out := s.dtos(c, uid, page(c, kids))
		for _, m := range out {
			m["PlaylistItemId"] = m["Id"]
		}
		return c.JSON(M{"Items": out, "TotalRecordCount": len(kids), "StartIndex": c.Int("startIndex", 0)})
	})
	add(user, "GET", "/Playlists/{playlistId}/Users", emptyList)
	add(user, "GET", "/Playlists/{playlistId}/Users/{userId}", func(c *Ctx) error {
		if _, err := owned(c, "playlistId", "Playlist"); err != nil {
			return err
		}
		return c.JSON(M{"UserId": c.User.ID, "CanEdit": true})
	})
	edit := func(param, typ, idsKey string, fn func(have, ids []string) []string) handler {
		return func(c *Ctx) error {
			it, err := owned(c, param, typ)
			if err != nil {
				return err
			}
			it.Children = fn(it.Children, c.List(idsKey))
			if err := s.Store.PutItem(it); err != nil {
				return err
			}
			return c.NoContent()
		}
	}
	plus := func(have, ids []string) []string {
		out := append([]string{}, have...)
		for _, id := range s.existing(ids) {
			if !contains(out, id) {
				out = append(out, id)
			}
		}
		return out
	}
	minus := func(have, ids []string) []string {
		gone := cleanSet(ids)
		out := []string{}
		for _, h := range have {
			if !gone[h] {
				out = append(out, h)
			}
		}
		return out
	}
	add(user, "POST", "/Playlists/{playlistId}/Items", edit("playlistId", "Playlist", "ids", plus))
	add(user, "DELETE", "/Playlists/{playlistId}/Items", edit("playlistId", "Playlist", "entryIds", minus))
	add(admin, "POST", "/Collections/{collectionId}/Items", edit("collectionId", "BoxSet", "ids", plus))
	add(admin, "DELETE", "/Collections/{collectionId}/Items", edit("collectionId", "BoxSet", "ids", minus))
	add(user, "POST", "/Playlists/{playlistId}/Items/{itemId}/Move/{newIndex}", func(c *Ctx) error {
		it, err := owned(c, "playlistId", "Playlist")
		if err != nil {
			return err
		}
		id := c.ID("itemId")
		if !contains(it.Children, id) {
			return errNotFound
		}
		rest := minus(it.Children, []string{id})
		var to int
		for _, r := range c.P["newIndex"] {
			if r < '0' || r > '9' || to > 1e6 {
				return fail(400, "Invalid index.")
			}
			to = to*10 + int(r-'0')
		}
		to = min(to, len(rest))
		it.Children = append(append(append([]string{}, rest[:to]...), id), rest[to:]...)
		if err := s.Store.PutItem(it); err != nil {
			return err
		}
		return c.NoContent()
	})
}

func contains(l []string, x string) bool {
	for _, y := range l {
		if x == y {
			return true
		}
	}
	return false
}

func (s *Server) existing(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if id = store.CleanID(id); s.Store.Item(id) != nil {
			out = append(out, id)
		}
	}
	return out
}
