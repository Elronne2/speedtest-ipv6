package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func start(t *testing.T, addr string, h http.Handler) *httptest.Server {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("%s indisponible ici : %v", addr, err)
	}
	s := httptest.NewUnstartedServer(h)
	_ = s.Listener.Close()
	s.Listener = l
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func status(t *testing.T, method, url string, hdr map[string]string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, url, strings.NewReader("x"))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

func TestIPv4Refused(t *testing.T) {
	s := start(t, "127.0.0.1:0", newServer(config{}))
	if c := status(t, "GET", s.URL+"/api/down", nil); c != 403 {
		t.Errorf("down en IPv4 : %d", c)
	}
	if c := status(t, "POST", s.URL+"/api/up", nil); c != 403 {
		t.Errorf("up en IPv4 : %d", c)
	}
	if c := status(t, "GET", s.URL+"/", nil); c != 200 {
		t.Errorf("la page doit rester visible en IPv4 : %d", c)
	}
}

func TestIPv4Allowed(t *testing.T) {
	s := start(t, "127.0.0.1:0", newServer(config{allowIPv4: true}))
	if c := status(t, "GET", s.URL+"/api/down", nil); c != 200 {
		t.Errorf("down : %d", c)
	}
}

func TestIPv6(t *testing.T) {
	s := start(t, "[::1]:0", newServer(config{}))
	if c := status(t, "GET", s.URL+"/api/down", nil); c != 200 {
		t.Errorf("down : %d", c)
	}
	if c := status(t, "POST", s.URL+"/api/up", nil); c != 204 {
		t.Errorf("up : %d", c)
	}
	r, err := http.Get(s.URL + "/api/info")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var i infoReply
	if err := json.NewDecoder(r.Body).Decode(&i); err != nil {
		t.Fatal(err)
	}
	if !i.IPv6 || !i.Allowed || i.Client != "0000:0000:0000:0000:0000:0000:0000:0001" {
		t.Errorf("info : %+v", i)
	}
}

func TestCrossSiteRefused(t *testing.T) {
	s := start(t, "127.0.0.1:0", newServer(config{allowIPv4: true}))
	if c := status(t, "POST", s.URL+"/api/up", map[string]string{"Sec-Fetch-Site": "cross-site"}); c != 403 {
		t.Errorf("cross-site : %d", c)
	}
}

// fakeWAN imite le serveur de mesure, bridé à environ 80 Mb/s par flux.
func fakeWAN(refuse bool) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/cdn-cgi/trace", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ip=2001:db8::5\ncolo=CDG\n")
	})
	m.HandleFunc("/__down", func(w http.ResponseWriter, r *http.Request) {
		if refuse {
			http.Error(w, "", 429)
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("bytes"))
		for b := make([]byte, 100_000); n > 0; n -= len(b) {
			if _, err := w.Write(b); err != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	m.HandleFunc("/__up", func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) })
	return m
}

func quickWAN(url, network string) *wanTest {
	w := newWANTest(url)
	w.network, w.duration, w.warmup = network, 1500*time.Millisecond, 300*time.Millisecond
	return w
}

func TestWAN(t *testing.T) {
	s := start(t, "127.0.0.1:0", fakeWAN(false))
	res, err := quickWAN(s.URL, "tcp4").run(context.Background(), func(event) {})
	if err != nil {
		t.Fatal(err)
	}
	// 6 flux de 80 Mb/s au plus ; la marge basse couvre les machines lentes.
	if res.Down < 150 || res.Down > 500 || res.Up <= 0 || res.Colo != "CDG" || res.Ping <= 0 {
		t.Errorf("résultat : %+v", res)
	}
}

func TestWANNeverFallsBackToIPv4(t *testing.T) {
	s := start(t, "127.0.0.1:0", fakeWAN(false))
	if _, err := quickWAN(s.URL, "tcp6").run(context.Background(), func(event) {}); err == nil {
		t.Error("le test a utilisé IPv4")
	}
}

func TestWANRefused(t *testing.T) {
	s := start(t, "127.0.0.1:0", fakeWAN(true))
	_, err := quickWAN(s.URL, "tcp4").run(context.Background(), func(event) {})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("erreur attendue, reçu %v", err)
	}
}
