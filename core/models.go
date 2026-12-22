package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type Model struct {
	File   string `json:"file"`
	Label  string `json:"label"`
	Repo   string `json:"repo"`
	Path   string `json:"path,omitempty"` // place in the repository, when not the top
	Kind   string `json:"kind"`           // "" writes text, voice speaks
	About  string `json:"about"`
	MM     string `json:"mm,omitempty"` // second file the model needs
	MMSize int64  `json:"mmSize,omitempty"`
	Pool   bool   `json:"pool"`  // too large for this device alone
	Extra  bool   `json:"extra"` // added from Hugging Face by the owner
	Size   int64  `json:"size"`
	RAM    int    `json:"ram"` // GB of device memory we suggest
	Have   bool   `json:"have"`
	Pick   bool   `json:"pick"`
	Code   bool   `json:"code"` // best coding model for this device
}

// Q4_0 files: llama.cpp repacks them at load time for ARM and AVX2, which makes them the quickest on a CPU.
var catalog = []Model{
	{File: "Qwen3.5-0.8B-Q4_0.gguf", Label: "Light", About: "Quick everyday answers", Repo: "unsloth/Qwen3.5-0.8B-GGUF", Size: 507e6, RAM: 3},
	{File: "Qwen3.5-2B-Q4_0.gguf", Label: "Medium", About: "Better answers and stories", Repo: "unsloth/Qwen3.5-2B-GGUF", Size: 1210e6, RAM: 6},
	{File: "Qwen3.5-4B-Q4_0.gguf", Label: "Large", About: "Good at code, stories and reasoning", Repo: "unsloth/Qwen3.5-4B-GGUF", Size: 2580e6, RAM: 10},
	{File: "Qwen3.5-9B-Q4_0.gguf", Label: "Extra large", About: "Strongest general model here", Repo: "unsloth/Qwen3.5-9B-GGUF", Size: 5380e6, RAM: 20},
	{File: codeS, Label: "Coder", About: "Small programs on phones and small PCs", Repo: "Qwen/Qwen2.5-Coder-1.5B-Instruct-GGUF", Size: 1070e6, RAM: 4},
	{File: codeXL, Label: "Coder, extra large", About: "Whole apps, for strong PCs", Repo: "unsloth/Qwen3-Coder-30B-A3B-Instruct-GGUF", Size: 17400e6, RAM: 32},
	{File: "gemma-4-E2B-it-Q4_0.gguf", Label: "Writer", About: "Google's small model, good at stories and many languages", Repo: "ggml-org/gemma-4-E2B-it-GGUF", Size: 2840e6, RAM: 8},
	{File: "ZONOS3-Mini.Q4_0.gguf", MM: "ZONOS3-Mini.mmproj-bf16.gguf", Kind: "voice", Label: "Natural voice", About: "Reads answers aloud in 43 languages, with Hindi, Telugu and Tamil", Repo: "prithivMLmods/ZONOS3-Mini-GGUF", Size: 456e6, MMSize: 689e6, RAM: 6},
}

func (a *App) modelPath(f string) string { return filepath.Join(a.dir, "models", filepath.Base(f)) }

func (a *App) Models() []Model {
	total, _ := memInfo()
	pick := 0 // quick answers first: phones start light, PCs with room start medium
	if a.platform != "android" && total > 7<<30 {
		pick = 1
	}
	var out []Model
	known := map[string]bool{}
	for i, m := range catalog {
		if st, err := os.Stat(a.modelPath(m.File)); err == nil {
			m.Have, m.Size = true, st.Size()
		}
		if m.MM != "" {
			known[m.MM] = true
			if _, err := os.Stat(a.modelPath(m.MM)); err != nil {
				m.Have = false
			}
			m.Size += m.MMSize
		}
		m.Pick = i == pick
		m.Code = m.File == a.codePick()
		known[m.File] = true
		out = append(out, m)
	}
	a.mu.Lock()
	extra := append([]Model(nil), a.cfg.Lib.Models...)
	a.mu.Unlock()
	for _, m := range extra {
		if known[m.File] {
			continue
		}
		if st, err := os.Stat(a.modelPath(m.File)); err == nil {
			m.Have, m.Size = true, st.Size()
		}
		known[m.File] = true
		out = append(out, m)
	}
	own, _ := filepath.Glob(filepath.Join(a.dir, "models", "*.gguf"))
	sort.Strings(own)
	for _, p := range own {
		if f := filepath.Base(p); !known[f] {
			st, _ := os.Stat(p)
			out = append(out, Model{File: f, Label: "Your own", Size: st.Size(), Have: true})
		}
	}
	return out
}

type Download struct {
	File  string `json:"file"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	From  string `json:"from"`
	Error string `json:"error"`
}

// webClient works on Android too, where Go finds no system DNS settings.
func webClient() *http.Client {
	d := &net.Dialer{Timeout: 15 * time.Second}
	if runtime.GOOS == "android" {
		d.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var nd net.Dialer
			c, err := nd.DialContext(ctx, "udp", "1.1.1.1:53")
			if err != nil {
				c, err = nd.DialContext(ctx, "udp", "8.8.8.8:53")
			}
			return c, err
		}}
	}
	https := func(r *http.Request, via []*http.Request) error {
		if len(via) > 8 || (r.URL.Scheme != "https" && via[0].URL.Scheme == "https") {
			return errors.New("refused an unsafe redirect")
		}
		return nil
	}
	return &http.Client{CheckRedirect: https, Transport: &http.Transport{DialContext: d.DialContext, Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, ResponseHeaderTimeout: 30 * time.Second}}
}

func (a *App) StartDownload(file string) error {
	var m *Model
	a.mu.Lock()
	for _, c := range append(append([]Model(nil), catalog...), a.cfg.Lib.Models...) {
		if c.File == file {
			m = &c
			break
		}
	}
	a.mu.Unlock()
	if m == nil {
		return errors.New("unknown model")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dl != nil && a.dl.Error == "" {
		return errors.New("a download is already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	dl := &Download{File: file, Total: m.Size + m.MMSize}
	a.dl, a.dlCancel = dl, cancel
	go func() {
		err := a.fetchModel(ctx, m, dl)
		a.mu.Lock()
		if ctx.Err() != nil {
			a.dl = nil
		} else if err != nil {
			dl.Error = err.Error()
		} else {
			a.dl = nil
		}
		a.mu.Unlock()
		if err == nil {
			a.modelAdded(file)
		}
	}()
	return nil
}

func (a *App) fetchModel(ctx context.Context, m *Model, dl *Download) error {
	if err := a.fetchFile(ctx, *m, 0, dl); err != nil || m.MM == "" {
		return err
	}
	a.mu.Lock()
	base := dl.Done
	a.mu.Unlock()
	return a.fetchFile(ctx, Model{File: m.MM, Repo: m.Repo, Size: m.MMSize}, base, dl)
}

func (a *App) fetchFile(ctx context.Context, m Model, base int64, dl *Download) error {
	if st, err := os.Stat(a.modelPath(m.File)); err == nil { // one of two files is already here
		a.mu.Lock()
		dl.Done = base + st.Size()
		a.mu.Unlock()
		return nil
	}
	// The pool host first: copying over the local network costs no internet data.
	if w := a.worker(); w != nil {
		c := w.httpClient()
		if err := a.fetch(ctx, c, "http://pool/model/"+m.File, "pool", m, base, dl); err == nil || ctx.Err() != nil {
			return err
		}
	}
	p := m.Path
	if p == "" {
		p = m.File
	}
	return a.fetch(ctx, webClient(), hfURL+"/"+m.Repo+"/resolve/main/"+p, "internet", m, base, dl)
}

func (a *App) fetch(ctx context.Context, c *http.Client, url, from string, m Model, base int64, dl *Download) error {
	// Hugging Face publishes the file's SHA-256 on the first (redirecting) response.
	probe := *c
	probe.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	rq, _ := http.NewRequestWithContext(ctx, "HEAD", url, nil)
	r, err := probe.Do(rq)
	if err != nil {
		return err
	}
	r.Body.Close()
	if r.StatusCode >= 400 {
		return fmt.Errorf("server answered %s", r.Status)
	}
	want := strings.Trim(r.Header.Get("X-Linked-Etag"), `"`)
	if len(want) != 64 {
		return errors.New("the server gave no checksum for this model")
	}
	part := a.modelPath(m.File) + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	have, err := io.Copy(h, f) // resume: re-hash what we already have
	if err != nil {
		return err
	}
	rq, _ = http.NewRequestWithContext(ctx, "GET", url, nil)
	if have > 0 {
		rq.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	r, err = c.Do(rq)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	switch {
	case r.StatusCode == 200:
		f.Truncate(0)
		f.Seek(0, 0)
		h.Reset()
		have = 0
	case r.StatusCode == 206:
	case r.StatusCode == 416: // already complete
	default:
		return fmt.Errorf("server answered %s", r.Status)
	}
	a.mu.Lock()
	dl.From, dl.Done = from, base+have
	if r.ContentLength > 0 && r.StatusCode != 416 {
		dl.Total = max(base+have+r.ContentLength, dl.Total+have+r.ContentLength-m.Size)
	}
	a.mu.Unlock()
	if r.StatusCode != 416 {
		buf := make([]byte, 256<<10)
		for {
			if dl.Done-base > m.Size*3/2 {
				f.Close()
				os.Remove(part)
				return errors.New("the file is much larger than expected, so it was refused")
			}
			n, e := r.Body.Read(buf)
			if n > 0 {
				if _, err := f.Write(buf[:n]); err != nil {
					return fmt.Errorf("could not save the model (is storage full?): %w", err)
				}
				h.Write(buf[:n])
				a.mu.Lock()
				dl.Done += int64(n)
				a.mu.Unlock()
			}
			if e == io.EOF {
				break
			}
			if e != nil {
				return errors.New("the connection dropped; press Download again to continue where it stopped")
			}
		}
	}
	f.Close()
	if hex.EncodeToString(h.Sum(nil)) != want {
		os.Remove(part)
		return errors.New("the downloaded file was damaged and has been removed; please try again")
	}
	os.WriteFile(a.modelPath(m.File)+".sha256", []byte(want), 0o600)
	return os.Rename(part, a.modelPath(m.File))
}
