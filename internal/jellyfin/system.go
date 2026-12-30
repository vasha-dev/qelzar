package jellyfin

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/proc"
	"github.com/vasha-dev/qelzar/internal/store"
)

// APIVersion is the Jellyfin release whose API is implemented. Clients use it
// to decide which features to offer.
const APIVersion = "12.4.0"

type Server struct {
	Store    *store.Store
	Lib      *library.Library
	Log      *slog.Logger
	ID       string
	CacheDir string
	Port     int
	// Restart is called when an administrator asks for a restart or shutdown.
	Restart func()

	ctx      context.Context
	router   Router
	idxMu    sync.Mutex
	index    *index
	sessions sessions
	quick    quickConnect
	hls      transcoder
	images   imageCache
	login    loginGuard
}

func (s *Server) Init(ctx context.Context) error {
	s.ctx = ctx
	if s.ID = s.Store.Setting("server_id"); s.ID == "" {
		s.ID = store.NewID()
		if err := s.Store.SetSetting("server_id", s.ID); err != nil {
			return err
		}
	}
	s.sessions.s = s
	s.hls.init(s)
	s.images.init(s)
	s.systemRoutes()
	s.userRoutes()
	s.itemRoutes()
	s.sessionRoutes()
	s.playbackRoutes()
	s.imageRoutes()
	go s.sessions.expire(ctx)
	return nil
}

// Handler serves the Jellyfin API and passes everything else to next.
func (s *Server) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Browser clients hosted elsewhere need CORS; logins use tokens, not cookies.
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", r.Header.Get("Access-Control-Request-Headers"))
			h.Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !s.serve(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

// UserFor returns the user behind a request, for use by qelzar's own API.
func (s *Server) UserFor(r *http.Request) *store.User {
	c := &Ctx{R: r, S: s, q: r.URL.Query()}
	c.authenticate()
	if c.User == nil || c.User.Disabled {
		return nil
	}
	return c.User
}

func (s *Server) SetupDone() bool { return s.Store.Setting("setup_done") == "1" }

func (s *Server) Name() string {
	if n := s.Store.Setting("server_name"); n != "" {
		return n
	}
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return "qelzar"
}

func (s *Server) publicInfo(c *Ctx) M {
	return M{"LocalAddress": c.BaseURL(), "ServerName": s.Name(), "Version": APIVersion, "ProductName": "Jellyfin Server",
		"OperatingSystem": "", "Id": s.ID, "StartupWizardCompleted": s.SetupDone()}
}

// unlessSetUp guards the setup routes: open until setup ends, then for administrators.
func (s *Server) unlessSetUp(h handler) handler {
	return func(c *Ctx) error {
		if s.SetupDone() && (c.User == nil || !c.User.Admin) {
			return fail(401, "Unauthorized")
		}
		return h(c)
	}
}

func (s *Server) systemRoutes() {
	add := s.router.add
	add(public, "GET", "/System/Info/Public", func(c *Ctx) error { return c.JSON(s.publicInfo(c)) })
	add(public, "GET POST", "/System/Ping", func(c *Ctx) error { return c.JSON("Jellyfin Server") })
	add(user, "GET", "/System/Info", func(c *Ctx) error {
		m := s.publicInfo(c)
		for k, v := range (M{"OperatingSystemDisplayName": runtime.GOOS, "HasPendingRestart": false, "IsShuttingDown": false, "SupportsLibraryMonitor": true,
			"WebSocketPortNumber": s.Port, "CompletedInstallations": []M{}, "CanSelfRestart": true, "CanLaunchWebBrowser": false,
			"ProgramDataPath": s.Store.Dir, "CachePath": s.CacheDir, "WebPath": "", "LogPath": "", "ItemsByNamePath": s.Store.Dir, "InternalMetadataPath": s.Store.Dir, "TranscodingTempPath": s.hls.dir, "CastReceiverApplications": castApps,
			"HasUpdateAvailable": false, "EncoderLocation": "System", "SystemArchitecture": "X64"}) {
			m[k] = v
		}
		return c.JSON(m)
	})
	add(user, "GET", "/System/Endpoint", func(c *Ctx) error {
		ip := c.RemoteIP()
		return c.JSON(M{"IsLocal": isLoopback(ip), "IsInNetwork": isPrivate(ip)})
	})
	add(admin, "POST", "/System/Restart", func(c *Ctx) error { go s.Restart(); return c.NoContent() })
	add(admin, "POST", "/System/Shutdown", func(c *Ctx) error { go s.Restart(); return c.NoContent() })
	add(admin, "GET", "/System/Info/Storage", func(c *Ctx) error {
		f := func(p string) M {
			free, used := diskSpace(p)
			return M{"Path": p, "FreeSpace": free, "UsedSpace": used, "StorageType": "Fixed", "DeviceId": "/"}
		}
		libs := []M{}
		for _, l := range s.libraries() {
			fs := []M{}
			for _, p := range l.Paths {
				fs = append(fs, f(p))
			}
			libs = append(libs, M{"Id": l.ID, "Name": l.Name, "Folders": fs})
		}
		d := f(s.Store.Dir)
		return c.JSON(M{"ProgramDataFolder": d, "WebFolder": d, "ImageCacheFolder": f(s.CacheDir), "CacheFolder": f(s.CacheDir), "LogFolder": d,
			"InternalMetadataFolder": d, "TranscodingTempFolder": f(s.CacheDir), "Libraries": libs})
	})
	add(admin, "GET", "/System/Logs", emptyList)
	add(admin, "GET", "/System/ActivityLog/Entries", emptyResult)
	add(user, "GET", "/GetUtcTime", func(c *Ctx) error {
		n := date(time.Now())
		return c.JSON(M{"RequestReceptionTime": n, "ResponseTransmissionTime": n})
	})
	add(public, "GET", "/Branding/Configuration", func(c *Ctx) error {
		return c.JSON(M{"SplashscreenEnabled": false, "CustomCss": s.Store.Setting("custom_css"), "LoginDisclaimer": s.Store.Setting("login_text")})
	})
	for _, p := range []string{"/Branding/Css", "/Branding/Css.css"} {
		add(public, "GET", p, func(c *Ctx) error {
			c.W.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, err := c.W.Write([]byte(s.Store.Setting("custom_css")))
			return err
		})
	}

	// Setup
	add(public, "GET", "/Startup/Configuration", s.unlessSetUp(func(c *Ctx) error {
		return c.JSON(M{"ServerName": s.Name(), "UICulture": "en-US", "MetadataCountryCode": "US", "PreferredMetadataLanguage": "en"})
	}))
	add(public, "POST", "/Startup/Configuration", s.unlessSetUp(func(c *Ctx) error {
		var b struct{ ServerName string }
		if err := c.Body(&b); err != nil {
			return err
		}
		if b.ServerName != "" {
			if err := s.Store.SetSetting("server_name", b.ServerName); err != nil {
				return err
			}
		}
		return c.NoContent()
	}))
	first := s.unlessSetUp(func(c *Ctx) error {
		n := "admin"
		if us := s.Store.Users(); len(us) > 0 {
			n = us[0].Name
		}
		return c.JSON(M{"Name": n})
	})
	add(public, "GET", "/Startup/User", first)
	add(public, "GET", "/Startup/FirstUser", first)
	add(public, "POST", "/Startup/User", s.unlessSetUp(func(c *Ctx) error {
		var b struct{ Name, Password string }
		if err := c.Body(&b); err != nil {
			return err
		}
		if s.SetupDone() {
			return fail(400, "Setup is already complete.")
		}
		if err := s.CreateFirstUser(b.Name, b.Password); err != nil {
			return err
		}
		return c.NoContent()
	}))
	add(public, "POST", "/Startup/RemoteAccess", s.unlessSetUp((*Ctx).NoContent))
	add(public, "POST", "/Startup/Complete", s.unlessSetUp(func(c *Ctx) error {
		if len(s.Store.Users()) == 0 {
			return fail(400, "Create a user first.")
		}
		if err := s.Store.SetSetting("setup_done", "1"); err != nil {
			return err
		}
		return c.NoContent()
	}))

	// Libraries
	add(public, "GET", "/Library/VirtualFolders", s.unlessSetUp(s.virtualFolders))
	add(public, "POST", "/Library/VirtualFolders", s.unlessSetUp(s.addVirtualFolder))
	add(public, "DELETE", "/Library/VirtualFolders", s.unlessSetUp(func(c *Ctx) error {
		l := s.libraryByName(c.Q("name"))
		if l == nil {
			return errNotFound
		}
		if err := s.Store.DeleteLibrary(l.ID); err != nil {
			return err
		}
		return c.NoContent()
	}))
	add(admin, "POST", "/Library/VirtualFolders/Name", func(c *Ctx) error {
		l := s.libraryByName(c.Q("name"))
		if l == nil {
			return errNotFound
		}
		if n := strings.TrimSpace(c.Q("newName")); n != "" {
			l.Name = n
		}
		if err := s.Store.PutLibrary(l); err != nil {
			return err
		}
		return c.NoContent()
	})
	add(admin, "POST", "/Library/VirtualFolders/Paths", func(c *Ctx) error {
		var b struct {
			Name, Path string
			PathInfo   struct{ Path string }
		}
		if err := c.Body(&b); err != nil {
			return err
		}
		l := s.libraryByName(b.Name)
		if l == nil {
			return errNotFound
		}
		if b.Path == "" {
			b.Path = b.PathInfo.Path
		}
		if err := CheckFolder(b.Path); err != nil {
			return err
		}
		l.Paths = append(l.Paths, filepath.Clean(b.Path))
		if err := s.Store.PutLibrary(l); err != nil {
			return err
		}
		s.Lib.Kick()
		return c.NoContent()
	})
	add(admin, "DELETE", "/Library/VirtualFolders/Paths", func(c *Ctx) error {
		l := s.libraryByName(c.Q("name"))
		if l == nil {
			return errNotFound
		}
		var keep []string
		for _, p := range l.Paths {
			if p != filepath.Clean(c.Q("path")) {
				keep = append(keep, p)
			}
		}
		l.Paths = keep
		if err := s.Store.PutLibrary(l); err != nil {
			return err
		}
		s.Lib.Kick()
		return c.NoContent()
	})
	add(admin, "POST", "/Library/VirtualFolders/LibraryOptions", (*Ctx).NoContent)
	add(admin, "POST", "/Library/Refresh", func(c *Ctx) error { s.Lib.Kick(); return c.NoContent() })
	for _, p := range []string{"Media/Updated", "Movies/Added", "Movies/Updated", "Series/Added", "Series/Updated"} {
		add(user, "POST", "/Library/"+p, func(c *Ctx) error { s.Lib.Kick(); return c.NoContent() })
	}
	add(user, "GET", "/Library/MediaFolders", s.getViews)
	add(admin, "GET", "/Library/PhysicalPaths", func(c *Ctx) error {
		out := []string{}
		for _, l := range s.libraries() {
			out = append(out, l.Paths...)
		}
		return c.JSON(out)
	})
	add(public, "GET", "/Libraries/AvailableOptions", s.unlessSetUp(func(c *Ctx) error {
		return c.JSON(M{"MetadataSavers": []M{}, "MetadataReaders": []M{}, "SubtitleFetchers": []M{}, "LyricFetchers": []M{}, "MediaSegmentProviders": []M{}, "TypeOptions": []M{}})
	}))

	// Folder picker
	add(public, "GET", "/Environment/DirectoryContents", s.unlessSetUp(func(c *Ctx) error {
		ents, err := os.ReadDir(c.Q("path"))
		if err != nil {
			return errNotFound
		}
		out := []M{}
		for _, e := range ents {
			dir := e.IsDir()
			if e.Type()&os.ModeSymlink != 0 {
				if fi, err := os.Stat(filepath.Join(c.Q("path"), e.Name())); err == nil {
					dir = fi.IsDir()
				}
			}
			if proc.Hidden(e) || (dir && !c.Bool("includeDirectories", false)) || (!dir && !c.Bool("includeFiles", false)) {
				continue
			}
			t := "File"
			if dir {
				t = "Directory"
			}
			out = append(out, M{"Name": e.Name(), "Path": filepath.Join(c.Q("path"), e.Name()), "Type": t})
		}
		return c.JSON(out)
	}))
	add(public, "GET", "/Environment/Drives", s.unlessSetUp(func(c *Ctx) error {
		out := []M{}
		for _, d := range proc.Drives() {
			out = append(out, M{"Name": d, "Path": d, "Type": "Directory"})
		}
		return c.JSON(out)
	}))
	add(public, "GET", "/Environment/ParentPath", s.unlessSetUp(func(c *Ctx) error { return c.JSON(filepath.Dir(c.Q("path"))) }))
	add(public, "GET", "/Environment/DefaultDirectoryBrowser", s.unlessSetUp(func(c *Ctx) error { return c.JSON(M{"Path": proc.Drives()[0]}) }))
	add(public, "POST", "/Environment/ValidatePath", s.unlessSetUp(func(c *Ctx) error {
		var b struct{ Path string }
		if err := c.Body(&b); err != nil {
			return err
		}
		if _, err := os.Stat(b.Path); err != nil {
			return errNotFound
		}
		return c.NoContent()
	}))

	// Localisation
	add(public, "GET", "/Localization/Options", func(c *Ctx) error { return c.JSON([]M{{"Name": "English", "Value": "en-US"}}) })
	add(public, "GET", "/Localization/Cultures", func(c *Ctx) error { return c.JSON(cultures()) })
	add(public, "GET", "/Localization/Countries", func(c *Ctx) error { return c.JSON(countries()) })
	add(user, "GET", "/Localization/ParentalRatings", func(c *Ctx) error {
		out := []M{{"Name": "Unrated"}}
		for _, r := range []struct {
			n string
			v int
		}{{"G", 0}, {"TV-Y", 0}, {"TV-G", 0}, {"PG", 10}, {"TV-PG", 10}, {"PG-13", 13}, {"TV-14", 14}, {"R", 17}, {"TV-MA", 17}, {"NC-17", 17}} {
			out = append(out, M{"Name": r.n, "Value": r.v, "RatingScore": M{"score": r.v, "subScore": 0}})
		}
		return c.JSON(out)
	})

	// Server settings that official clients read
	add(user, "GET", "/System/Configuration", func(c *Ctx) error { return c.JSON(s.configuration()) })
	add(admin, "POST", "/System/Configuration", func(c *Ctx) error {
		var b struct{ ServerName string }
		if err := c.Body(&b); err != nil {
			return err
		}
		if err := s.Store.SetSetting("server_name", b.ServerName); err != nil {
			return err
		}
		return c.NoContent()
	})
	add(user, "GET", "/System/Configuration/{key}", func(c *Ctx) error {
		var v any
		if err := s.Store.GetDoc("config", strings.ToLower(c.P["key"]), &v); err == nil {
			return c.JSON(v)
		}
		return c.JSON(s.configSection(strings.ToLower(c.P["key"])))
	})
	add(admin, "POST", "/System/Configuration/{key}", func(c *Ctx) error {
		var v any
		if err := c.Body(&v); err != nil {
			return err
		}
		if err := s.Store.PutDoc("config", strings.ToLower(c.P["key"]), v); err != nil {
			return err
		}
		return c.NoContent()
	})
	add(admin, "GET", "/System/Configuration/MetadataOptions/Default", func(c *Ctx) error { return c.JSON(M{}) })
	add(user, "GET", "/ScheduledTasks", func(c *Ctx) error { return c.JSON([]M{s.scanTask()}) })
	add(user, "GET", "/ScheduledTasks/{taskId}", func(c *Ctx) error { return c.JSON(s.scanTask()) })
	add(admin, "POST", "/ScheduledTasks/Running/{taskId}", func(c *Ctx) error { s.Lib.Kick(); return c.NoContent() })
	add(admin, "DELETE", "/ScheduledTasks/Running/{taskId}", (*Ctx).NoContent)

	// Features qelzar does not have, answered so that clients hide them
	for _, p := range []string{"/Plugins", "/Packages", "/Repositories", "/web/ConfigurationPages", "/SyncPlay/List", "/Channels/Features",
		"/FallbackFont/Fonts", "/Auth/PasswordResetProviders", "/Backup", "/LiveTv/TunerHosts/Types"} {
		add(user, "GET", p, emptyList)
	}
	for _, p := range []string{"/Channels", "/Channels/Items/Latest", "/Artists", "/Artists/AlbumArtists", "/MusicGenres", "/Trailers",
		"/LiveTv/Channels", "/LiveTv/Programs", "/LiveTv/Programs/Recommended", "/LiveTv/Recordings", "/LiveTv/Recordings/Folders",
		"/LiveTv/Timers", "/LiveTv/SeriesTimers", "/MediaSegments/{itemId}", "/Videos/{itemId}/AdditionalParts"} {
		add(user, "GET", p, emptyResult)
	}
	add(user, "POST", "/LiveTv/Programs", emptyResult)
	add(user, "GET", "/LiveTv/Info", func(c *Ctx) error {
		return c.JSON(M{"Services": []M{}, "IsEnabled": false, "EnabledUsers": []string{}})
	})
	add(user, "GET", "/LiveTv/GuideInfo", func(c *Ctx) error { return c.JSON(M{"StartDate": zeroDate, "EndDate": zeroDate}) })
	add(user, "GET", "/Auth/Providers", func(c *Ctx) error { return c.JSON([]M{{"Name": "Default", "Id": authProvider}}) })
	add(user, "POST", "/ClientLog/Document", func(c *Ctx) error { return c.JSON(M{"FileName": "discarded"}) })
}

var castApps = []M{{"Id": "F007D354", "Name": "Stable"}, {"Id": "6F511C87", "Name": "Unstable"}}

func (s *Server) scanTask() M {
	busy, last := s.Lib.Scanning()
	m := M{"Name": "Scan Media Library", "State": "Idle", "Id": store.HashID("task", "scan"), "Triggers": []M{}, "Description": "Looks for new and changed files.",
		"Category": "Library", "IsHidden": false, "Key": "RefreshLibrary"}
	if busy {
		m["State"], m["CurrentProgressPercentage"] = "Running", 50
	}
	if !last.IsZero() {
		m["LastExecutionResult"] = M{"StartTimeUtc": date(last), "EndTimeUtc": date(last), "Status": "Completed", "Name": "Scan Media Library", "Key": "RefreshLibrary", "Id": store.HashID("task", "scan")}
	}
	return m
}

func (s *Server) libraryByName(n string) *store.Library {
	for _, l := range s.Store.Libraries() {
		if strings.EqualFold(l.Name, n) {
			return l
		}
	}
	return nil
}

func (s *Server) virtualFolders(c *Ctx) error {
	out := []M{}
	for _, l := range s.libraries() {
		out = append(out, M{"Name": l.Name, "Locations": l.Paths, "CollectionType": s.collectionType(l.ID), "ItemId": l.ID, "RefreshStatus": "Idle",
			"LibraryOptions": libraryOptions(l)})
	}
	return c.JSON(out)
}

var fullPathHint = map[bool]string{true: `Use a full folder path, such as D:\Films.`, false: "Use a full folder path, starting with /."}[runtime.GOOS == "windows"]

// CheckFolder makes sure a path is an existing absolute folder.
func CheckFolder(p string) error {
	if !filepath.IsAbs(p) {
		return fail(400, fullPathHint)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return fail(400, "Cannot open folder: "+err.Error())
	}
	if !fi.IsDir() {
		return fail(400, p+" is not a folder.")
	}
	return nil
}

// AddLibrary creates a library and starts scanning it.
func (s *Server) AddLibrary(name, typ string, paths []string) (*store.Library, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fail(400, "Give the library a name.")
	}
	if s.libraryByName(name) != nil {
		return nil, fail(409, "There is already a library with that name.")
	}
	switch typ {
	case "movies", "tvshows", "homevideos":
	default:
		return nil, fail(400, "Libraries can hold movies, tvshows or homevideos.")
	}
	for i, p := range paths {
		if err := CheckFolder(p); err != nil {
			return nil, err
		}
		paths[i] = filepath.Clean(p)
	}
	l := &store.Library{ID: store.NewID(), Name: name, Type: typ, Paths: paths, Created: time.Now()}
	if err := s.Store.PutLibrary(l); err != nil {
		return nil, err
	}
	s.Lib.Kick()
	return l, nil
}

func (s *Server) addVirtualFolder(c *Ctx) error {
	var b struct {
		LibraryOptions struct{ PathInfos []struct{ Path string } }
	}
	if err := c.Body(&b); err != nil {
		return err
	}
	paths := c.List("paths")
	for _, p := range b.LibraryOptions.PathInfos {
		paths = append(paths, p.Path)
	}
	typ := strings.ToLower(c.Q("collectionType"))
	if typ == "" || typ == "mixed" {
		typ = "homevideos"
	}
	if _, err := s.AddLibrary(c.Q("name"), typ, paths); err != nil {
		return err
	}
	return c.NoContent()
}

// LibraryChanged tells connected clients to refresh.
func (s *Server) LibraryChanged(added, updated, removed []string) {
	folders := map[string]bool{}
	for _, id := range append(append([]string{}, added...), updated...) {
		if it := s.Store.Item(id); it != nil && it.LibraryID != "" {
			folders[it.LibraryID] = true
		}
	}
	fs := []string{}
	for f := range folders {
		fs = append(fs, f)
	}
	sort.Strings(fs)
	s.sessions.broadcast("", "LibraryChanged", M{"FoldersAddedTo": fs, "FoldersRemovedFrom": []string{}, "ItemsAdded": nonNil(added), "ItemsRemoved": nonNil(removed),
		"ItemsUpdated": nonNil(updated), "CollectionFolders": fs, "IsEmpty": false})
}
