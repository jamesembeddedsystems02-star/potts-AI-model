package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Code mode: prefers the model that writes the best code, keeps enough room for
// whole programs, and checks results without ever running them on this device.
// Web pages are run only inside a sealed preview frame (see preview).

// codeRank orders models by how well they write code. Unknown files get a modest place.
func codeRank(file string, sizeMB int64) float64 {
	f := strings.ToLower(file)
	switch {
	case strings.HasPrefix(f, "qwen3-coder-30b"):
		return 9
	case strings.HasPrefix(f, "qwen3.5-9b"):
		return 6
	case strings.HasPrefix(f, "qwen3.5-4b"):
		return 5
	case strings.HasPrefix(f, "qwen2.5-coder-1.5b"):
		return 3
	case strings.HasPrefix(f, "qwen3.5-2b"):
		return 2
	case strings.HasPrefix(f, "qwen3.5-0.8b"):
		return 1
	}
	r := min(float64(sizeMB)/1000, 6)
	if strings.Contains(f, "cod") {
		r += 1.5
	}
	return r
}

func onlyCoder(file string) bool { return strings.Contains(strings.ToLower(file), "coder") }

// codePick is the coding model worth downloading on this device.
func (a *App) codePick() string {
	total, _ := memInfo()
	gb := int((total + 1<<29) >> 30)
	if a.platform != "android" {
		if gb >= 31 {
			return codeXL
		}
		if gb >= 10 {
			return codeL
		}
	}
	return codeS
}

const (
	codeS  = "qwen2.5-coder-1.5b-instruct-q4_0.gguf"
	codeL  = "Qwen3.5-4B-Q4_0.gguf"
	codeXL = "Qwen3-Coder-30B-A3B-Instruct-Q4_0.gguf"
)

// setCodeMode lets automatic mode swap to the best installed coding model, and back.
func (a *App) setCodeMode(on bool) {
	a.mu.Lock()
	changed := a.codeMode != on
	a.codeMode = on
	ready := a.cfg.Auto && a.split == nil && (a.wk == nil || !a.wk.Online())
	a.mu.Unlock()
	if changed && ready {
		a.autoPick()
	}
}

// fit makes a job match the device's context window: it drops the oldest
// messages first and then shortens the answer. A token is taken as 3 characters.
func fit(rq ChatReq, ctx int) ChatReq {
	if ctx <= 0 {
		ctx = 2048
	}
	size := func() int {
		n := 64
		for _, m := range rq.Messages {
			n += len(m.Content)/3 + 8
		}
		return n
	}
	want := min(rq.MaxTokens, ctx/2)
	for size()+want > ctx {
		i := 0
		if len(rq.Messages) > 0 && rq.Messages[0].Role == "system" {
			i = 1
		}
		if len(rq.Messages)-i <= 1 {
			break
		}
		rq.Messages = append(append([]ChatMsg(nil), rq.Messages[:i]...), rq.Messages[i+1:]...)
	}
	rq.MaxTokens = max(min(rq.MaxTokens, ctx-size()), 128)
	return rq
}

type CheckResult struct {
	Checked bool   `json:"checked"`
	Error   string `json:"error"`
}

// checkCode looks for syntax errors only. The code itself is never executed.
func checkCode(ctx context.Context, lang, code string) CheckResult {
	switch strings.ToLower(lang) {
	case "json":
		var v any
		d := json.NewDecoder(strings.NewReader(code))
		if err := d.Decode(&v); err != nil {
			return CheckResult{true, err.Error()}
		}
		if _, err := d.Token(); err != io.EOF {
			return CheckResult{true, "there is extra text after the JSON value"}
		}
		return CheckResult{true, ""}
	case "go", "golang":
		src := code
		if !strings.Contains(code, "package ") {
			src = "package p; " + code
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "main.go", src, parser.AllErrors); err != nil {
			return CheckResult{true, clip(strings.SplitN(err.Error(), "\n", 2)[0], 300)}
		}
		return CheckResult{true, ""}
	case "python", "py", "python3":
		return checkPython(ctx, code)
	}
	return CheckResult{}
}

var pyOnce sync.Once
var pyCmd []string

func checkPython(ctx context.Context, code string) CheckResult {
	pyOnce.Do(func() {
		for _, c := range [][]string{{"python3"}, {"py", "-3"}, {"python"}} {
			if out, err := pyRun(ctx, c, "print('potts')", ""); err == nil && strings.TrimSpace(out) == "potts" {
				pyCmd = c
				return
			}
		}
	})
	if pyCmd == nil {
		return CheckResult{}
	}
	const parse = "import sys,ast\ntry:\n ast.parse(sys.stdin.buffer.read().decode('utf-8'))\nexcept SyntaxError as e:\n print('line %s: %s'%(e.lineno,e.msg))\nexcept Exception as e:\n print(type(e).__name__)"
	out, err := pyRun(ctx, pyCmd, parse, code)
	if err != nil {
		return CheckResult{}
	}
	return CheckResult{true, clipEmpty(out, 300)}
}

func clipEmpty(s string, n int) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return clip(s, n)
}

func pyRun(ctx context.Context, cmd []string, script, in string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, cmd[0], append(append([]string{}, cmd[1:]...), "-I", "-c", script)...)
	c.Stdin = strings.NewReader(in)
	var out bytes.Buffer
	c.Stdout = &out
	err := runChild(c, func(error) {})
	return out.String(), err
}

func (a *App) check(w http.ResponseWriter, r *http.Request) {
	var v struct{ Lang, Code string }
	if !decode(w, r, &v) {
		return
	}
	res := checkCode(r.Context(), v.Lang, v.Code)
	if wk := a.worker(); !res.Checked && wk != nil && wk.Online() { // a phone has no Python, the PC may
		b, _ := json.Marshal(v)
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		q, _ := http.NewRequestWithContext(ctx, "POST", "http://pool/check", bytes.NewReader(b))
		if s, err := wk.httpClient().Do(q); err == nil {
			json.NewDecoder(io.LimitReader(s.Body, 4096)).Decode(&res)
			s.Body.Close()
		}
	}
	json.NewEncoder(w).Encode(res)
}

// Held is one text the page has handed over: a page to preview or a file to save.
type held struct {
	mu   sync.Mutex
	page string
	file string
}

func (a *App) hold(kind, text string) error {
	if len(text) > 1<<20 {
		return errors.New("that file is too large")
	}
	a.held.mu.Lock()
	defer a.held.mu.Unlock()
	if kind == "file" {
		a.held.file = text
	} else {
		a.held.page = text
	}
	return nil
}

// preview serves generated pages. The sandbox gives them their own empty origin: no cookies,
// no access to Potts, no network, no links out, no pop-ups. They can only draw and compute.
func (a *App) preview(w http.ResponseWriter, _ *http.Request) {
	a.held.mu.Lock()
	p := a.held.page
	a.held.mu.Unlock()
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), clipboard-read=(), clipboard-write=()")
	h.Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline' 'unsafe-eval'; style-src 'unsafe-inline'; img-src data: blob:; media-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-src 'none'; frame-ancestors 'self'")
	io.WriteString(w, p)
}

func (a *App) heldFile(w http.ResponseWriter, _ *http.Request) {
	a.held.mu.Lock()
	defer a.held.mu.Unlock()
	w.Header().Set("Content-Type", "application/octet-stream")
	io.WriteString(w, a.held.file)
}
