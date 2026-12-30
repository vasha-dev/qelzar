package jellyfin

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vasha-dev/qelzar/internal/store"
)

const (
	authProvider = "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider"
	pwProvider   = "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider"
	pwRounds     = 310_000
)

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	k, err := pbkdf2.Key(sha256.New, pw, salt, pwRounds, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d$%s$%s", pwRounds, hex.EncodeToString(salt), hex.EncodeToString(k)), nil
}

func checkPassword(hash, pw string) bool {
	if hash == "" {
		return pw == ""
	}
	p := strings.Split(hash, "$")
	if len(p) != 3 {
		return false
	}
	n, _ := strconv.Atoi(p[0])
	salt, _ := hex.DecodeString(p[1])
	want, _ := hex.DecodeString(p[2])
	k, err := pbkdf2.Key(sha256.New, pw, salt, n, len(want))
	return err == nil && subtle.ConstantTimeCompare(k, want) == 1
}

// loginGuard slows down password guessing.
type loginGuard struct {
	mu    sync.Mutex
	fails map[string][]time.Time
}

func (g *loginGuard) blocked(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	var recent []time.Time
	for _, t := range g.fails[ip] {
		if time.Since(t) < 5*time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) == 0 {
		delete(g.fails, ip)
		return false
	}
	g.fails[ip] = recent
	return len(recent) >= 10
}

func (g *loginGuard) failed(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fails == nil {
		g.fails = map[string][]time.Time{}
	}
	g.fails[ip] = append(g.fails[ip], time.Now())
}

func defaultConfiguration() M {
	return M{"PlayDefaultAudioTrack": true, "SubtitleLanguagePreference": "", "DisplayMissingEpisodes": false, "GroupedFolders": []string{},
		"SubtitleMode": "Default", "DisplayCollectionsView": false, "EnableLocalPassword": false, "OrderedViews": []string{}, "LatestItemsExcludes": []string{},
		"MyMediaExcludes": []string{}, "HidePlayedInLatest": true, "RememberAudioSelections": true, "RememberSubtitleSelections": true,
		"EnableNextEpisodeAutoPlay": true, "CastReceiverId": "F007D354"}
}

func policy(u *store.User) M {
	m := M{"EnableCollectionManagement": u.Admin, "EnableSubtitleManagement": false, "EnableLyricManagement": false, "BlockedTags": []string{}, "AllowedTags": []string{},
		"EnableUserPreferenceAccess": true, "AccessSchedules": []M{}, "BlockUnratedItems": []string{}, "EnableRemoteControlOfOtherUsers": u.Admin,
		"EnableSharedDeviceControl": true, "EnableRemoteAccess": true, "EnableLiveTvManagement": false, "EnableLiveTvAccess": false, "EnableMediaPlayback": true,
		"EnableAudioPlaybackTranscoding": true, "EnableVideoPlaybackTranscoding": true, "EnablePlaybackRemuxing": true, "ForceRemoteSourceTranscoding": false,
		"EnableContentDeletionFromFolders": []string{}, "EnableContentDownloading": true, "EnableSyncTranscoding": true,
		"EnableMediaConversion": true, "EnabledDevices": []string{}, "EnableAllDevices": true, "EnabledChannels": []string{}, "EnableAllChannels": true,
		"EnabledFolders": []string{}, "EnableAllFolders": true, "InvalidLoginAttemptCount": 0, "LoginAttemptsBeforeLockout": -1, "MaxActiveSessions": 0,
		"EnablePublicSharing": true, "BlockedMediaFolders": []string{}, "BlockedChannels": []string{}, "RemoteClientBitrateLimit": 0,
		"AuthenticationProviderId": authProvider, "PasswordResetProviderId": pwProvider, "SyncPlayAccess": "None"}
	m["IsAdministrator"], m["IsHidden"], m["IsDisabled"], m["EnableContentDeletion"] = u.Admin, u.Hidden, u.Disabled, u.Admin
	return m
}

func (s *Server) userDTO(u *store.User) M {
	conf := defaultConfiguration()
	for k, v := range u.Configuration {
		conf[k] = v
	}
	m := M{"Name": u.Name, "ServerId": s.ID, "Id": u.ID, "HasPassword": u.PasswordHash != "", "HasConfiguredPassword": u.PasswordHash != "",
		"HasConfiguredEasyPassword": false, "EnableAutoLogin": false, "Configuration": conf, "Policy": policy(u)}
	if !u.LastLogin.IsZero() {
		m["LastLoginDate"] = date(u.LastLogin)
	}
	if !u.LastActivity.IsZero() {
		m["LastActivityDate"] = date(u.LastActivity)
	}
	return m
}

// CreateUser adds a user; names are unique without regard to case.
func (s *Server) CreateUser(name, pw string, isAdmin bool) (*store.User, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fail(400, "Give the user a name.")
	}
	if s.Store.UserByName(name) != nil {
		return nil, fail(409, "There is already a user with that name.")
	}
	u := &store.User{ID: store.NewID(), Name: name, Admin: isAdmin, Created: time.Now()}
	if pw != "" {
		h, err := hashPassword(pw)
		if err != nil {
			return nil, err
		}
		u.PasswordHash = h
	}
	return u, s.Store.PutUser(u)
}

// CreateFirstUser makes (or replaces, until setup ends) the administrator.
func (s *Server) CreateFirstUser(name, pw string) error {
	if len(pw) < 4 {
		return fail(400, "Choose a password of at least 4 characters.")
	}
	for _, u := range s.Store.Users() {
		if err := s.Store.DeleteUser(u.ID); err != nil {
			return err
		}
	}
	_, err := s.CreateUser(name, pw, true)
	return err
}

// Login issues a token for the device making the request.
func (s *Server) issue(c *Ctx, u *store.User) error {
	now := time.Now()
	for _, t := range s.Store.Tokens() {
		if t.UserID == u.ID && t.DeviceID == c.Info.DeviceID && t.Client == c.Info.Client && c.Info.DeviceID != "" {
			if err := s.Store.DeleteToken(t.Token); err != nil {
				return err
			}
		}
	}
	t := &store.Token{Token: store.NewID(), UserID: u.ID, DeviceID: c.Info.DeviceID, Device: c.Info.Device, Client: c.Info.Client, Version: c.Info.Version, Created: now, LastSeen: now}
	if t.DeviceID == "" {
		t.DeviceID = t.Token
	}
	u.LastLogin, u.LastActivity = now, now
	if err := s.Store.PutToken(t); err != nil {
		return err
	}
	if err := s.Store.PutUser(u); err != nil {
		return err
	}
	c.Tok, c.User = t, u
	ss := s.sessions.touch(c)
	return c.JSON(M{"User": s.userDTO(u), "SessionInfo": s.sessions.dto(ss, u.ID), "AccessToken": t.Token, "ServerId": s.ID})
}

func (s *Server) userRoutes() {
	add := s.router.add
	add(public, "POST", "/Users/AuthenticateByName", func(c *Ctx) error {
		var b struct{ Username, Pw, Password string }
		if err := c.Body(&b); err != nil {
			return err
		}
		if s.login.blocked(c.RemoteIP()) {
			return fail(429, "Too many failed logins. Wait five minutes.")
		}
		u := s.Store.UserByName(b.Username)
		if u == nil || u.Disabled || !checkPassword(u.PasswordHash, b.Pw) {
			s.login.failed(c.RemoteIP())
			return fail(401, "Invalid username or password.")
		}
		return s.issue(c, u)
	})
	add(public, "POST", "/Users/AuthenticateWithQuickConnect", func(c *Ctx) error {
		var b struct{ Secret string }
		if err := c.Body(&b); err != nil {
			return err
		}
		u := s.Store.User(s.quick.redeem(b.Secret))
		if u == nil || u.Disabled {
			return fail(401, "Unauthorized")
		}
		return s.issue(c, u)
	})
	add(user, "GET", "/Users/Me", func(c *Ctx) error {
		if c.User.ID == "" {
			return fail(400, "API keys have no user.")
		}
		return c.JSON(s.userDTO(c.User))
	})
	add(public, "GET", "/Users/Public", func(c *Ctx) error {
		out := []M{}
		if s.Store.Setting("public_users") == "1" {
			for _, u := range s.Store.Users() {
				if !u.Hidden && !u.Disabled {
					out = append(out, M{"Name": u.Name, "ServerId": s.ID, "Id": u.ID, "HasPassword": u.PasswordHash != "", "HasConfiguredPassword": u.PasswordHash != "", "HasConfiguredEasyPassword": false})
				}
			}
		}
		return c.JSON(out)
	})
	add(user, "GET", "/Users", func(c *Ctx) error {
		out := []M{}
		us := s.Store.Users()
		sort.Slice(us, func(i, j int) bool { return us[i].Name < us[j].Name })
		for _, u := range us {
			if c.User.Admin || u.ID == c.User.ID {
				out = append(out, s.userDTO(u))
			}
		}
		return c.JSON(out)
	})
	add(user, "GET", "/Users/{userId}", func(c *Ctx) error {
		id, err := c.UserID()
		if err != nil {
			return err
		}
		return c.JSON(s.userDTO(s.Store.User(id)))
	})
	add(admin, "POST", "/Users/New", func(c *Ctx) error {
		var b struct{ Name, Password string }
		if err := c.Body(&b); err != nil {
			return err
		}
		u, err := s.CreateUser(b.Name, b.Password, false)
		if err != nil {
			return err
		}
		return c.JSON(s.userDTO(u))
	})
	add(admin, "DELETE", "/Users/{userId}", func(c *Ctx) error {
		if err := s.RemoveUser(c.ID("userId")); err != nil {
			return err
		}
		return c.NoContent()
	})
	rename := func(c *Ctx) error {
		id, err := c.UserID()
		if err != nil {
			return err
		}
		u := s.Store.User(id)
		var b struct{ Name string }
		if err := c.Body(&b); err != nil {
			return err
		}
		if o := s.Store.UserByName(b.Name); o != nil && o.ID != u.ID {
			return fail(409, "There is already a user with that name.")
		}
		if b.Name = strings.TrimSpace(b.Name); b.Name != "" {
			u.Name = b.Name
		}
		if err := s.Store.PutUser(u); err != nil {
			return err
		}
		return c.NoContent()
	}
	add(user, "POST", "/Users", rename)
	add(user, "POST", "/Users/{userId}", rename)
	configure := func(c *Ctx) error {
		id, err := c.UserID()
		if err != nil {
			return err
		}
		u := s.Store.User(id)
		var b M
		if err := c.Body(&b); err != nil {
			return err
		}
		u.Configuration = b
		if err := s.Store.PutUser(u); err != nil {
			return err
		}
		return c.NoContent()
	}
	add(user, "POST", "/Users/Configuration", configure)
	add(user, "POST", "/Users/{userId}/Configuration", configure)
	add(admin, "POST", "/Users/{userId}/Policy", func(c *Ctx) error {
		id, err := c.UserID()
		if err != nil {
			return err
		}
		u := s.Store.User(id)
		var b struct{ IsAdministrator, IsHidden, IsDisabled bool }
		if err := c.Body(&b); err != nil {
			return err
		}
		if u.Admin && (!b.IsAdministrator || b.IsDisabled) && s.lastAdmin(u.ID) {
			return fail(403, "At least one administrator is needed.")
		}
		u.Admin, u.Hidden, u.Disabled = b.IsAdministrator, b.IsHidden, b.IsDisabled
		if err := s.Store.PutUser(u); err != nil {
			return err
		}
		return c.NoContent()
	})
	password := func(c *Ctx) error {
		id, err := c.UserID()
		if err != nil {
			return err
		}
		var b struct {
			CurrentPw, NewPw string
			ResetPassword    bool
		}
		if err := c.Body(&b); err != nil {
			return err
		}
		u := s.Store.User(id)
		if (id == c.User.ID || !c.User.Admin) && !checkPassword(u.PasswordHash, b.CurrentPw) {
			return fail(403, "The current password is wrong.")
		}
		if err := s.SetPassword(u, b.NewPw); err != nil {
			return err
		}
		// Changing a password signs out every other device.
		for _, t := range s.Store.Tokens() {
			if t.UserID == id && t.Token != c.Info.Token {
				if err := s.Store.DeleteToken(t.Token); err != nil {
					return err
				}
			}
		}
		return c.NoContent()
	}
	add(user, "POST", "/Users/Password", password)
	add(user, "POST", "/Users/{userId}/Password", password)
	add(public, "POST", "/Users/ForgotPassword", func(c *Ctx) error { return c.JSON(M{"Action": "ContactAdmin"}) })

	// Quick Connect
	add(public, "GET", "/QuickConnect/Enabled", func(c *Ctx) error { return c.JSON(true) })
	add(public, "POST", "/QuickConnect/Initiate", func(c *Ctx) error {
		if c.Info.DeviceID == "" || c.Info.Client == "" {
			return fail(400, "Client and device details are required.")
		}
		return c.JSON(s.quick.start(c.Info).dto())
	})
	add(public, "GET", "/QuickConnect/Connect", func(c *Ctx) error {
		q := s.quick.get(c.Q("secret"))
		if q == nil {
			return errNotFound
		}
		return c.JSON(q.dto())
	})
	add(user, "POST", "/QuickConnect/Authorize", func(c *Ctx) error {
		id, err := c.UserID()
		if err != nil {
			return err
		}
		if !s.quick.approve(c.Q("code"), id) {
			return errNotFound
		}
		return c.JSON(true)
	})

	// API keys and devices
	add(admin, "GET", "/Auth/Keys", func(c *Ctx) error {
		out := []M{}
		for _, t := range s.Store.Tokens() {
			if t.APIKey {
				out = append(out, M{"AccessToken": t.Token, "AppName": t.Client, "DateCreated": date(t.Created), "IsActive": true, "UserId": strings.Repeat("0", 32)})
			}
		}
		return c.JSON(M{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
	})
	add(admin, "POST", "/Auth/Keys", func(c *Ctx) error {
		if err := s.Store.PutToken(&store.Token{Token: store.NewID(), Client: c.Q("app"), APIKey: true, Created: time.Now()}); err != nil {
			return err
		}
		return c.NoContent()
	})
	add(admin, "DELETE", "/Auth/Keys/{key}", func(c *Ctx) error {
		if err := s.Store.DeleteToken(c.P["key"]); err != nil {
			return err
		}
		return c.NoContent()
	})
	device := func(t *store.Token) M {
		m := M{"Name": t.Device, "Id": t.DeviceID, "AppName": t.Client, "AppVersion": t.Version, "LastUserId": t.UserID, "DateLastActivity": date(t.LastSeen),
			"Capabilities": M{"PlayableMediaTypes": []string{}, "SupportedCommands": []string{}, "SupportsMediaControl": false, "SupportsPersistentIdentifier": true}}
		if u := s.Store.User(t.UserID); u != nil {
			m["LastUserName"] = u.Name
		}
		return m
	}
	add(admin, "GET", "/Devices", func(c *Ctx) error {
		out := []M{}
		for _, t := range s.Store.Tokens() {
			if !t.APIKey {
				out = append(out, device(t))
			}
		}
		return c.JSON(M{"Items": out, "TotalRecordCount": len(out), "StartIndex": 0})
	})
	add(admin, "GET", "/Devices/Info", func(c *Ctx) error {
		for _, t := range s.Store.Tokens() {
			if t.DeviceID == c.Q("id") {
				return c.JSON(device(t))
			}
		}
		return errNotFound
	})
	add(admin, "GET", "/Devices/Options", func(c *Ctx) error { return c.JSON(M{"Id": 0, "DeviceId": c.Q("id")}) })
	add(admin, "DELETE", "/Devices", func(c *Ctx) error {
		for _, t := range s.Store.Tokens() {
			if t.DeviceID == c.Q("id") {
				if err := s.Store.DeleteToken(t.Token); err != nil {
					return err
				}
			}
		}
		return c.NoContent()
	})

	// Display preferences are stored per user and client.
	add(user, "GET", "/DisplayPreferences/{displayPreferencesId}", func(c *Ctx) error {
		uid, err := c.UserID()
		if err != nil {
			return err
		}
		id := c.P["displayPreferencesId"]
		p := M{"Id": store.HashID("prefs", id), "SortBy": "SortName", "RememberIndexing": false, "PrimaryImageHeight": 250, "PrimaryImageWidth": 250,
			"CustomPrefs":     M{"chromecastVersion": "stable", "skipForwardLength": "30000", "skipBackLength": "10000", "enableNextVideoInfoOverlay": "False", "tvhome": nil, "dashboardTheme": nil},
			"ScrollDirection": "Horizontal", "ShowBackdrop": true, "RememberSorting": false, "SortOrder": "Ascending", "ShowSidebar": false, "Client": c.Q("client")}
		var saved M
		if s.Store.GetDoc("prefs", uid+"|"+strings.ToLower(id)+"|"+strings.ToLower(c.Q("client")), &saved) == nil {
			for k, v := range saved {
				if v != nil {
					p[k] = v
				}
			}
		}
		return c.JSON(p)
	})
	add(user, "POST", "/DisplayPreferences/{displayPreferencesId}", func(c *Ctx) error {
		uid, err := c.UserID()
		if err != nil {
			return err
		}
		var b M
		if err := c.Body(&b); err != nil {
			return err
		}
		if err := s.Store.PutDoc("prefs", uid+"|"+strings.ToLower(c.P["displayPreferencesId"])+"|"+strings.ToLower(c.Q("client")), b); err != nil {
			return err
		}
		return c.NoContent()
	})
}

func (s *Server) SetPassword(u *store.User, pw string) error {
	if u.Admin && len(pw) < 4 {
		return fail(400, "Administrators need a password of at least 4 characters.")
	}
	u.PasswordHash = ""
	if pw != "" {
		h, err := hashPassword(pw)
		if err != nil {
			return err
		}
		u.PasswordHash = h
	}
	return s.Store.PutUser(u)
}

func (s *Server) lastAdmin(id string) bool {
	for _, u := range s.Store.Users() {
		if u.Admin && !u.Disabled && u.ID != id {
			return false
		}
	}
	return true
}

func (s *Server) RemoveUser(id string) error {
	u := s.Store.User(id)
	if u == nil {
		return errNotFound
	}
	if u.Admin && s.lastAdmin(id) {
		return fail(403, "At least one administrator is needed.")
	}
	return s.Store.DeleteUser(id)
}

// quickConnect lets a device sign in by having its code approved elsewhere.
type quickConnect struct {
	mu   sync.Mutex
	open map[string]*quickEntry
}

type quickEntry struct {
	secret, code, userID string
	info                 clientInfo
	at                   time.Time
}

func (q *quickEntry) dto() M {
	return M{"Authenticated": q.userID != "", "Secret": q.secret, "Code": q.code, "DeviceId": q.info.DeviceID, "DeviceName": q.info.Device,
		"AppName": q.info.Client, "AppVersion": q.info.Version, "DateAdded": date(q.at)}
}

func (q *quickConnect) start(i clientInfo) *quickEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.open == nil {
		q.open = map[string]*quickEntry{}
	}
	for k, e := range q.open {
		if time.Since(e.at) > 10*time.Minute {
			delete(q.open, k)
		}
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000))
	e := &quickEntry{secret: strings.ToUpper(store.NewID() + store.NewID()), code: fmt.Sprintf("%06d", n.Int64()), info: i, at: time.Now()}
	q.open[e.secret] = e
	c := *e
	return &c
}

func (q *quickConnect) get(secret string) *quickEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	if e := q.open[secret]; e != nil && time.Since(e.at) < 10*time.Minute {
		c := *e
		return &c
	}
	return nil
}

func (q *quickConnect) approve(code, uid string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.open {
		if e.code == strings.ReplaceAll(code, " ", "") && time.Since(e.at) < 10*time.Minute && uid != "" {
			e.userID = uid
			return true
		}
	}
	return false
}

func (q *quickConnect) redeem(secret string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.open[secret]
	if e == nil || e.userID == "" || time.Since(e.at) > 10*time.Minute {
		return ""
	}
	delete(q.open, secret)
	return e.userID
}
