package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(v); err != nil {
		http.Error(w, "bad request", 400)
		return false
	}
	return true
}

func streamChat(w http.ResponseWriter, r *http.Request, run func(context.Context, ChatReq, func(Event)) error) {
	var rq ChatReq
	if !decode(w, r, &rq) {
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	e := json.NewEncoder(w)
	f, _ := w.(http.Flusher)
	send := func(v Event) { e.Encode(v); f.Flush() }
	if err := run(r.Context(), rq, send); err != nil && r.Context().Err() == nil {
		send(Event{Error: err.Error()})
	}
}

// poolAPI is reachable only by paired devices, over their encrypted connection.
func (a *App) poolAPI() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /chat", func(w http.ResponseWriter, r *http.Request) { streamChat(w, r, a.poolChat) })
	m.HandleFunc("POST /speak", func(w http.ResponseWriter, r *http.Request) { a.speakHTTP(w, r, false) })
	m.HandleFunc("POST /check", func(w http.ResponseWriter, r *http.Request) {
		var v struct{ Lang, Code string }
		if decode(w, r, &v) {
			json.NewEncoder(w).Encode(checkCode(r.Context(), v.Lang, v.Code))
		}
	})
	m.HandleFunc("GET /model/{file}", func(w http.ResponseWriter, r *http.Request) {
		f := r.PathValue("file")
		if f == filepath.Base(f) && strings.HasSuffix(f, ".gguf") {
			if sum, err := os.ReadFile(a.modelPath(f) + ".sha256"); err == nil {
				w.Header().Set("X-Linked-Etag", string(sum))
				http.ServeFile(w, r, a.modelPath(f))
				return
			}
		}
		http.NotFound(w, r)
	})
	return m
}

func (a *App) ServeUI(addr string) (string, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return "", err
		}
	}
	a.uiHost = l.Addr().String()
	m := http.NewServeMux()
	page, _ := uiFS.ReadFile("ui/index.html")
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src data:; media-src blob:; frame-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Write(page)
	})
	m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(a.state()) })
	m.HandleFunc("GET /api/find", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(a.Find(1500 * time.Millisecond))
	})
	m.HandleFunc("POST /api/check", a.check)
	m.HandleFunc("POST /api/speak", func(w http.ResponseWriter, r *http.Request) { a.speakHTTP(w, r, true) })
	m.HandleFunc("GET /api/app/{id}", a.libApp)
	m.HandleFunc("GET /preview", a.preview)
	m.HandleFunc("GET /api/held", a.heldFile)
	m.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) { streamChat(w, r, a.Chat) })
	m.HandleFunc("POST /api/do/{what}", a.do)
	m.HandleFunc("POST /api/import", a.importModel)
	s := &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, port, _ := strings.Cut(a.uiHost, ":"); r.URL.Path == "/login/callback" && r.Method == "GET" && (r.Host == a.uiHost || r.Host == "localhost:"+port) {
			a.loginDone(w, r)
			return
		}
		if r.Host != a.uiHost { // blocks DNS-rebinding pages
			http.Error(w, "forbidden", 403)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			a.openAI(w, r)
			return
		}
		if k := r.URL.Query().Get("k"); k != "" && r.URL.Path == "/" && same(k, a.token) {
			http.SetCookie(w, &http.Cookie{Name: "potts", Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", 303)
			return
		}
		if c, err := r.Cookie("potts"); err != nil || !same(c.Value, a.token) {
			if !same(r.Header.Get("X-Potts"), a.token) {
				http.Error(w, "Open Potts from its app.", 403)
				return
			}
		}
		if o := r.Header.Get("Origin"); r.Method == "POST" && o != "" && o != "http://"+a.uiHost {
			http.Error(w, "forbidden", 403)
			return
		}
		m.ServeHTTP(w, r)
	})}
	go s.Serve(l)
	return "http://" + a.uiHost + "/?k=" + a.token, nil
}

func same(x, y string) bool { return subtle.ConstantTimeCompare([]byte(x), []byte(y)) == 1 }

func (a *App) do(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Name, File, Addr, ID string
		Text                 string
		OK, Share, Charging  bool
		IDs, IPs             []string
		Battery              int
		Metered              bool
		Heat                 int
		Num                  int
		Provider             Provider
		Lib                  libReq
	}
	if !decode(w, r, &v) {
		return
	}
	var err error
	switch r.PathValue("what") {
	case "name":
		a.mu.Lock()
		a.cfg.Name = clip(v.Name, 40)
		a.mu.Unlock()
		a.save()
	case "share":
		a.mu.Lock()
		a.cfg.Share = v.Share
		a.mu.Unlock()
		a.save()
		if !v.Share {
			a.stopRPC()
		}
	case "device": // from the Android app
		a.mu.Lock()
		a.ips, a.battery, a.charging, a.metered, a.heat, a.reported = v.IPs, v.Battery, v.Charging, v.Metered, v.Heat, true
		a.mu.Unlock()
	case "codemode":
		a.setCodeMode(v.OK)
	case "hold-page":
		err = a.hold("page", v.Text)
	case "hold-file":
		err = a.hold("file", v.Text)
	case "googleai":
		openURL("https://gemini.google.com/app")
	case "need":
		json.NewEncoder(w).Encode(map[string]string{"note": a.need(v.Text)})
		return
	case "manage":
		a.mu.Lock()
		if v.ID == "install" {
			a.cfg.Manage.Install = v.OK
		} else {
			a.cfg.Manage.Remove = v.OK
		}
		a.mu.Unlock()
		a.save()
	case "download":
		a.owner(v.File)
		a.mu.Lock()
		a.paused = false
		a.mu.Unlock()
		err = a.StartDownload(v.File)
	case "cancel":
		a.mu.Lock()
		a.paused = true
		if a.dl != nil && a.cfg.Manage.Got[a.dl.File] { // the owner does not want this one
			delete(a.cfg.Manage.Got, a.dl.File)
			a.cfg.Manage.Skip[a.dl.File] = true
		}
		if a.dlCancel != nil {
			a.dlCancel()
		}
		if a.dl != nil && a.dl.Error != "" {
			a.dl = nil
		}
		a.mu.Unlock()
	case "use":
		a.owner(v.File)
		a.setAuto(false)
		err = a.UseModel(v.File)
	case "auto":
		a.setAuto(v.OK)
		if v.OK {
			a.autoPick()
		}
	case "delete":
		a.mu.Lock()
		a.cfg.Manage.Skip[filepath.Base(v.File)] = true // it will not come back by itself
		a.mu.Unlock()
		err = a.uninstall(v.File)
	case "lib-add":
		err = a.libAdd(v.Lib)
	case "lib-remove":
		err = a.libRemove(v.Lib)
	case "hf-add":
		err = a.addHF(r.Context(), v.Lib)
	case "hf-search", "hf-files":
		var res any
		if r.PathValue("what") == "hf-search" {
			var rs []HFRepo
			if rs, err = hfSearch(r.Context(), v.Text, v.Name); err == nil {
				freeTwins(r.Context(), rs)
			}
			res = rs
		} else {
			res, err = hfFiles(r.Context(), v.Lib.Repo, a.poolRAM())
		}
		if err == nil {
			json.NewEncoder(w).Encode(res)
			return
		}
	case "route":
		if v.ID != "" && v.ID != "offline" && v.ID != "auto" {
			err = errors.New("unknown choice")
			break
		}
		a.mu.Lock()
		a.cfg.Route, a.netDown = v.ID, time.Time{}
		a.mu.Unlock()
		a.save()
	case "context":
		if v.Num != 0 && (v.Num < 1024 || v.Num > 65536) {
			err = errors.New("unknown choice")
			break
		}
		a.mu.Lock()
		a.cfg.Ctx, a.ctxSize = v.Num, 0
		a.mu.Unlock()
		a.save()
		a.StopSplit("")
		err = a.startEngine()
	case "cloud-models":
		var ms []CloudModel
		if ms, err = cloudModels(r.Context()); err == nil {
			json.NewEncoder(w).Encode(ms)
			return
		}
	case "cloud-login":
		u := a.startLogin()
		if a.platform != "android" {
			openURL(u)
		}
		json.NewEncoder(w).Encode(map[string]string{"url": u})
		return
	case "cloud-use":
		err = a.useCloud(v.ID)
	case "open":
		var u string
		if u, err = webURL(v.Text); err == nil {
			openURL(u)
		}
	case "host":
		err = a.HostPool()
	case "leave":
		a.LeavePool()
	case "pair":
		err = a.Pair(strings.TrimSpace(v.Addr))
	case "confirm":
		a.mu.Lock()
		if j := a.joining; j != nil {
			if j.Error != "" {
				a.joining = nil
			} else {
				select {
				case j.mine <- v.OK:
				default:
				}
			}
		}
		a.mu.Unlock()
	case "answer":
		a.mu.Lock()
		h := a.host
		a.mu.Unlock()
		if h != nil {
			h.mu.Lock()
			if p := h.pending[v.ID]; p != nil {
				select {
				case p.answer <- v.OK:
				default:
				}
			}
			h.mu.Unlock()
		}
	case "forget":
		a.mu.Lock()
		for fp := range a.cfg.Trusted {
			if len(v.ID) == 16 && strings.HasPrefix(fp, v.ID) {
				delete(a.cfg.Trusted, fp)
			}
		}
		a.mu.Unlock()
		a.save()
	case "split":
		err = a.StartSplit(v.File, v.IDs)
	case "provider":
		err = a.saveProvider(v.Provider)
	case "provider-del", "provider-up":
		a.mu.Lock()
		l := a.cfg.Providers
		for i := range l {
			if l[i].ID == v.ID {
				if r.PathValue("what") == "provider-del" {
					a.cfg.Providers = append(l[:i:i], l[i+1:]...)
				} else if i > 0 {
					l[i], l[i-1] = l[i-1], l[i]
				}
				break
			}
		}
		a.mu.Unlock()
		a.save()
	case "models":
		var ms []string
		if ms, err = a.listModels(v.Provider); err == nil {
			json.NewEncoder(w).Encode(ms)
			return
		}
	case "sharegw":
		a.mu.Lock()
		a.cfg.ShareGW = v.OK
		a.mu.Unlock()
		a.save()
	case "unsplit":
		a.StopSplit("")
	case "quit":
		a.quit <- struct{}{}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	w.Write([]byte("{}"))
}

// openAI lets other programs on this device use the pool through the common API.
func (a *App) openAI(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg}})
	}
	if !same(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), a.cfg.APIKey) {
		fail(401, "wrong API key")
		return
	}
	if r.URL.Path == "/v1/models" {
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{map[string]string{"id": "potts", "object": "model"}}})
		return
	}
	if r.URL.Path != "/v1/chat/completions" || r.Method != "POST" {
		fail(404, "not found")
		return
	}
	var rq struct {
		ChatReq
		Stream bool `json:"stream"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&rq) != nil {
		fail(400, "bad request; message content must be plain text")
		return
	}
	rq.Local = !rq.Online // other programs stay on the owner's devices unless they ask
	id, now := "chatcmpl-"+randHex(8), time.Now().Unix()
	var full strings.Builder
	tokens := 0
	chunk := func(delta map[string]string, fin any) {
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": now, "model": "potts", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": fin}}})
		fmt.Fprintf(w, "data: %s\n\n", b)
		w.(http.Flusher).Flush()
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	broken := false
	if rq.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	err := a.Chat(ctx, rq.ChatReq, func(e Event) {
		if e.Reset != "" {
			full.Reset()
			if rq.Stream { // text already sent cannot be taken back
				broken = true
				cancel()
			}
		}
		if e.Text != "" {
			full.WriteString(e.Text)
			if rq.Stream {
				chunk(map[string]string{"content": e.Text}, nil)
			}
		}
		if e.Done {
			tokens = e.Tokens
		}
	})
	if rq.Stream {
		if broken || err != nil {
			fmt.Fprintf(w, "data: {\"error\":{\"message\":\"the device answering left the pool; send the request again\"}}\n\n")
			return
		}
		chunk(map[string]string{}, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
		return
	}
	if err != nil {
		fail(503, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"id": id, "object": "chat.completion", "created": now, "model": "potts", "choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": full.String()}}}, "usage": map[string]int{"completion_tokens": tokens}})
}
