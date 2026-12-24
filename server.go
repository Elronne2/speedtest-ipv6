package main

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

//go:embed web
var webFiles embed.FS

const (
	maxStreamTime  = 20 * time.Second
	maxUploadBytes = 256 << 20
)

type config struct {
	allowIPv4  bool
	noWAN      bool
	maxStreams int
	wanURL     string
}

type server struct {
	config
	slots   chan struct{}
	payload []byte // données aléatoires, donc incompressibles
	wanMu   sync.Mutex
	wanBusy bool
}

func newServer(c config) http.Handler {
	if c.maxStreams < 6 {
		c.maxStreams = 6
	}
	s := &server{config: c, slots: make(chan struct{}, c.maxStreams), payload: make([]byte, 1<<20)}
	if _, err := rand.Read(s.payload); err != nil {
		panic(err)
	}
	static, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	api := http.NewServeMux()
	api.HandleFunc("/api/info", s.info)
	api.HandleFunc("/api/ping", s.ping)
	api.HandleFunc("/api/down", s.stream(http.MethodGet, s.down))
	api.HandleFunc("/api/up", s.stream(http.MethodPost, s.up))
	api.HandleFunc("/api/wan", s.wan)

	root := http.NewServeMux()
	root.Handle("/api/", apiGuard(api))
	files := http.FileServer(http.FS(static))
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	return root
}

// apiGuard empêche un autre site de lancer des tests depuis le navigateur d'un visiteur.
func apiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
			http.Error(w, "requête refusée", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func clientAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap().WithZone("")
}

func scope(a netip.Addr) string {
	switch {
	case a.IsLoopback():
		return "loopback"
	case a.IsLinkLocalUnicast():
		return "link-local"
	case a.IsPrivate():
		return "private"
	}
	return "global"
}

// serverIPv6 donne les adresses à proposer aux visiteurs, les publiques d'abord.
func serverIPv6() []netip.Addr {
	var global, private []netip.Addr
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok || !ip.Is6() || ip.Is4In6() {
			continue
		}
		switch scope(ip) {
		case "global":
			global = append(global, ip)
		case "private":
			private = append(private, ip)
		}
	}
	return append(global, private...)
}

type infoReply struct {
	Version string   `json:"version"`
	Client  string   `json:"client"` // forme complète, 8 groupes en IPv6
	IPv6    bool     `json:"ipv6"`
	Scope   string   `json:"scope"`
	SameNet bool     `json:"sameNet"` // même /64 que le serveur
	Allowed bool     `json:"allowed"`
	WAN     bool     `json:"wan"`
	Server  string   `json:"server"`
	Addrs   []string `json:"addrs"`
}

func (s *server) info(w http.ResponseWriter, r *http.Request) {
	c := clientAddr(r)
	out := infoReply{
		Version: version, Client: c.StringExpanded(), IPv6: c.Is6(), Scope: scope(c),
		Allowed: c.Is6() || s.allowIPv4, WAN: !s.noWAN, Addrs: []string{},
	}
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if ap, err := netip.ParseAddrPort(local.String()); err == nil {
			l := ap.Addr().Unmap().WithZone("")
			out.Server = l.StringExpanded()
			if c.Is6() && l.Is6() {
				p, _ := l.Prefix(64)
				out.SameNet = p.Contains(c)
			}
		}
	}
	for _, a := range serverIPv6() {
		out.Addrs = append(out.Addrs, a.String())
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *server) ping(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

// stream vérifie la méthode, la famille d'adresse et le nombre de flux en cours.
func (s *server) stream(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			http.Error(w, "méthode refusée", http.StatusMethodNotAllowed)
			return
		}
		if !clientAddr(r).Is6() && !s.allowIPv4 {
			http.Error(w, "ce test se fait en IPv6", http.StatusForbidden)
			return
		}
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			http.Error(w, "trop de tests en cours", http.StatusServiceUnavailable)
			return
		}
		next(w, r)
	}
}

func (s *server) down(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/octet-stream")
	for end := time.Now().Add(maxStreamTime); time.Now().Before(end); {
		if _, err := w.Write(s.payload); err != nil {
			return
		}
	}
}

func (s *server) up(w http.ResponseWriter, r *http.Request) {
	buf := make([]byte, 256<<10)
	body := http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, body, buf); err != nil {
		http.Error(w, "envoi interrompu", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// wan lance le test serveur vers Internet et envoie l'avancement, un objet JSON par ligne.
func (s *server) wan(w http.ResponseWriter, r *http.Request) {
	if s.noWAN {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "méthode refusée", http.StatusMethodNotAllowed)
		return
	}
	s.wanMu.Lock()
	busy := s.wanBusy
	s.wanBusy = true
	s.wanMu.Unlock()
	if busy {
		http.Error(w, "un test du serveur est déjà en cours", http.StatusConflict)
		return
	}
	defer func() {
		s.wanMu.Lock()
		s.wanBusy = false
		s.wanMu.Unlock()
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	send := func(v interface{}) {
		_ = enc.Encode(v)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	res, err := newWANTest(s.wanURL).run(r.Context(), func(e event) { send(e) })
	if err != nil {
		send(map[string]string{"error": err.Error()})
		return
	}
	send(map[string]interface{}{"result": res})
}
