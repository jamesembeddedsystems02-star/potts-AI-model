package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testApp(t *testing.T) *App {
	t.Helper()
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "models"), 0o700)
	a, err := NewApp(d, d, "linux", "test", 0, "tok")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestPairCode(t *testing.T) {
	x := pairCode("h", "w", "n1", "n2")
	if len(x) != 6 || x != pairCode("h", "w", "n1", "n2") {
		t.Fatal("code must be stable and six digits", x)
	}
	for _, y := range []string{pairCode("H", "w", "n1", "n2"), pairCode("h", "W", "n1", "n2"), pairCode("h", "w", "n", "n2"), pairCode("h", "w", "n1", "n")} {
		if x == y {
			t.Fatal("every input must change the code")
		}
	}
}

func TestIdentityIsStable(t *testing.T) {
	d := t.TempDir()
	_, a, err := loadIdentity(d)
	_, b, _ := loadIdentity(d)
	if err != nil || a != b || len(a) != 64 {
		t.Fatal(a, b, err)
	}
	if st, _ := os.Stat(filepath.Join(d, "identity.pem")); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows protects it through the user's profile folder instead
		t.Fatal("identity must be private", st.Mode())
	}
}

func TestClipRemovesTricks(t *testing.T) {
	if s := clip("  My\u202Ephone\x00\n ", 40); s != "Myphone" {
		t.Fatalf("%q", s)
	}
	if clip("", 5) != "Unnamed device" || clip("abcdefgh", 3) != "abc" {
		t.Fatal("clip")
	}
}

func TestCheckURL(t *testing.T) {
	for _, s := range []string{"https://openrouter.ai/api/v1", "http://localhost:20128/v1", "http://192.168.1.5:8000/v1"} {
		if _, err := checkURL(s); err != nil {
			t.Error(s, err)
		}
	}
	for _, s := range []string{"http://example.com/v1", "ftp://x/y", "https://u:p@x.com", "", "http://8.8.8.8/v1", "http://localhost.evil.com/v1"} {
		if _, err := checkURL(s); err == nil {
			t.Error("accepted", s)
		}
	}
}

func TestSavedKeyNeverFollowsAChangedAddress(t *testing.T) {
	a := testApp(t)
	if err := a.saveProvider(Provider{Name: "x", URL: "https://good.example/v1", Model: "m", Key: "secret"}); err != nil {
		t.Fatal(err)
	}
	p := a.providers()[0]
	p.Key, p.URL = "", "https://evil.example/v1"
	a.saveProvider(p)
	if k := a.providers()[0].Key; k != "" {
		t.Fatal("key leaked to a new address", k)
	}
}

func TestUIGuards(t *testing.T) {
	a := testApp(t)
	u, err := a.ServeUI("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := u[:strings.Index(u, "/?")]
	get := func(mod func(*http.Request)) int {
		r, _ := http.NewRequest("GET", base+"/api/state", nil)
		mod(r)
		s, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		s.Body.Close()
		return s.StatusCode
	}
	if c := get(func(*http.Request) {}); c != 403 {
		t.Error("no token:", c)
	}
	if c := get(func(r *http.Request) { r.Header.Set("X-Potts", "tok") }); c != 200 {
		t.Error("token:", c)
	}
	if c := get(func(r *http.Request) { r.Header.Set("X-Potts", "tok"); r.Host = "evil.example" }); c != 403 {
		t.Error("rebinding:", c)
	}
}

func TestRemovedDeviceIsRefusedOnOpenConnections(t *testing.T) {
	a := testApp(t)
	h := &Host{app: a, active: map[string]int{}}
	hd := h.onlyTrusted(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	call := func() int {
		r := httptest.NewRequest("GET", "/", nil)
		w := httptest.NewRecorder()
		hd.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerKey{}, "fp1")))
		return w.Code
	}
	if call() != 403 {
		t.Fatal("stranger allowed")
	}
	a.trust("fp1", "phone")
	if call() != 200 {
		t.Fatal("paired device refused")
	}
	a.mu.Lock()
	delete(a.cfg.Trusted, "fp1")
	a.mu.Unlock()
	if call() != 403 {
		t.Fatal("removed device still allowed")
	}
	a.trust("fp1", "phone")
	h.active["fp1"] = 8
	if call() != 429 {
		t.Fatal("no per-device limit")
	}
}

func TestUnpairedDeviceCannotJoin(t *testing.T) {
	a := testApp(t)
	a.poolPort = freePort()
	h, err := a.startHost()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	b := testApp(t)
	c, err := b.dialHost(context.Background(), "127.0.0.1:"+itoa(a.poolPort), "")
	if err != nil {
		t.Fatal(err)
	}
	writeMsg(c, Msg{T: "control", Proto: Proto})
	if m, err := readMsg(c, 5*time.Second); err != nil || m.T != "denied" {
		t.Fatal(m, err)
	}
	if _, err := b.dialHost(context.Background(), "127.0.0.1:"+itoa(a.poolPort), strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong host fingerprint accepted")
	}
	if _, err := tls.Dial("tcp", "127.0.0.1:"+itoa(a.poolPort), &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}); err == nil {
		t.Fatal("old TLS accepted")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func node(name string, mb int64, tps float64, mod func(*Info)) *Node {
	i := Info{Name: name, Share: true, Engine: "ready", ModelMB: mb, TPS: tps, Battery: -1, Charging: true}
	if mod != nil {
		mod(&i)
	}
	return &Node{id: name, info: i, tps: tps, ctx: context.Background(), send: func(Msg) error { return nil }}
}

func TestScheduler(t *testing.T) {
	s := newSched()
	s.nodes = []*Node{
		node("quick", 500, 30, nil), node("big", 5000, 8, nil),
		node("hot", 500, 99, func(i *Info) { i.Heat = 3 }), node("flat", 500, 99, func(i *Info) { i.Battery, i.Charging = 10, false }), node("private", 500, 99, func(i *Info) { i.Share = false }),
	}
	a, _ := s.acquire(context.Background(), false, false)
	b, _ := s.acquire(context.Background(), false, false)
	if a.id != "quick" || b.id != "big" {
		t.Fatal(a.id, b.id)
	}
	s.release(a, 30, nil)
	s.release(b, 8, nil)
	if c, _ := s.acquire(context.Background(), true, false); c.id != "big" {
		t.Fatal("smart picked", c.id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	s.acquire(context.Background(), false, false)
	if _, err := s.acquire(ctx, false, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("hot, flat or private device was used", err)
	}
	s.queue = maxQueue
	if _, err := s.acquire(context.Background(), false, false); err == nil {
		t.Fatal("no queue limit")
	}
}

func TestHotDevicePausesForItsOwner(t *testing.T) {
	s := newSched()
	n := node("me", 500, 10, func(i *Info) { i.Heat = 4 })
	n.send = nil
	s.nodes = []*Node{n}
	if _, err := s.acquire(context.Background(), false, false); err == nil || !strings.Contains(err.Error(), "too hot") {
		t.Fatal(err)
	}
}

func TestDamagedSettingsAreKeptAndReset(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "config.json"), []byte("{oops"), 0o600)
	a, err := NewApp(d, d, "linux", "n", 0, "t")
	if err != nil || !a.cfg.Share || len(a.cfg.Trusted) != 0 {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "config.damaged.json")); err != nil {
		t.Fatal(err)
	}
}

func TestGGUFHugeArrayEnds(t *testing.T) {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, []uint32{0x46554747, 3})
	binary.Write(&b, binary.LittleEndian, []uint64{0, 1, 1})
	b.WriteString("x")
	binary.Write(&b, binary.LittleEndian, []uint32{9, 99})
	binary.Write(&b, binary.LittleEndian, uint64(1<<62))
	p := filepath.Join(t.TempDir(), "m")
	os.WriteFile(p, b.Bytes(), 0o600)
	done := make(chan error, 1)
	go func() { _, err := ggufLayers(p); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("endless loop")
	}
}

func FuzzGGUF(f *testing.F) {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, []uint32{0x46554747, 3})
	binary.Write(&b, binary.LittleEndian, []uint64{0, 1, 13})
	b.WriteString("x.block_count")
	binary.Write(&b, binary.LittleEndian, []uint32{4, 24})
	f.Add(b.Bytes())
	f.Add([]byte("GGUF"))
	p := filepath.Join(f.TempDir(), "m")
	f.Fuzz(func(t *testing.T, d []byte) {
		os.WriteFile(p, d, 0o600)
		n, err := ggufLayers(p)
		if bytes.Equal(d, b.Bytes()) && (n != 24 || err != nil) {
			t.Fatal(n, err)
		}
	})
}

func TestCheckCode(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		lang, code   string
		checked, bad bool
	}{
		{"json", `{"a":1}`, true, false}, {"json", `{"a":1,}`, true, true}, {"json", `{} x`, true, true},
		{"go", "package main\nfunc main() {}", true, false}, {"go", "func f() {", true, true},
		{"cpp", "int main(){", false, false},
	} {
		if r := checkCode(ctx, c.lang, c.code); r.Checked != c.checked || (r.Error != "") != c.bad {
			t.Errorf("%s %q: %+v", c.lang, c.code, r)
		}
	}
	if r := checkCode(ctx, "python", "def f(:\n  pass"); r.Checked && r.Error == "" {
		t.Error("python error missed")
	}
	mark := filepath.Join(t.TempDir(), "ran")
	if r := checkCode(ctx, "python", "open("+strconv.Quote(mark)+",'w')"); r.Error != "" {
		t.Error(r)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("checking must never run the code")
	}
}

func TestFit(t *testing.T) {
	long := strings.Repeat("x", 9000)
	rq := ChatReq{MaxTokens: 3500, Messages: []ChatMsg{{"system", "s"}, {"user", long}, {"assistant", long}, {"user", "last"}}}
	g := fit(rq, 4096)
	if g.Messages[0].Role != "system" || g.Messages[len(g.Messages)-1].Content != "last" || len(rq.Messages) != 4 {
		t.Fatal("system prompt and last message must stay, input must not change")
	}
	n := 0
	for _, m := range g.Messages {
		n += len(m.Content) / 3
	}
	if n+g.MaxTokens > 4096 {
		t.Fatal("does not fit", n, g.MaxTokens)
	}
}

func TestCodeJobsGoToTheBestCoder(t *testing.T) {
	s := newSched()
	a, b := node("general", 1200, 50, nil), node("coder", 1000, 12, nil)
	a.info.Model, b.info.Model = "Qwen3.5-2B-Q4_0.gguf", codeS
	s.nodes = []*Node{a, b}
	if n, _ := s.acquire(context.Background(), false, true); n.id != "coder" {
		t.Fatal(n.id)
	}
}

func TestPreviewIsSealed(t *testing.T) {
	a := testApp(t)
	a.hold("page", "<p>x")
	w := httptest.NewRecorder()
	a.preview(w, nil)
	p := w.Header().Get("Content-Security-Policy")
	for _, s := range []string{"sandbox allow-scripts;", "default-src 'none'", "connect-src 'none'"} {
		if !strings.Contains(p, s) {
			t.Error("missing", s)
		}
	}
	if strings.Contains(p, "allow-same-origin") || a.hold("page", strings.Repeat("x", 2<<20)) == nil {
		t.Error("preview is not sealed or limited")
	}
}

func TestAutoUninstallRules(t *testing.T) {
	now := time.Now()
	old, fresh := now.Add(-20*24*time.Hour).Unix(), now.Unix()
	ms := []Model{{File: "mine", Have: true}, {File: "auto", Have: true}, {File: "voice", Kind: "voice", Have: true}}
	g := Manage{Got: map[string]bool{"auto": true, "voice": true}, Used: map[string]int64{"mine": old, "auto": old, "voice": fresh}}
	big := int64(50e9)
	if x := removable(ms, g, nil, nil, big, now); x == nil || x.file != "auto" {
		t.Fatal("unused automatic model must go", x)
	}
	if x := removable(ms, g, []string{"auto"}, nil, big, now); x != nil {
		t.Fatal("model in use removed", x)
	}
	delete(g.Got, "auto")
	if x := removable(ms, g, nil, map[string]float64{"mine": 0.1}, 1, now); x == nil || x.file != "voice" {
		t.Fatal("with full storage only an automatic model may go", x)
	}
	g.Got = map[string]bool{}
	if x := removable(ms, g, nil, nil, 1, now); x != nil {
		t.Fatal("owner's model removed", x)
	}
	if x := removable(ms[:1], Manage{Got: map[string]bool{"mine": true}, Used: map[string]int64{}}, nil, nil, 1, now); x != nil {
		t.Fatal("last chat model removed", x)
	}
}

func TestTaskModelsExist(t *testing.T) {
	for _, task := range []string{"code", "write", "voice"} {
		for _, ram := range []int{2, 4, 8, 16, 64} {
			for _, p := range []string{"android", "windows"} {
				if f := taskModel(task, p, ram); f != "" {
					if m, ok := inCatalog(f); !ok || m.Size > autoMaxSize || m.RAM > ram+2 {
						t.Error(task, p, ram, f)
					}
				}
			}
		}
	}
}

func TestLibrary(t *testing.T) {
	a := testApp(t)
	for _, v := range []libReq{{Kind: "site", URL: "http://x.com"}, {Kind: "site", URL: "javascript:alert(1)"}, {Kind: "site", URL: "https://u:p@x.com"}, {Kind: "skill", ID: "../x"}, {Kind: "mine", Name: "n"}, {Kind: "app"}, {Kind: "?"}} {
		if a.libAdd(v) == nil {
			t.Error("accepted", v)
		}
	}
	if err := a.libAdd(libReq{Kind: "app", Name: "Timer", Text: "<p>hi"}); err != nil {
		t.Fatal(err)
	}
	id := a.cfg.Lib.Apps[0].ID
	if _, err := os.Stat(a.appPath(id)); err != nil {
		t.Fatal(err)
	}
	a.libRemove(libReq{Kind: "app", ID: "../../config"})
	a.libRemove(libReq{Kind: "app", ID: id})
	if _, err := os.Stat(a.appPath(id)); err == nil || len(a.cfg.Lib.Apps) != 0 {
		t.Fatal("app not removed")
	}
	if cleanPath("../x.gguf") || cleanPath("/x") || cleanPath("a/../../x") || cleanPath("a?b") || !cleanPath("q4/m.gguf") {
		t.Fatal("cleanPath")
	}
}

func TestSignInIsSingleUseAndFreeOnly(t *testing.T) {
	a := testApp(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	ui, _ := a.ServeUI("127.0.0.1:0")
	base := ui[:strings.Index(ui, "/?")]
	u := a.startLogin()
	if !strings.Contains(u, "code_challenge_method=S256") || strings.Contains(u, a.login.verifier) {
		t.Fatal("verifier must stay here", u)
	}
	r, _ := http.Get(base + "/login/callback?code=x&state=wrong")
	if r.StatusCode != 400 || a.login == nil {
		t.Fatal("wrong state", r.StatusCode)
	}
	if a.useCloud("some/paid-model") == nil || a.saveProvider(Provider{ID: loginID, Name: "x", URL: "https://openrouter.ai/api/v1", Model: "a/paid"}) == nil {
		t.Fatal("paid model accepted")
	}
}

func TestHFRef(t *testing.T) {
	for in, want := range map[string][2]string{
		"https://huggingface.co/unsloth/Qwen3.5-4B-GGUF": {"unsloth/Qwen3.5-4B-GGUF", ""},
		"huggingface.co/a/b/blob/main/q/x-Q4_0.gguf":     {"a/b", "q/x-Q4_0.gguf"},
		"https://hf.co/a/b?library=gguf":                 {"a/b", ""},
		"a/b":                                            {"a/b", ""},
		"gemma":                                          {"", ""},
		"https://evil.com/a/b":                           {"", ""},
		"https://huggingface.co.evil.com/a/b":            {"", ""},
		"../../etc":                                      {"", ""},
	} {
		if r, f := hfRef(in); r != want[0] || f != want[1] {
			t.Errorf("%s: %q %q", in, r, f)
		}
	}
}

func TestPoolOnlyModelsAreNeverPickedAlone(t *testing.T) {
	a := testApp(t)
	os.WriteFile(a.modelPath("giant.gguf"), []byte("x"), 0o600)
	a.cfg.Lib.Models = []Model{{File: "giant.gguf", Pool: true, Extra: true}}
	if a.best() != "" || a.UseModel("giant.gguf") == nil {
		t.Fatal("a model for several devices must not start on one")
	}
}
