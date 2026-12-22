package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ---- identity -------------------------------------------------------------

func randHex(n int) string { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }

func loadIdentity(dir string) (tls.Certificate, string, error) {
	p := filepath.Join(dir, "identity.pem")
	if _, err := os.Stat(p); err != nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		sn, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 100))
		t := x509.Certificate{SerialNumber: sn, Subject: pkix.Name{CommonName: "potts"}, NotBefore: time.Unix(1700000000, 0), NotAfter: time.Unix(4000000000, 0)}
		der, err := x509.CreateCertificate(rand.Reader, &t, &t, &k.PublicKey, k)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		kb, _ := x509.MarshalPKCS8PrivateKey(k)
		out := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})...)
		if err := os.WriteFile(p, out, 0o600); err != nil {
			return tls.Certificate{}, "", err
		}
	}
	c, err := tls.LoadX509KeyPair(p, p)
	if err != nil {
		return c, "", err
	}
	return c, fpOf(c.Certificate[0]), nil
}

func fpOf(der []byte) string { s := sha256.Sum256(der); return hex.EncodeToString(s[:]) }

func peerFP(c *tls.Conn) string {
	p := c.ConnectionState().PeerCertificates
	if len(p) == 0 {
		return ""
	}
	return fpOf(p[0].Raw)
}

// pairCode is shown on both screens. Both nonces are fixed before either side
// sees the other's, so someone in the middle cannot steer towards a matching code.
func pairCode(hostFP, workerFP, nw, nh string) string {
	s := sha256.Sum256([]byte("potts-pair|" + hostFP + "|" + workerFP + "|" + nw + "|" + nh))
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(s[:8])%1000000)
}

// ---- wire messages ----------------------------------------------------------

type Info struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Platform string  `json:"platform"`
	CPUs     int     `json:"cpus"`
	RAM      uint64  `json:"ram"`
	Free     uint64  `json:"free"`
	Battery  int     `json:"battery"`
	Charging bool    `json:"charging"`
	Share    bool    `json:"share"`
	Engine   string  `json:"engine"`
	Model    string  `json:"model"`
	ModelMB  int64   `json:"modelMB"`
	RPC      string  `json:"rpc"`
	TPS      float64 `json:"tps"`
	Jobs     int     `json:"jobs"`
	Total    int     `json:"total"`
	Host     bool    `json:"host"`
	Ctx      int     `json:"ctx"`  // context window in tokens
	Heat     int     `json:"heat"` // Android thermal status: 0 none, 3 severe, 4 critical
	Key      string  `json:"key,omitempty"`
}

// Proto changes when devices with different versions could misunderstand each other.
const Proto = 1

type Msg struct {
	T     string    `json:"t"`
	Proto int       `json:"proto,omitempty"`
	Name  string    `json:"name,omitempty"`
	V     string    `json:"v,omitempty"`
	ID    string    `json:"id,omitempty"`
	Info  *Info     `json:"info,omitempty"`
	State *PoolView `json:"state,omitempty"`
}

func readMsg(c net.Conn, wait time.Duration) (m Msg, err error) {
	c.SetReadDeadline(time.Now().Add(wait))
	defer c.SetReadDeadline(time.Time{})
	var b []byte
	one := make([]byte, 1) // byte by byte: what follows belongs to the next protocol
	for len(b) < 1<<16 {
		if _, err = io.ReadFull(c, one); err != nil {
			return
		}
		if one[0] == '\n' {
			err = json.Unmarshal(b, &m)
			return
		}
		b = append(b, one[0])
	}
	return m, errors.New("message too long")
}

func writeMsg(c net.Conn, m Msg) error {
	b, _ := json.Marshal(m)
	c.SetWriteDeadline(time.Now().Add(8 * time.Second))
	defer c.SetWriteDeadline(time.Time{})
	_, err := c.Write(append(b, '\n'))
	return err
}

func pipe(a, b net.Conn) {
	var w sync.WaitGroup
	w.Add(2)
	cp := func(d, s net.Conn) { io.Copy(d, s); d.Close(); s.Close(); w.Done() }
	go cp(a, b)
	go cp(b, a)
	w.Wait()
}

// ---- host side ----------------------------------------------------------------

type Host struct {
	app     *App
	ln      net.Listener
	udp     net.PacketConn
	api     chan net.Conn
	srv     *http.Server
	streams map[string]chan net.Conn
	pending map[string]*PairReq
	active  map[string]int         // running requests per device
	asked   map[string][]time.Time // recent pairing attempts per address
	door    chan struct{}          // limits connections that have not identified themselves
	mu      sync.Mutex
	closed  chan struct{}
	once    sync.Once
}

type PairReq struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Code   string `json:"code"`
	fp     string
	answer chan bool
}

type peerKey struct{}

// onlyTrusted re-checks the device on every request, so removing it also cuts connections it already has.
func (h *Host) onlyTrusted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fp, _ := r.Context().Value(peerKey{}).(string)
		if fp == "" || !h.app.trusted(fp) {
			http.Error(w, "removed from the pool", http.StatusForbidden)
			return
		}
		h.mu.Lock()
		full := h.active[fp] >= 8
		if !full {
			h.active[fp]++
		}
		h.mu.Unlock()
		if full {
			http.Error(w, "too many requests at once", http.StatusTooManyRequests)
			return
		}
		defer func() { h.mu.Lock(); h.active[fp]--; h.mu.Unlock() }()
		next.ServeHTTP(w, r)
	})
}

type apiListener struct{ h *Host }

func (l apiListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.h.api:
		return c, nil
	case <-l.h.closed:
		return nil, net.ErrClosed
	}
}
func (l apiListener) Close() error   { return nil }
func (l apiListener) Addr() net.Addr { return l.h.ln.Addr() }

func (a *App) startHost() (*Host, error) {
	ln, err := tls.Listen("tcp", fmt.Sprintf(":%d", a.poolPort), &tls.Config{Certificates: []tls.Certificate{a.cert}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})
	if err != nil {
		return nil, fmt.Errorf("port %d is in use on this device", a.poolPort)
	}
	h := &Host{app: a, ln: ln, api: make(chan net.Conn), streams: map[string]chan net.Conn{}, pending: map[string]*PairReq{}, active: map[string]int{}, asked: map[string][]time.Time{}, door: make(chan struct{}, 48), closed: make(chan struct{})}
	h.srv = &http.Server{Handler: h.onlyTrusted(a.poolAPI()), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if t, ok := c.(*tls.Conn); ok {
				return context.WithValue(ctx, peerKey{}, peerFP(t))
			}
			return ctx
		}}
	go h.srv.Serve(apiListener{h})
	if u, err := net.ListenPacket("udp4", fmt.Sprintf(":%d", a.poolPort)); err == nil {
		h.udp = u
		go h.discover()
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				select {
				case <-h.closed:
					return
				case <-time.After(100 * time.Millisecond):
					continue
				}
			}
			select {
			case h.door <- struct{}{}:
				go h.serve(c.(*tls.Conn))
			default:
				c.Close() // flooded: known devices retry by themselves
			}
		}
	}()
	return h, nil
}

func (h *Host) Close() {
	h.once.Do(func() {
		close(h.closed)
		h.ln.Close()
		if h.udp != nil {
			h.udp.Close()
		}
		h.srv.Close()
	})
}

const probe = "POTTS-FIND-1"

func (h *Host) discover() {
	b := make([]byte, 64)
	for {
		n, from, err := h.udp.ReadFrom(b)
		if err != nil {
			return
		}
		if string(b[:n]) == probe {
			r, _ := json.Marshal(Found{Name: h.app.Name(), FP: h.app.fp, Port: h.app.poolPort})
			h.udp.WriteTo(r, from)
		}
	}
}

func (h *Host) serve(c *tls.Conn) {
	defer noCrash("pool connection")
	var once sync.Once
	inside := func() { once.Do(func() { <-h.door }) }
	defer inside()
	keep := false
	defer func() {
		if !keep {
			c.Close()
		}
	}()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if c.Handshake() != nil {
		return
	}
	c.SetDeadline(time.Time{})
	fp := peerFP(c)
	m, err := readMsg(c, 10*time.Second)
	if err != nil {
		return
	}
	if m.Proto != 0 && m.Proto != Proto {
		writeMsg(c, Msg{T: "version"})
		return
	}
	if m.T == "pair" {
		h.pair(c, fp, m)
		return
	}
	if !h.app.trusted(fp) {
		writeMsg(c, Msg{T: "denied"})
		return
	}
	inside()
	switch m.T {
	case "control":
		h.control(c, fp)
	case "stream":
		h.mu.Lock()
		ch := h.streams[fp+m.ID]
		delete(h.streams, fp+m.ID)
		h.mu.Unlock()
		if ch != nil {
			keep = true
			ch <- c
		}
	case "api":
		select {
		case h.api <- c:
			keep = true
		case <-h.closed:
		}
	}
}

func (h *Host) pair(c *tls.Conn, fp string, m Msg) {
	h.mu.Lock()
	ip, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	recent := h.asked[ip][:0:0]
	for _, t := range h.asked[ip] {
		if time.Since(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	busy := len(h.pending) >= 5 || len(recent) >= 5 || len(h.asked) > 1000
	h.asked[ip] = append(recent, time.Now())
	if len(h.asked) > 1000 {
		h.asked = map[string][]time.Time{}
	}
	h.mu.Unlock()
	if busy {
		return
	}
	nh := randHex(32)
	if writeMsg(c, Msg{T: "nonce", V: nh, Name: h.app.Name()}) != nil {
		return
	}
	r, err := readMsg(c, 10*time.Second)
	if err != nil {
		return
	}
	if s := sha256.Sum256([]byte(r.V)); len(r.V) != 64 || hex.EncodeToString(s[:]) != m.V {
		return
	}
	p := &PairReq{ID: randHex(8), Name: clip(m.Name, 40), Code: pairCode(h.app.fp, fp, r.V, nh), fp: fp, answer: make(chan bool, 1)}
	h.mu.Lock()
	h.pending[p.ID] = p
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.pending, p.ID); h.mu.Unlock() }()
	gone := make(chan struct{})
	go func() { readMsg(c, 3*time.Minute); close(gone) }()
	select {
	case ok := <-p.answer:
		if ok {
			h.app.trust(fp, p.Name)
			writeMsg(c, Msg{T: "ok"})
			select { // let the message arrive before closing
			case <-gone:
			case <-time.After(2 * time.Second):
			}
		} else {
			writeMsg(c, Msg{T: "denied"})
		}
	case <-gone:
	case <-time.After(2 * time.Minute):
	case <-h.closed:
	}
}

func (h *Host) control(c *tls.Conn, fp string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := &Node{id: fp, ctx: ctx}
	n.send = func(m Msg) error { n.wmu.Lock(); defer n.wmu.Unlock(); return writeMsg(c, m) }
	n.dial = func(dctx context.Context, target string) (net.Conn, error) {
		id := randHex(16)
		ch := make(chan net.Conn, 1)
		h.mu.Lock()
		h.streams[fp+id] = ch
		h.mu.Unlock()
		drop := func(e error) (net.Conn, error) {
			h.mu.Lock()
			_, waiting := h.streams[fp+id]
			delete(h.streams, fp+id)
			h.mu.Unlock()
			if !waiting { // the stream is arriving right now
				go func() { (<-ch).Close() }()
			}
			return nil, e
		}
		if err := n.send(Msg{T: "open", ID: id, V: target}); err != nil {
			return drop(err)
		}
		select {
		case s := <-ch:
			return s, nil
		case <-dctx.Done():
			return drop(dctx.Err())
		case <-ctx.Done():
			return drop(errors.New("device left the pool"))
		case <-time.After(8 * time.Second):
			return drop(errors.New("device did not answer"))
		}
	}
	n.initHTTP()
	first := true
	go func() { // push the pool picture to the device
		for ctx.Err() == nil {
			s := h.app.poolView()
			if n.send(Msg{T: "state", State: &s}) != nil {
				c.Close()
				return
			}
			select {
			case <-ctx.Done():
			case <-h.closed:
				c.Close()
				return
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}()
	defer h.app.sched.remove(n)
	for {
		m, err := readMsg(c, 9*time.Second) // silence for 9 s means the device is gone
		if err != nil {
			return
		}
		if m.Info != nil && h.app.trusted(fp) {
			m.Info.ID = fp[:16]
			m.Info.Name = clip(m.Info.Name, 40)
			m.Info.Host = false
			h.app.sched.update(n, *m.Info, first)
			first = false
		} else if !h.app.trusted(fp) {
			return
		}
	}
}

// clip shortens text from other devices and drops control and direction-changing characters.
func clip(s string, n int) string {
	s = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		r = r[:n]
	}
	if len(r) == 0 {
		return "Unnamed device"
	}
	return string(r)
}

// ---- device (worker) side ---------------------------------------------------------

type Found struct {
	Name string `json:"name"`
	FP   string `json:"fp"`
	Port int    `json:"port"`
	Addr string `json:"addr"`
}

func (a *App) Find(wait time.Duration) []Found {
	c, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil
	}
	defer c.Close()
	targets := []string{"255.255.255.255"}
	for _, ip := range a.IPs() {
		if p := net.ParseIP(ip).To4(); p != nil {
			targets = append(targets, fmt.Sprintf("%d.%d.%d.255", p[0], p[1], p[2]))
		}
	}
	for i := 0; i < 2; i++ {
		for _, t := range targets {
			c.WriteTo([]byte(probe), &net.UDPAddr{IP: net.ParseIP(t), Port: a.poolPort})
		}
	}
	c.SetReadDeadline(time.Now().Add(wait))
	out, seen := []Found{}, map[string]bool{a.fp: true}
	b := make([]byte, 1024)
	for {
		n, from, err := c.ReadFrom(b)
		if err != nil {
			return out
		}
		var f Found
		if json.Unmarshal(b[:n], &f) != nil || len(f.FP) != 64 || seen[f.FP] {
			continue
		}
		seen[f.FP] = true
		f.Name = clip(f.Name, 40)
		f.Addr = net.JoinHostPort(from.(*net.UDPAddr).IP.String(), fmt.Sprint(f.Port))
		out = append(out, f)
	}
}

func (a *App) dialHost(ctx context.Context, addr, wantFP string) (*tls.Conn, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 6 * time.Second, KeepAlive: 5 * time.Second}, Config: &tls.Config{
		Certificates: []tls.Certificate{a.cert}, MinVersion: tls.VersionTLS13,
		InsecureSkipVerify: true, // self-signed: identity is the pinned fingerprint, checked below
	}}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	t := c.(*tls.Conn)
	if wantFP != "" && peerFP(t) != wantFP {
		t.Close()
		return nil, errors.New("this is not the pool you paired with")
	}
	return t, nil
}

// Joining is the state of a pairing attempt shown on the joining device.
type Joining struct {
	Code   string `json:"code"`
	Host   string `json:"host"`
	Error  string `json:"error"`
	Mine   bool   `json:"mine"`
	Theirs bool   `json:"theirs"`
	mine   chan bool
}

func (a *App) Pair(addr string) error {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, fmt.Sprint(a.poolPort))
	}
	c, err := a.dialHost(context.Background(), addr, "")
	if err != nil {
		return errors.New("no pool answered at that address; check that both devices are on the same Wi-Fi")
	}
	nw := randHex(32)
	s := sha256.Sum256([]byte(nw))
	if err := writeMsg(c, Msg{T: "pair", Proto: Proto, Name: a.Name(), V: hex.EncodeToString(s[:])}); err != nil {
		c.Close()
		return err
	}
	m, err := readMsg(c, 10*time.Second)
	if err != nil || len(m.V) != 64 {
		c.Close()
		return errors.New("the pool is not accepting devices right now")
	}
	writeMsg(c, Msg{T: "nonce", V: nw})
	fp := peerFP(c)
	j := &Joining{Code: pairCode(fp, a.fp, nw, m.V), Host: clip(m.Name, 40), mine: make(chan bool, 1)}
	a.mu.Lock()
	if a.joining != nil && a.joining.mine != nil {
		select {
		case a.joining.mine <- false:
		default:
		}
	}
	a.joining = j
	a.mu.Unlock()
	go func() {
		defer c.Close()
		theirs := make(chan error, 1)
		go func() {
			r, err := readMsg(c, 2*time.Minute)
			if err == nil && r.T != "ok" {
				err = errors.New("the other device said no")
			} else if err != nil {
				err = errors.New("the request timed out")
			}
			theirs <- err
		}()
		var err error
		for n := 0; n < 2 && err == nil; n++ {
			select {
			case ok := <-j.mine:
				if !ok {
					err = errors.New("cancelled")
				}
				a.mu.Lock()
				j.Mine = true
				a.mu.Unlock()
			case err = <-theirs:
				a.mu.Lock()
				j.Theirs = true
				a.mu.Unlock()
			case <-time.After(3 * time.Minute):
				err = errors.New("the request timed out")
			}
		}
		a.mu.Lock()
		if a.joining == j {
			if err != nil {
				j.Error = err.Error()
			} else {
				a.joining = nil
			}
		}
		a.mu.Unlock()
		if err == nil {
			a.JoinPool(addr, fp, j.Host)
		}
	}()
	return nil
}

type Worker struct {
	app    *App
	addr   string
	fp     string
	name   string
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	online bool
	err    string
	view   PoolView
	hc     *http.Client
}

func (a *App) startWorker(addr, fp, name string) *Worker {
	w := &Worker{app: a, addr: addr, fp: fp, name: name}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	w.hc = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return w.open(ctx, Msg{T: "api", Proto: Proto})
	}}}
	go w.run()
	return w
}

func (w *Worker) httpClient() *http.Client { return w.hc }
func (w *Worker) Online() bool             { w.mu.Lock(); defer w.mu.Unlock(); return w.online }

func (w *Worker) open(ctx context.Context, m Msg) (net.Conn, error) {
	w.mu.Lock()
	addr := w.addr
	w.mu.Unlock()
	c, err := w.app.dialHost(ctx, addr, w.fp)
	if err != nil {
		return nil, err
	}
	if err := writeMsg(c, m); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (w *Worker) run() {
	wait := time.Second
	for w.ctx.Err() == nil {
		c, err := w.open(w.ctx, Msg{T: "control", Proto: Proto})
		if err == nil {
			t := time.Now()
			err = w.session(c)
			c.Close()
			if time.Since(t) > 20*time.Second {
				wait = time.Second
			}
		}
		w.app.stopRPC()
		w.mu.Lock()
		w.online, w.view = false, PoolView{}
		if err != nil {
			w.err = err.Error()
		}
		w.mu.Unlock()
		if w.ctx.Err() != nil {
			return
		}
		for _, f := range w.app.Find(time.Second) { // the host may have a new address
			if f.FP == w.fp {
				w.mu.Lock()
				w.addr = f.Addr
				w.mu.Unlock()
				w.app.saveAddr(f.Addr)
			}
		}
		select {
		case <-w.ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 15*time.Second)
	}
}

func (w *Worker) session(c net.Conn) error {
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	go func() { <-ctx.Done(); c.Close() }()
	go func() {
		for ctx.Err() == nil {
			i := w.app.localInfo()
			if writeMsg(c, Msg{T: "info", Info: &i}) != nil {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}()
	for {
		m, err := readMsg(c, 9*time.Second)
		if err != nil {
			return errors.New("lost contact with the pool")
		}
		switch m.T {
		case "version":
			return errors.New("the devices run different versions of Potts; update both")
		case "denied":
			return errors.New("the pool no longer accepts this device; join it again")
		case "state":
			if m.State == nil {
				continue
			}
			w.mu.Lock()
			w.online, w.err, w.view = true, "", *m.State
			w.mu.Unlock()
		case "rpc_start":
			go w.app.startRPC()
		case "rpc_stop":
			go w.app.stopRPC()
		case "open":
			go func(id, target string) {
				port := w.app.targetPort(target)
				if port == 0 {
					return
				}
				l, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
				if err != nil {
					return
				}
				s, err := w.open(ctx, Msg{T: "stream", ID: id, Proto: Proto})
				if err != nil {
					l.Close()
					return
				}
				stop := context.AfterFunc(ctx, func() { s.Close(); l.Close() })
				defer stop()
				pipe(s, l)
			}(m.ID, m.V)
		}
	}
}

func init() { log.SetFlags(log.Ltime) }

// noCrash keeps one bad connection from taking the whole app down.
func noCrash(where string) {
	if e := recover(); e != nil {
		log.Printf("recovered in %s: %v", where, e)
	}
}
