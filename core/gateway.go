package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Provider is an online service with the common OpenAI-style API: OmniRoute,
// OpenRouter, Groq, Gemini and others. Keys stay in this device's settings file.
type Provider struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Model string `json:"model"`
	Key   string `json:"key,omitempty"`
	HasK  bool   `json:"hasKey"`
	Error string `json:"error"`
}

func checkURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(s), "/"))
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("enter the full address, for example https://openrouter.ai/api/v1")
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	local := h == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsPrivate()))
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return "", errors.New("the address must start with https:// unless it is on your own network")
	}
	return u.String(), nil
}

func (a *App) providers() []Provider {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := append([]Provider(nil), a.cfg.Providers...)
	if a.omni != nil {
		l = append(l, *a.omni)
	}
	return l
}

func (a *App) saveProvider(p Provider) error {
	u, err := checkURL(p.URL)
	if err != nil {
		return err
	}
	if p.ID == loginID && !isFree(strings.TrimSpace(p.Model)) {
		return errors.New("only free models can be used with this sign-in")
	}
	p.URL, p.Name, p.Model, p.Key = u, clip(p.Name, 40), strings.TrimSpace(p.Model), strings.TrimSpace(p.Key)
	if p.Model == "" {
		return errors.New("choose a model")
	}
	p.Error = ""
	a.mu.Lock()
	done := false
	for i, o := range a.cfg.Providers {
		if o.ID == p.ID && p.ID != "" {
			if p.Key == "" && o.URL == p.URL { // never send a saved key to a changed address
				p.Key = o.Key
			}
			a.cfg.Providers[i], done = p, true
		}
	}
	if !done {
		p.ID = randHex(6)
		a.cfg.Providers = append(a.cfg.Providers, p)
	}
	a.mu.Unlock()
	a.save()
	return nil
}

func (a *App) listModels(p Provider) ([]string, error) {
	u, err := checkURL(p.URL)
	if err != nil {
		return nil, err
	}
	if p.Key == "" {
		for _, o := range a.providers() {
			if o.ID == p.ID && o.URL == u {
				p.Key = o.Key
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rq, _ := http.NewRequestWithContext(ctx, "GET", u+"/models", nil)
	if p.Key != "" {
		rq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(p.Key))
	}
	r, err := webClient().Do(rq)
	if err != nil {
		return nil, errors.New("could not reach that address")
	}
	defer r.Body.Close()
	if r.StatusCode == 401 || r.StatusCode == 403 {
		return nil, errors.New("the service did not accept this key")
	}
	var v struct{ Data []struct{ ID string } }
	if r.StatusCode != 200 || json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&v) != nil {
		return nil, fmt.Errorf("the service answered %s; you can still type a model name", r.Status)
	}
	out := []string{}
	for _, m := range v.Data {
		out = append(out, strings.TrimPrefix(m.ID, "models/"))
	}
	return out, nil
}

// online tries the providers in the owner's order. A limit or an outage moves on to the next.
func (a *App) online(ctx context.Context, rq ChatReq, emit func(Event)) error {
	if rq.MaxTokens <= 0 {
		rq.MaxTokens = 2048
	}
	last := errors.New("no online service is set up")
	for _, p := range a.providers() {
		emit(Event{Node: p.Name, Model: p.Model, Online: true})
		started := false
		n, t := 0, time.Now()
		body := map[string]any{"model": p.Model, "messages": rq.Messages, "max_tokens": rq.MaxTokens, "stream": true}
		if rq.Code {
			body["temperature"] = 0.2
		}
		tok, _, err := complete(ctx, webClient(), p.URL+"/chat/completions", p.Key, body, func(s string) {
			if !started {
				t = time.Now()
			}
			started = true
			n++
			emit(Event{Text: s})
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		} else if !started {
			err = errors.New("empty answer")
			msg = err.Error()
		}
		a.mu.Lock()
		for i := range a.cfg.Providers {
			if a.cfg.Providers[i].ID == p.ID {
				a.cfg.Providers[i].Error = msg
			}
		}
		a.mu.Unlock()
		if err == nil {
			if tok == 0 {
				tok = n
			}
			emit(Event{Done: true, Node: p.Name, Model: p.Model, Online: true, Tokens: tok, TPS: float64(tok) / max(time.Since(t).Seconds(), 0.05)})
			return nil
		}
		last = fmt.Errorf("%s: %w", p.Name, err)
		if started {
			emit(Event{Reset: p.Name})
		}
	}
	return last
}

// complete streams one chat completion from any OpenAI-style server.
func complete(ctx context.Context, c *http.Client, addr, key string, body map[string]any, text func(string)) (int, float64, error) {
	b, _ := json.Marshal(body)
	h, err := http.NewRequestWithContext(ctx, "POST", addr, bytes.NewReader(b))
	if err != nil {
		return 0, 0, err
	}
	h.Header.Set("Content-Type", "application/json")
	if key != "" {
		h.Header.Set("Authorization", "Bearer "+key)
	}
	r, err := c.Do(h)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address
		}
		return 0, 0, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		var e struct{ Error struct{ Message string } }
		json.Unmarshal(b, &e)
		m := ""
		if e.Error.Message != "" {
			m = ": " + clip(e.Error.Message, 200)
		}
		switch r.StatusCode {
		case 400:
			return 0, 0, badRequest{errors.New("the request was refused" + m)}
		case 402:
			return 0, 0, errors.New("this model costs money and the account has no credit")
		case 401, 403:
			return 0, 0, errors.New("the key was not accepted")
		case 429:
			return 0, 0, errors.New("free limit reached for now")
		}
		return 0, 0, fmt.Errorf("answered %s%s", r.Status, m)
	}
	sc := bufio.NewScanner(r.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	tokens, tps, fin := 0, 0.0, false
	for sc.Scan() {
		d, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		d = strings.TrimSpace(d)
		if d == "[DONE]" {
			return tokens, tps, nil
		}
		var v struct {
			Choices []struct {
				Delta  struct{ Content string }
				Finish *string `json:"finish_reason"`
			}
			Timings *struct {
				N   int     `json:"predicted_n"`
				TPS float64 `json:"predicted_per_second"`
			}
			Usage *struct {
				N int `json:"completion_tokens"`
			}
			Error *struct{ Message string }
		}
		if json.Unmarshal([]byte(d), &v) != nil {
			continue
		}
		if v.Error != nil {
			return 0, 0, errors.New(clip(v.Error.Message, 200))
		}
		if v.Usage != nil {
			tokens = v.Usage.N
		}
		if v.Timings != nil {
			tokens, tps = v.Timings.N, v.Timings.TPS
		}
		for _, c := range v.Choices {
			if c.Delta.Content != "" {
				text(c.Delta.Content)
			}
			fin = fin || c.Finish != nil
		}
	}
	if fin { // some services end without the final marker
		return tokens, tps, nil
	}
	return 0, 0, errors.New("the connection broke mid-answer")
}

// findOmni notices an OmniRoute gateway running on this computer, so nothing has to be typed in.
// Its own dashboard decides which services and accounts it uses.
func (a *App) findOmni() {
	if a.platform == "android" {
		return
	}
	for {
		var found *Provider
		p := Provider{ID: "omniroute", Name: "OmniRoute", URL: omniURL}
		if ms, err := a.listModels(p); err == nil && len(ms) > 0 {
			p.Model = ms[0]
			for _, m := range ms {
				if m == "auto" || strings.HasPrefix(m, "auto/") {
					p.Model = m
					break
				}
			}
			found = &p
		}
		a.mu.Lock()
		a.omni = found
		a.mu.Unlock()
		time.Sleep(15 * time.Second)
	}
}

var omniURL = "http://localhost:20128/v1"
