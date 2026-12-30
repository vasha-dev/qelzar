// Package store keeps qelzar's state in SQLite, with library items and user
// data mirrored in memory so that browsing never waits on the disk.
package store

import (
	"crypto/md5"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

const schema = `
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS users(id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS tokens(token TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS libraries(id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS items(id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS userdata(user_id TEXT NOT NULL, item_id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(user_id, item_id));
CREATE TABLE IF NOT EXISTS docs(kind TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(kind, id));
`

type Store struct {
	Dir string
	db  *sql.DB

	mu        sync.RWMutex
	users     map[string]*User
	tokens    map[string]*Token
	libraries map[string]*Library
	items     map[string]*Item
	userdata  map[string]*UserData
	version   int64
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "qelzar.db")
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// The database holds login tokens and site credentials.
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{Dir: dir, db: db, users: map[string]*User{}, tokens: map[string]*Token{},
		libraries: map[string]*Library{}, items: map[string]*Item{}, userdata: map[string]*UserData{}}
	if err := errors.Join(
		loadAll(db, "SELECT id, data FROM users", s.users),
		loadAll(db, "SELECT token, data FROM tokens", s.tokens),
		loadAll(db, "SELECT id, data FROM libraries", s.libraries),
		loadAll(db, "SELECT id, data FROM items", s.items),
		loadAll(db, "SELECT user_id || '|' || item_id, data FROM userdata", s.userdata),
	); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func loadAll[T any](db *sql.DB, q string, into map[string]*T) error {
	rows, err := db.Query(q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		v := new(T)
		if err := json.Unmarshal([]byte(data), v); err != nil {
			return err
		}
		into[id] = v
	}
	return rows.Err()
}

func (s *Store) Close() error { return s.db.Close() }

// NewID returns a random id in Jellyfin's format: 32 hex digits, no dashes.
func NewID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// HashID derives a stable id from its parts.
func HashID(parts ...string) string {
	h := md5.Sum([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

// CleanID normalises an id sent by a client, which may contain dashes.
func CleanID(id string) string { return strings.ToLower(strings.ReplaceAll(id, "-", "")) }

// Version changes whenever library items change; used to invalidate caches.
func (s *Store) Version() int64 { s.mu.RLock(); defer s.mu.RUnlock(); return s.version }

func (s *Store) Setting(key string) string {
	var v string
	s.db.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&v)
	return v
}

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec("INSERT INTO settings VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, value)
	return err
}

func (s *Store) put(table, key, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO "+table+"("+key+",data) VALUES(?,?) ON CONFLICT("+key+") DO UPDATE SET data=excluded.data", id, string(b))
	return err
}

// Docs are small JSON records (sites, requests, display preferences...).

func (s *Store) PutDoc(kind, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO docs VALUES(?,?,?) ON CONFLICT(kind,id) DO UPDATE SET data=excluded.data", kind, id, string(b))
	return err
}

func (s *Store) GetDoc(kind, id string, v any) error {
	var data string
	err := s.db.QueryRow("SELECT data FROM docs WHERE kind=? AND id=?", kind, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(data), v)
}

func (s *Store) DeleteDoc(kind, id string) error {
	_, err := s.db.Exec("DELETE FROM docs WHERE kind=? AND id=?", kind, id)
	return err
}

func Docs[T any](s *Store, kind string) (map[string]*T, error) {
	out := map[string]*T{}
	rows, err := s.db.Query("SELECT id, data FROM docs WHERE kind=?", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		v := new(T)
		if err := json.Unmarshal([]byte(data), v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

func values[T any](m map[string]*T) []*T {
	out := make([]*T, 0, len(m))
	for _, v := range m {
		c := *v
		out = append(out, &c)
	}
	return out
}

func get[T any](s *Store, m map[string]*T, id string) *T {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v := m[id]; v != nil {
		c := *v
		return &c
	}
	return nil
}

func (s *Store) Users() []*User        { s.mu.RLock(); defer s.mu.RUnlock(); return values(s.users) }
func (s *Store) User(id string) *User  { return get(s, s.users, id) }
func (s *Store) Tokens() []*Token      { s.mu.RLock(); defer s.mu.RUnlock(); return values(s.tokens) }
func (s *Store) Token(t string) *Token { return get(s, s.tokens, t) }
func (s *Store) Libraries() []*Library {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return values(s.libraries)
}
func (s *Store) Library(id string) *Library { return get(s, s.libraries, id) }
func (s *Store) Item(id string) *Item       { return get(s, s.items, id) }

func (s *Store) UserByName(name string) *User {
	for _, u := range s.Users() {
		if strings.EqualFold(u.Name, name) {
			return u
		}
	}
	return nil
}

func (s *Store) PutUser(u *User) error {
	c := *u
	s.mu.Lock()
	s.users[u.ID] = &c
	s.mu.Unlock()
	return s.put("users", "id", u.ID, u)
}

func (s *Store) DeleteUser(id string) error {
	s.mu.Lock()
	delete(s.users, id)
	for k, t := range s.tokens {
		if t.UserID == id {
			delete(s.tokens, k)
			s.db.Exec("DELETE FROM tokens WHERE token=?", k)
		}
	}
	for k := range s.userdata {
		if strings.HasPrefix(k, id+"|") {
			delete(s.userdata, k)
		}
	}
	s.mu.Unlock()
	_, err := s.db.Exec("DELETE FROM userdata WHERE user_id=?", id)
	_, err2 := s.db.Exec("DELETE FROM users WHERE id=?", id)
	return errors.Join(err, err2)
}

func (s *Store) PutToken(t *Token) error {
	c := *t
	s.mu.Lock()
	s.tokens[t.Token] = &c
	s.mu.Unlock()
	return s.put("tokens", "token", t.Token, t)
}

func (s *Store) DeleteToken(t string) error {
	s.mu.Lock()
	delete(s.tokens, t)
	s.mu.Unlock()
	_, err := s.db.Exec("DELETE FROM tokens WHERE token=?", t)
	return err
}

func (s *Store) PutLibrary(l *Library) error {
	c := *l
	s.mu.Lock()
	s.libraries[l.ID] = &c
	s.version++
	s.mu.Unlock()
	return s.put("libraries", "id", l.ID, l)
}

func (s *Store) DeleteLibrary(id string) error {
	var gone []string
	s.mu.Lock()
	delete(s.libraries, id)
	for k, it := range s.items {
		if it.LibraryID == id {
			gone = append(gone, k)
		}
	}
	s.version++
	s.mu.Unlock()
	_, err := s.db.Exec("DELETE FROM libraries WHERE id=?", id)
	return errors.Join(err, s.DeleteItems(gone))
}

// Items returns every item accepted by keep (all items if keep is nil).
// The returned items are shared: treat them as read-only.
func (s *Store) Items(keep func(*Item) bool) []*Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []*Item{}
	for _, it := range s.items {
		if keep == nil || keep(it) {
			out = append(out, it)
		}
	}
	return out
}

func (s *Store) PutItem(it *Item) error {
	c := *it
	s.mu.Lock()
	s.items[it.ID] = &c
	s.version++
	s.mu.Unlock()
	return s.put("items", "id", it.ID, it)
}

func (s *Store) DeleteItems(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	for _, id := range ids {
		delete(s.items, id)
	}
	s.version++
	s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec("DELETE FROM items WHERE id=?", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UserData(user, item string) UserData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if d := s.userdata[user+"|"+item]; d != nil {
		return *d
	}
	return UserData{}
}

func (s *Store) UpdateUserData(user, item string, fn func(*UserData)) (UserData, error) {
	k := user + "|" + item
	s.mu.Lock()
	d := UserData{}
	if cur := s.userdata[k]; cur != nil {
		d = *cur
	}
	fn(&d)
	c := d
	s.userdata[k] = &c
	s.mu.Unlock()
	b, err := json.Marshal(d)
	if err != nil {
		return d, err
	}
	_, err = s.db.Exec("INSERT INTO userdata VALUES(?,?,?) ON CONFLICT(user_id,item_id) DO UPDATE SET data=excluded.data", user, item, string(b))
	return d, err
}

type User struct {
	ID, Name, PasswordHash           string
	Admin, Disabled, Hidden          bool
	Created, LastLogin, LastActivity time.Time
	Configuration, Policy            map[string]any
	Image                            string
}

type Token struct {
	Token, UserID, DeviceID, Device, Client, Version string
	Created, LastSeen                                time.Time
	APIKey                                           bool
}

type Library struct {
	ID, Name, Type string
	Paths          []string
	Created        time.Time
}

type UserData struct {
	Position   int64
	PlayCount  int
	Favorite   bool
	Played     bool
	Likes      *bool
	Rating     *float64
	LastPlayed time.Time
}

type Person struct{ Name, Role, Type, Image string }

type Item struct {
	ID, LibraryID, ParentID, SeriesID, SeasonID string
	Type, Name, OriginalTitle, SortName         string
	Path, Container, Overview, Tagline, Status  string
	OfficialRating                              string
	Index, IndexEnd, ParentIndex                *int
	Year                                        int
	Premiere, EndDate, Created, Modified        time.Time
	Rating                                      float64
	Ticks, Size                                 int64
	Bitrate                                     int
	Genres, Studios, Tags, Trailers             []string
	People                                      []Person
	ProviderIDs                                 map[string]string
	Images                                      map[string]string
	Streams                                     []Stream
	Chapters                                    []Chapter
	Children                                    []string
	OwnerID                                     string
	MetaAt                                      time.Time
}

func (it *Item) IsFolder() bool {
	return it.Type != "Movie" && it.Type != "Episode" && it.Type != "Video"
}
func (it *Item) IsVideo() bool { return !it.IsFolder() }

type Chapter struct {
	Start int64
	Name  string
}

type Stream struct {
	Index                                                 int
	Type, Codec, CodecTag, Language, Title, Profile       string
	PixFmt, AspectRatio, ChannelLayout, TimeBase          string
	ColorRange, ColorSpace, ColorTransfer, ColorPrimaries string
	Level, Width, Height, BitRate, BitDepth               int
	Channels, SampleRate, RefFrames, DvProfile            int
	FPS                                                   float64
	Default, Forced, HearingImpaired, Interlaced          bool
	Anamorphic, AVC, External                             bool
	Path                                                  string
}

var textSubs = map[string]bool{"subrip": true, "srt": true, "ass": true, "ssa": true, "webvtt": true, "vtt": true, "mov_text": true, "text": true}

func (s Stream) TextSub() bool { return s.Type == "Subtitle" && textSubs[s.Codec] }

// Range reports Jellyfin's VideoRange and VideoRangeType for a video stream.
func (s Stream) Range() (string, string) {
	if s.Type != "Video" {
		return "Unknown", "Unknown"
	}
	switch {
	case s.DvProfile == 5:
		return "HDR", "DOVI"
	case s.DvProfile > 0 && s.ColorTransfer == "smpte2084":
		return "HDR", "DOVIWithHDR10"
	case s.DvProfile > 0 && s.ColorTransfer == "arib-std-b67":
		return "HDR", "DOVIWithHLG"
	case s.DvProfile > 0:
		return "HDR", "DOVIWithSDR"
	case s.ColorTransfer == "smpte2084":
		return "HDR", "HDR10"
	case s.ColorTransfer == "arib-std-b67":
		return "HDR", "HLG"
	}
	return "SDR", "SDR"
}
