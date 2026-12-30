package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/vasha-dev/qelzar/internal/library"
	"github.com/vasha-dev/qelzar/internal/proc"
)

func isLoopback(ip string) bool { p := net.ParseIP(ip); return p != nil && p.IsLoopback() }

func isPrivate(ip string) bool {
	p := net.ParseIP(ip)
	return p != nil && (p.IsLoopback() || p.IsPrivate() || p.IsLinkLocalUnicast())
}

func diskSpace(path string) (free, used int64) {
	free, used, err := proc.Space(path)
	if err != nil {
		return -1, -1
	}
	return free, used
}

// Discover answers apps that look for a server on the local network.
func (s *Server) Discover(ctx context.Context, port int) error {
	pc, err := net.ListenPacket("udp4", ":7359")
	if err != nil {
		return err
	}
	go func() { <-ctx.Done(); pc.Close() }()
	buf := make([]byte, 1024)
	for {
		n, from, err := pc.ReadFrom(buf)
		if errors.Is(err, net.ErrClosed) {
			return ctx.Err()
		}
		if err != nil { // on Windows, a message that is too long is an error
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if !strings.Contains(strings.ToLower(string(buf[:n])), "who is jellyfinserver?") {
			continue
		}
		b, _ := json.Marshal(M{"Address": "http://" + net.JoinHostPort(localIP(from), strconv.Itoa(port)), "Id": s.ID, "Name": s.Name(), "EndpointAddress": nil})
		pc.WriteTo(b, from)
	}
}

// localIP is the address of this machine as seen from a peer.
func localIP(peer net.Addr) string {
	c, err := net.Dial("udp4", peer.String())
	if err != nil {
		return "127.0.0.1"
	}
	defer c.Close()
	h, _, _ := net.SplitHostPort(c.LocalAddr().String())
	return h
}

func cultures() []M {
	out := []M{}
	for _, t := range display.Supported.Tags() {
		b, conf := t.Base()
		if _, _, reg := t.Raw(); conf != language.Exact || reg.String() != "ZZ" || len(b.String()) != 2 {
			continue
		}
		n := library.LangName(b.String())
		out = append(out, M{"Name": n, "DisplayName": n, "TwoLetterISOLanguageName": b.String(), "ThreeLetterISOLanguageName": b.ISO3(), "ThreeLetterISOLanguageNames": []string{b.ISO3()}})
	}
	return out
}

func countries() []M {
	out := []M{}
	for _, c := range []string{"AT", "AU", "BE", "BR", "CA", "CH", "CZ", "DE", "DK", "ES", "FI", "FR", "GB", "GR", "HU", "IE", "IN", "IT", "JP", "KR", "MX", "NL", "NO", "NZ", "PL", "PT", "RO", "SE", "SK", "TR", "UA", "US"} {
		r := language.MustParseRegion(c)
		out = append(out, M{"Name": c, "DisplayName": display.English.Regions().Name(r), "TwoLetterISORegionName": c, "ThreeLetterISORegionName": r.ISO3()})
	}
	return out
}
