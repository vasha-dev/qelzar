package downloads

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"
)

// engine is the built-in torrent client. Each torrent gets its own folder,
// named after its info hash, so that names can never clash.
type engine struct {
	dir     string
	client  *torrent.Client
	storage storage.ClientImplCloser
	down    *rate.Limiter
	up      *rate.Limiter

	mu    sync.Mutex
	ready map[string]bool // torrents whose download has been started
}

type progress struct {
	Name        string
	HasInfo     bool
	Size, Done  int64
	Sent, Recvd int64
	Checking    bool // still finding out what an earlier run has left behind
	Peers       int
	Seeders     int
}

const burst = 1 << 20

func limit(kb int) rate.Limit {
	if kb <= 0 {
		return rate.Inf
	}
	return rate.Limit(kb * 1024)
}

func newEngine(dir string, s Settings) (*engine, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	e := &engine{dir: dir, down: rate.NewLimiter(limit(s.DownloadKBs), burst), up: rate.NewLimiter(limit(s.UploadKBs), burst), ready: map[string]bool{}}
	cfg := torrent.NewDefaultClientConfig()
	e.storage = storage.NewFileOpts(storage.NewFileClientOpts{ClientBaseDir: dir,
		// The same files are hard linked into the library, where people may edit
		// or replace them.
		DisableMmap: true, KeepFileModes: true,
		TorrentDirMaker: func(base string, _ *metainfo.Info, h metainfo.Hash) string { return filepath.Join(base, h.HexString()) }})
	cfg.DefaultStorage = e.storage
	cfg.DataDir = dir
	cfg.Seed = true
	cfg.ListenPort = s.Port
	cfg.NoDefaultPortForwarding = !s.OpenPort
	cfg.DownloadRateLimiter, cfg.UploadRateLimiter = e.down, e.up
	cfg.Slogger = slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg.WebTransport = &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute}
	c, err := torrent.NewClient(cfg)
	if err != nil {
		// The port may be taken; any other will do for outgoing connections.
		slog.Warn("the torrent port is not available, using another", "port", s.Port, "err", err)
		cfg.ListenPort = 0
		if c, err = torrent.NewClient(cfg); err != nil {
			e.storage.Close()
			return nil, err
		}
	}
	e.client = c
	return e, nil
}

func (e *engine) close() {
	e.client.Close()
	e.storage.Close()
}

func (e *engine) limits(s Settings) {
	e.down.SetLimit(limit(s.DownloadKBs))
	e.up.SetLimit(limit(s.UploadKBs))
}

func (e *engine) metaFile(hash string) string { return filepath.Join(e.dir, hash+".torrent") }

// liveSeeds drops web servers that do not answer. Torrents often list mirrors
// that are long gone, and waiting for those holds up the ones that work.
func liveSeeds(ctx context.Context, urls []string) []string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	up := make([]bool, len(urls))
	var wg sync.WaitGroup
	for i, s := range urls {
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, err := new(net.Dialer).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port)); err == nil {
				up[i] = true
				c.Close()
			}
		}()
	}
	wg.Wait()
	var out []string
	for i, s := range urls {
		if up[i] {
			out = append(out, s)
		}
	}
	return out
}

// clean removes dead web servers from a torrent file.
func clean(ctx context.Context, file []byte) []byte {
	mi, err := metainfo.Load(bytes.NewReader(file))
	if err != nil || len(mi.UrlList) == 0 {
		return file
	}
	mi.UrlList = liveSeeds(ctx, mi.UrlList)
	var b bytes.Buffer
	if mi.Write(&b) != nil {
		return file
	}
	return b.Bytes()
}

// add starts a torrent and returns its info hash.
func (e *engine) add(magnet string, file []byte) (string, error) {
	var spec *torrent.TorrentSpec
	var err error
	if len(file) > 0 {
		mi, lerr := metainfo.Load(bytes.NewReader(file))
		if lerr != nil {
			return "", fmt.Errorf("the site sent a damaged torrent file: %w", lerr)
		}
		spec, err = torrent.TorrentSpecFromMetaInfoErr(mi)
	} else {
		spec, err = torrent.TorrentSpecFromMagnetUri(magnet)
	}
	if err != nil {
		return "", fmt.Errorf("the site sent a damaged link: %w", err)
	}
	t, _, err := e.client.AddTorrentSpec(spec)
	if err != nil {
		return "", err
	}
	hash := t.InfoHash().HexString()
	if len(file) > 0 {
		if err := os.WriteFile(e.metaFile(hash), file, 0o644); err != nil {
			return "", err
		}
	}
	return hash, nil
}

// resume re-adds a torrent after a restart.
func (e *engine) resume(hash, magnet string) error {
	b, err := os.ReadFile(e.metaFile(hash))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = e.add(magnet, b)
	return err
}

func (e *engine) get(hash string) *torrent.Torrent {
	var h metainfo.Hash
	if h.FromHexString(hash) != nil {
		return nil
	}
	t, ok := e.client.Torrent(h)
	if !ok {
		return nil
	}
	return t
}

// progress reports on a torrent and starts the actual download as soon as its
// list of files is known.
func (e *engine) progress(hash string) (progress, bool) {
	t := e.get(hash)
	if t == nil {
		return progress{}, false
	}
	st := t.Stats()
	p := progress{Name: t.Name(), HasInfo: t.Info() != nil, Peers: st.ActivePeers, Seeders: st.ConnectedSeeders,
		Sent: st.BytesWrittenData.Int64(), Recvd: st.BytesReadUsefulData.Int64()}
	if !p.HasInfo {
		return p, true
	}
	e.mu.Lock()
	first := !e.ready[hash]
	e.ready[hash] = true
	e.mu.Unlock()
	if first {
		t.DownloadAll()
		if _, err := os.Stat(e.metaFile(hash)); err != nil {
			var b bytes.Buffer
			mi := t.Metainfo()
			if mi.Write(&b) == nil {
				os.WriteFile(e.metaFile(hash), b.Bytes(), 0o644)
			}
		}
	}
	p.Size, p.Done = t.Length(), t.BytesCompleted()
	p.Checking = slices.ContainsFunc(t.PieceStateRuns(), func(r torrent.PieceStateRun) bool { return !r.Ok })
	return p, true
}

// files lists the finished files of a torrent, relative to its folder.
func (e *engine) files(hash string) (string, []string) {
	t := e.get(hash)
	if t == nil || t.Info() == nil {
		return "", nil
	}
	root := filepath.Join(e.dir, t.InfoHash().HexString())
	var out []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if rel, err := filepath.Rel(root, p); err == nil {
				out = append(out, rel)
			}
		}
		return nil
	})
	return root, out
}

// remove stops a torrent and deletes its data. Files already in the library
// are separate copies or hard links and stay.
func (e *engine) remove(hash string) {
	var h metainfo.Hash
	if h.FromHexString(hash) != nil {
		return
	}
	if t := e.get(hash); t != nil {
		t.Drop()
	}
	e.mu.Lock()
	delete(e.ready, hash)
	e.mu.Unlock()
	os.Remove(e.metaFile(h.HexString()))
	dir := filepath.Join(e.dir, h.HexString())
	if os.RemoveAll(dir) != nil {
		// Windows keeps files that are still being closed.
		go func() {
			for range 20 {
				time.Sleep(time.Second)
				if e.get(hash) != nil || os.RemoveAll(dir) == nil {
					return
				}
			}
			slog.Warn("cannot delete a finished torrent", "folder", dir)
		}()
	}
}
