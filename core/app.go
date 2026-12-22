package main

import (
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed ui
var uiFS embed.FS

type Config struct {
	Name      string             `json:"name"`
	Model     string             `json:"model"`
	Role      string             `json:"role"` // "", host, member
	Host      string             `json:"host"` // address, fingerprint and name of the joined pool
	HostFP    string             `json:"hostFP"`
	HostN     string             `json:"hostName"`
	Share     bool               `json:"share"`
	Auto      bool               `json:"auto"`
	Speed     map[string]float64 `json:"speed"` // measured tokens per second per model
	Trusted   map[string]string  `json:"trusted"`
	APIKey    string             `json:"apiKey"`
	Providers []Provider         `json:"providers"`
	Lib       Library            `json:"library"`
	Route     string             `json:"route"` // where chats run: "" as chosen in the chat, offline, auto
	Ctx       int                `json:"ctx"`   // chat memory chosen by the owner, 0 = automatic
	Manage    Manage             `json:"manage"`
	ShareGW   bool               `json:"shareGateway"` // paired devices may use this device's online services
}

type App struct {
	mu       sync.Mutex
	dir, eng string
	platform string
	poolPort int
	token    string
	cert     tls.Certificate
	fp       string
	cfg      Config
	sched    *Sched
	self     *Node
	llm      Proc
	rpc      Proc
	host     *Host
	wk       *Worker
	joining  *Joining
	dl       *Download
	dlCancel context.CancelFunc
	split    *Split
	ips      []string
	battery  int
	charging bool
	fails    int
	ctxSize  int
	autoNote string
	metered  bool // on mobile data: ask before large downloads
	reported bool // the Android app has told us about the network
	paused   bool
	netDown  time.Time // automatic switching leaves the internet alone until then
	heat     int
	codeMode bool
	held     held
	tts      Proc
	login    *login
	ttsOne   sync.Mutex
	ttsUsed  time.Time
	omni     *Provider
	quit     chan struct{}
	uiHost   string
}

type Split struct {
	Model   string   `json:"model"`
	State   string   `json:"state"` // starting, ready
	Note    string   `json:"note"`
	Devices []string `json:"devices"`
	cancel  context.CancelFunc
}

func NewApp(dir, eng, platform, name string, port int, token string) (*App, error) {
	a := &App{dir: dir, eng: eng, platform: platform, poolPort: port, token: token, sched: newSched(), battery: -1, charging: true, quit: make(chan struct{}, 4)}
	a.llm.state, a.rpc.state, a.tts.state = "off", "off", "off"
	a.cfg.Share, a.cfg.Auto, a.cfg.Manage = true, true, newManage()
	a.cfg.Lib.Skills = []string{"story", "translate", "summary"}
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		if err := json.Unmarshal(b, &a.cfg); err != nil {
			log.Print("settings were damaged and have been reset: ", err)
			os.Rename(filepath.Join(dir, "config.json"), filepath.Join(dir, "config.damaged.json"))
			a.cfg = Config{Share: true, Auto: true, Manage: newManage()}
		}
	}
	if a.cfg.Trusted == nil {
		a.cfg.Trusted = map[string]string{}
	}
	a.cfg.Manage.fill()
	if a.cfg.Speed == nil {
		a.cfg.Speed = map[string]float64{}
	}
	if a.cfg.APIKey == "" {
		a.cfg.APIKey = "potts-" + randHex(20)
	}
	if a.cfg.Name == "" {
		a.cfg.Name = name
	}
	if a.cfg.Name == "" {
		h, _ := os.Hostname()
		a.cfg.Name = clip(h, 40)
	}
	var err error
	if a.cert, a.fp, err = loadIdentity(dir); err != nil {
		return nil, err
	}
	a.self = &Node{id: a.fp, ctx: context.Background()}
	a.self.dial = func(ctx context.Context, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", a.targetPort("llm")))
	}
	a.self.initHTTP()
	a.save()
	a.sched.update(a.self, a.localInfo(), true)
	go func() {
		for range time.Tick(700 * time.Millisecond) {
			a.sched.update(a.self, a.localInfo(), false)
		}
	}()
	return a, nil
}

func (a *App) save() { // call without mu
	a.mu.Lock()
	b, _ := json.MarshalIndent(a.cfg, "", " ")
	a.mu.Unlock()
	p := filepath.Join(a.dir, "config.json")
	if os.WriteFile(p+".tmp", b, 0o600) == nil {
		os.Rename(p+".tmp", p)
	}
}

func (a *App) Name() string    { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg.Name }
func (a *App) worker() *Worker { a.mu.Lock(); defer a.mu.Unlock(); return a.wk }
func (a *App) trusted(fp string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.cfg.Trusted[fp]
	return ok
}
func (a *App) trust(fp, name string) { a.mu.Lock(); a.cfg.Trusted[fp] = name; a.mu.Unlock(); a.save() }
func (a *App) saveAddr(s string)     { a.mu.Lock(); a.cfg.Host = s; a.mu.Unlock(); a.save() }

func (a *App) IPs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.platform == "android" { // Android hides interfaces from native code
		return a.ips
	}
	var out []string
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		l := strings.ToLower(i.Name)
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || strings.Contains(l, "vethernet") || strings.Contains(l, "docker") || strings.Contains(l, "virtualbox") || strings.Contains(l, "vmware") {
			continue
		}
		ad, _ := i.Addrs()
		for _, x := range ad {
			if n, ok := x.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
				out = append(out, n.IP.String())
			}
		}
	}
	return out
}

func (a *App) localInfo() Info {
	total, free := memInfo()
	b, ch := powerInfo()
	es, em := a.llm.State()
	rs, _ := a.rpc.State()
	a.llm.mu.Lock()
	key := a.llm.key
	a.llm.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.platform == "android" {
		b, ch = a.battery, a.charging
	}
	i := Info{ID: a.fp[:16], Name: a.cfg.Name, Platform: a.platform, CPUs: runtime.NumCPU(), RAM: total, Free: free, Battery: b, Charging: ch, Share: a.cfg.Share || a.wk == nil, Engine: es, Model: em, RPC: rs, Host: a.wk == nil, Key: key, TPS: a.cfg.Speed[em], Heat: a.heat, Ctx: a.ctxSize}
	if em != "" {
		if st, err := os.Stat(a.modelPath(em)); err == nil {
			i.ModelMB = st.Size() >> 20
		}
	}
	return i
}

func (a *App) targetPort(t string) int {
	p := &a.llm
	if t == "rpc" {
		p = &a.rpc
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != "ready" && p.state != "starting" {
		return 0
	}
	return p.port
}

// ---- pool membership -------------------------------------------------------------

func (a *App) Resume() {
	if a.autoOn() {
		a.autoPick()
	} else {
		a.startEngine()
	}
	go a.autoLoop()
	go a.guestSetup()
	go a.findOmni()
	go a.voiceIdle()
	go a.manageLoop()
	a.mu.Lock()
	c := a.cfg
	a.mu.Unlock()
	switch c.Role {
	case "host":
		if err := a.HostPool(); err != nil {
			log.Print(err)
		}
	case "member":
		a.JoinPool(c.Host, c.HostFP, c.HostN)
	}
}

func (a *App) HostPool() error {
	a.LeavePool()
	h, err := a.startHost()
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.host, a.cfg.Role = h, "host"
	a.mu.Unlock()
	a.save()
	return nil
}

func (a *App) JoinPool(addr, fp, name string) {
	a.LeavePool()
	w := a.startWorker(addr, fp, name)
	a.mu.Lock()
	a.wk = w
	a.cfg.Role, a.cfg.Host, a.cfg.HostFP, a.cfg.HostN = "member", addr, fp, name
	a.mu.Unlock()
	a.save()
}

func (a *App) LeavePool() {
	a.StopSplit("")
	a.mu.Lock()
	h, w := a.host, a.wk
	a.host, a.wk, a.joining, a.cfg.Role = nil, nil, nil, ""
	a.mu.Unlock()
	if h != nil {
		h.Close()
	}
	if w != nil {
		w.cancel()
		a.stopRPC()
	}
	a.save()
}

func (a *App) Shutdown() {
	a.mu.Lock()
	h, w, c := a.host, a.wk, a.dlCancel
	a.mu.Unlock()
	if c != nil {
		c()
	}
	if h != nil {
		h.Close()
	}
	if w != nil {
		w.cancel()
	}
	a.tts.Stop()
	a.rpc.Stop()
	a.llm.Stop()
}

// PoolView is typed on both ends: a member decodes and re-encodes it, so only
// numbers and plain strings from the host ever reach the member's page.
type PoolView struct {
	Name    string `json:"name"`
	Nodes   []Info `json:"nodes"`
	Queue   int    `json:"queue"`
	Gateway bool   `json:"gateway"`
	Split   *Split `json:"split,omitempty"`
}

// poolView is what every device in the pool may see.
func (a *App) poolView() PoolView {
	a.sched.mu.Lock()
	list := []Info{}
	for _, n := range a.sched.nodes {
		i := n.info
		i.Key, i.TPS, i.Jobs, i.Total = "", n.tps, n.busy, n.done
		list = append(list, i)
	}
	q := a.sched.queue
	a.sched.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	v := PoolView{Name: a.cfg.Name, Nodes: list, Queue: q, Gateway: a.cfg.ShareGW && (len(a.cfg.Providers) > 0 || a.omni != nil)}
	if a.split != nil {
		s := *a.split
		v.Split = &s
	}
	return v
}

func (a *App) state() map[string]any {
	models := a.Models()
	ips := a.IPs()
	self := a.localInfo()
	self.Key = ""
	view := a.poolView()
	a.llm.mu.Lock()
	lastErr := ""
	if a.llm.state == "failed" {
		lastErr = a.llm.last
	}
	a.llm.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	s := map[string]any{"version": Version, "self": self, "models": models, "model": a.cfg.Model, "share": a.cfg.Share, "ips": ips, "port": a.poolPort, "role": a.cfg.Role, "engineError": lastErr, "auto": a.cfg.Auto, "autoNote": a.autoNote, "context": a.ctxSize, "codeMode": a.codeMode, "speed": a.cfg.Speed[a.cfg.Model], "apiKey": a.cfg.APIKey, "route": a.cfg.Route, "ctxChoice": a.cfg.Ctx, "api": "http://" + a.uiHost + "/v1"}
	ps := []Provider{}
	for _, p := range a.cfg.Providers {
		p.HasK, p.Key = p.Key != "", ""
		ps = append(ps, p)
	}
	s["providers"], s["shareGateway"], s["omni"], s["metered"], s["platform"] = ps, a.cfg.ShareGW, a.omni != nil, a.metered, a.platform
	got := map[string]bool{}
	for k := range a.cfg.Manage.Got {
		got[k] = true
	}
	s["library"], s["manage"] = a.cfg.Lib, map[string]any{"install": a.cfg.Manage.Install, "remove": a.cfg.Manage.Remove, "got": got}
	if a.dl != nil {
		s["download"] = *a.dl
	}
	if a.joining != nil {
		s["joining"] = *a.joining
	}
	if h := a.host; h != nil {
		h.mu.Lock()
		p := []PairReq{}
		for _, r := range h.pending {
			p = append(p, PairReq{ID: r.ID, Name: r.Name, Code: r.Code})
		}
		h.mu.Unlock()
		s["pending"] = p
		tr := map[string]string{}
		for fp, n := range a.cfg.Trusted {
			tr[fp[:16]] = n
		}
		s["trusted"] = tr
	}
	if w := a.wk; w != nil {
		w.mu.Lock()
		s["member"] = map[string]any{"online": w.online, "host": w.name, "error": w.err}
		if w.online {
			view = w.view
		}
		w.mu.Unlock()
	}
	s["pool"] = view
	return s
}

// Chat answers from an online service when asked to, otherwise from the pool or this device.
func (a *App) Chat(ctx context.Context, rq ChatReq, emit func(Event)) error {
	w := a.worker()
	if w != nil && !w.Online() {
		w = nil
	}
	a.mu.Lock()
	route, down := a.cfg.Route, time.Now().Before(a.netDown)
	a.mu.Unlock()
	switch route {
	case "offline":
		if rq.Online {
			emit(Event{Reset: "Online", Note: "Potts is set to offline only"})
		}
		rq.Online = false
	case "auto":
		if !rq.Online && !rq.Local && !down && len(a.providers()) > 0 {
			rq.Online = true
			defer func() {
				if !a.lastOnlineOK() {
					a.mu.Lock()
					a.netDown = time.Now().Add(time.Minute)
					a.mu.Unlock()
				}
			}()
		}
	}
	if rq.Online {
		var err error
		if len(a.providers()) > 0 {
			err = a.online(ctx, rq, emit)
		} else if w != nil {
			err = a.viaHost(ctx, w, rq, emit)
		} else {
			err = errors.New("no online service was found")
		}
		if err == nil || ctx.Err() != nil {
			return err
		}
		emit(Event{Reset: "Online", Note: err.Error()})
		rq.Online = false // the offline model takes over
	}
	if w != nil {
		err := a.viaHost(ctx, w, rq, emit)
		if err == nil || ctx.Err() != nil || !errors.Is(err, errHostGone) {
			return err
		}
	}
	return a.sched.dispatch(ctx, rq, emit)
}

var errHostGone = errors.New("lost contact with the pool")

func (a *App) viaHost(ctx context.Context, w *Worker, rq ChatReq, emit func(Event)) error {
	b, _ := json.Marshal(rq)
	h, _ := http.NewRequestWithContext(ctx, "POST", "http://pool/chat", strings.NewReader(string(b)))
	r, err := w.httpClient().Do(h)
	if err != nil {
		return errHostGone
	}
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	for {
		var e Event
		if err := d.Decode(&e); err != nil {
			emit(Event{Reset: w.name})
			return errHostGone
		}
		if e.Error != "" {
			return errors.New(e.Error)
		}
		emit(e)
		if e.Done {
			return nil
		}
	}
}

// poolChat serves a paired device.
func (a *App) poolChat(ctx context.Context, rq ChatReq, emit func(Event)) error {
	if rq.Online {
		a.mu.Lock()
		ok := a.cfg.ShareGW
		a.mu.Unlock()
		if !ok {
			return errors.New("the pool host does not share its online services")
		}
		return a.online(ctx, rq, emit)
	}
	return a.sched.dispatch(ctx, rq, emit)
}

// lastOnlineOK tells whether any online service worked the last time it was tried.
func (a *App) lastOnlineOK() bool {
	for _, p := range a.providers() {
		if p.Error == "" {
			return true
		}
	}
	return false
}
