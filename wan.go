package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultWANURL = "https://speed.cloudflare.com"
	wanStreams    = 6
	wanChunk      = 50_000_000
	pingCount     = 12
)

// event décrit l'avancement d'un test.
type event struct {
	Phase    string  `json:"phase"`
	Mbps     float64 `json:"mbps"`
	Progress float64 `json:"progress"`
	Ping     float64 `json:"ping,omitempty"`
	Jitter   float64 `json:"jitter,omitempty"`
}

type result struct {
	IP       string  `json:"ip"`
	Colo     string  `json:"colo"`
	Ping     float64 `json:"ping"`
	Jitter   float64 `json:"jitter"`
	Down     float64 `json:"down"`
	Up       float64 `json:"up"`
	DownPing float64 `json:"downPing"`
	UpPing   float64 `json:"upPing"`
}

type wanTest struct {
	base     string
	network  string // "tcp6" : jamais de repli en IPv4
	duration time.Duration
	warmup   time.Duration
	client   *http.Client
}

func newWANTest(base string) *wanTest {
	t := &wanTest{base: strings.TrimRight(base, "/"), network: "tcp6", duration: 10 * time.Second, warmup: 2 * time.Second}
	t.client = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, t.network, addr)
		},
		// HTTP/1.1 uniquement, pour ouvrir une vraie connexion TCP par flux.
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		MaxIdleConnsPerHost:   wanStreams,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		WriteBufferSize:       256 << 10,
		ReadBufferSize:        256 << 10,
	}}
	return t
}

func (t *wanTest) run(ctx context.Context, emit func(event)) (result, error) {
	var res result
	defer t.client.CloseIdleConnections()

	emit(event{Phase: "ping"})
	var pings []float64
	for i := 0; i < pingCount; i++ {
		ms, err := t.tcpPing(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if i == 0 {
				return res, fmt.Errorf("cette machine n'arrive pas à joindre Internet en IPv6 (%w)", err)
			}
			continue
		}
		pings = append(pings, ms)
		emit(event{Phase: "ping", Ping: median(pings), Jitter: jitter(pings), Progress: float64(i+1) / pingCount})
	}
	res.Ping, res.Jitter = median(pings), jitter(pings)
	res.IP, res.Colo = t.trace(ctx)

	var err error
	if res.Down, res.DownPing, err = t.measure(ctx, "down", t.download, emit); err != nil {
		return res, fmt.Errorf("descendant : %w", err)
	}
	if res.Up, res.UpPing, err = t.measure(ctx, "up", t.upload, emit); err != nil {
		return res, fmt.Errorf("montant : %w", err)
	}
	return res, nil
}

// tcpPing mesure l'ouverture d'une connexion TCP, soit un aller-retour.
func (t *wanTest) tcpPing(ctx context.Context) (float64, error) {
	u, err := url.Parse(t.base)
	if err != nil {
		return 0, err
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	// La résolution DNS est faite avant pour ne pas compter dans le ping.
	ipNet := "ip" + strings.TrimPrefix(t.network, "tcp")
	ips, err := net.DefaultResolver.LookupIP(ctx, ipNet, u.Hostname())
	if err != nil {
		return 0, err
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	start := time.Now()
	c, err := d.DialContext(ctx, t.network, net.JoinHostPort(ips[0].String(), port))
	if err != nil {
		return 0, err
	}
	ms := float64(time.Since(start).Microseconds()) / 1000
	_ = c.Close()
	return ms, nil
}

func (t *wanTest) trace(ctx context.Context) (ip, colo string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.base+"/cdn-cgi/trace", nil)
	if err != nil {
		return
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 8<<10))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			switch k {
			case "ip":
				ip = v
			case "colo":
				colo = v
			}
		}
	}
	return
}

type transfer func(ctx context.Context, count *int64) error

type sample struct {
	at    time.Duration
	bytes int64
}

// measure fait tourner plusieurs flux et calcule le débit une fois la montée en régime passée.
func (t *wanTest) measure(parent context.Context, phase string, tr transfer, emit func(event)) (float64, float64, error) {
	ctx, cancel := context.WithTimeout(parent, t.duration)
	defer cancel()
	var total int64
	failed := make(chan error, wanStreams)
	var wg sync.WaitGroup
	for i := 0; i < wanStreams; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				if err := tr(ctx, &total); err != nil && ctx.Err() == nil {
					failed <- err
					return
				}
			}
		}()
	}
	var loaded []float64
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		for ctx.Err() == nil {
			if ms, err := t.tcpPing(ctx); err == nil {
				loaded = append(loaded, ms)
			}
			select {
			case <-ctx.Done():
			case <-time.After(400 * time.Millisecond):
			}
		}
	}()

	start := time.Now()
	samples := []sample{{}}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var failure error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		// Un flux refusé fausserait la mesure : on garde ce qui a été mesuré avant.
		case failure = <-failed:
			break loop
		case <-tick.C:
			samples = append(samples, sample{time.Since(start), atomic.LoadInt64(&total)})
			from := 0
			if len(samples) > 11 {
				from = len(samples) - 11
			}
			last := samples[len(samples)-1]
			emit(event{Phase: phase, Mbps: rate(samples[from], last),
				Progress: math.Min(1, float64(last.at)/float64(t.duration))})
		}
	}
	cancel()
	wg.Wait()
	<-pingDone
	if parent.Err() != nil {
		return 0, 0, parent.Err()
	}
	last := samples[len(samples)-1]
	if failure != nil && last.at < t.warmup+time.Second {
		return 0, 0, failure
	}
	from := samples[0]
	for _, s := range samples {
		if s.at >= t.warmup {
			from = s
			break
		}
	}
	mbps := rate(from, last)
	if mbps <= 0 {
		return 0, 0, errors.New("aucune donnée échangée")
	}
	return mbps, median(loaded), nil
}

func (t *wanTest) download(ctx context.Context, count *int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/__down?bytes=%d", t.base, wanChunk), nil)
	if err != nil {
		return err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("le serveur de mesure a répondu %s", resp.Status)
	}
	buf := make([]byte, 128<<10)
	for {
		n, err := resp.Body.Read(buf)
		atomic.AddInt64(count, int64(n))
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (t *wanTest) upload(ctx context.Context, count *int64) error {
	body := &uploadBody{left: wanChunk, count: count}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+"/__up", body)
	if err != nil {
		return err
	}
	req.ContentLength = wanChunk
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("le serveur de mesure a répondu %s", resp.Status)
	}
	return nil
}

var uploadData = func() []byte {
	b := make([]byte, 1<<20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}()

// uploadBody fournit des données aléatoires et compte ce qui part.
type uploadBody struct {
	left  int
	count *int64
}

func (u *uploadBody) Read(p []byte) (int, error) {
	if u.left == 0 {
		return 0, io.EOF
	}
	if len(p) > u.left {
		p = p[:u.left]
	}
	n := copy(p, uploadData)
	u.left -= n
	atomic.AddInt64(u.count, int64(n))
	return n, nil
}

func rate(a, b sample) float64 {
	dt := (b.at - a.at).Seconds()
	if dt <= 0 {
		return 0
	}
	return float64(b.bytes-a.bytes) * 8 / 1e6 / dt
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if m := len(s) / 2; len(s)%2 == 0 {
		return (s[m-1] + s[m]) / 2
	} else {
		return s[m]
	}
}

// jitter est l'écart moyen entre deux mesures successives.
func jitter(v []float64) float64 {
	if len(v) < 2 {
		return 0
	}
	var sum float64
	for i := 1; i < len(v); i++ {
		sum += math.Abs(v[i] - v[i-1])
	}
	return sum / float64(len(v)-1)
}
