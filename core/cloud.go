package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Large models that no phone can hold run at OpenRouter after the owner signs in
// there (Google accounts work). Potts gets a key through PKCE and never sees a
// password. This sign-in is limited to models that cost nothing.

var orURL = "https://openrouter.ai"

const loginID = "openrouter-login"

type login struct {
	state, verifier string
	until           time.Time
}

type CloudModel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Context int    `json:"context"`
	About   string `json:"about"`
	HF      string `json:"hf"` // its name on Hugging Face
	created int64
}

func isFree(id string) bool { return strings.HasSuffix(id, ":free") }

func cloudModels(ctx context.Context) ([]CloudModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	rq, _ := http.NewRequestWithContext(ctx, "GET", orURL+"/api/v1/models", nil)
	r, err := webClient().Do(rq)
	if err != nil {
		return nil, errors.New("the list needs an internet connection")
	}
	defer r.Body.Close()
	var v struct {
		Data []struct {
			ID, Name, Description string
			Created               int64
			HF                    string                              `json:"hugging_face_id"`
			Context               int                                 `json:"context_length"`
			Pricing               struct{ Prompt, Completion string } `json:"pricing"`
			Architecture          struct {
				Out []string `json:"output_modalities"`
			}
		}
	}
	if r.StatusCode != 200 || json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&v) != nil {
		return nil, errors.New("the list of large models is not available right now")
	}
	out := []CloudModel{}
	for _, m := range v.Data {
		zero := strings.Trim(m.Pricing.Prompt+m.Pricing.Completion, "0.") == "" && m.Pricing.Prompt != ""
		if !isFree(m.ID) || !zero || strings.HasPrefix(m.ID, "~") || (len(m.Architecture.Out) > 0 && !slices.Contains(m.Architecture.Out, "text")) {
			continue
		}
		about, _, _ := strings.Cut(m.Description, ". ")
		out = append(out, CloudModel{ID: m.ID, Name: strings.TrimSuffix(clip(m.Name, 70), " (free)"), Context: m.Context, About: clipEmpty(about, 140), HF: m.HF, created: m.Created})
	}
	slices.SortStableFunc(out, func(a, b CloudModel) int { return int(min(max(b.created-a.created, -1), 1)) })
	return out[:min(len(out), 60)], nil
}

// startLogin returns the page to open in the owner's own browser.
func (a *App) startLogin() string {
	l := &login{state: randHex(16), verifier: randHex(32), until: time.Now().Add(10 * time.Minute)}
	a.mu.Lock()
	a.login = l
	a.mu.Unlock()
	sum := sha256.Sum256([]byte(l.verifier))
	_, port, _ := strings.Cut(a.uiHost, ":")
	q := url.Values{"callback_url": {"http://localhost:" + port + "/login/callback"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "state": {l.state}, "key_label": {"Potts"}}
	return orURL + "/auth?" + q.Encode()
}

// loginDone receives the browser after sign-in. It is reachable without the page
// token, so it accepts only the single request that carries the secret state.
func (a *App) loginDone(w http.ResponseWriter, r *http.Request) {
	say := func(code int, t string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(code)
		io.WriteString(w, `<!DOCTYPE html><meta name="viewport" content="width=device-width"><title>Potts</title><body style="font:18px system-ui;padding:32px">`+t)
	}
	a.mu.Lock()
	l := a.login
	ok := l != nil && time.Now().Before(l.until) && same(r.URL.Query().Get("state"), l.state)
	if ok {
		a.login = nil // one use
	}
	a.mu.Unlock()
	code := r.URL.Query().Get("code")
	if !ok || code == "" || len(code) > 500 {
		say(400, "This sign-in is no longer valid. Go back to Potts and start again.")
		return
	}
	b, _ := json.Marshal(map[string]string{"code": code, "code_verifier": l.verifier, "code_challenge_method": "S256"})
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	q, _ := http.NewRequestWithContext(ctx, "POST", orURL+"/api/v1/auth/keys", bytes.NewReader(b))
	q.Header.Set("Content-Type", "application/json")
	var v struct{ Key string }
	if s, err := webClient().Do(q); err == nil {
		json.NewDecoder(io.LimitReader(s.Body, 64<<10)).Decode(&v)
		s.Body.Close()
	}
	if v.Key == "" {
		say(502, "Sign-in did not finish. Go back to Potts and try again.")
		return
	}
	model := ""
	if ms, err := cloudModels(ctx); err == nil && len(ms) > 0 {
		model = ms[0].ID
	}
	a.mu.Lock()
	for _, p := range a.cfg.Providers {
		if p.ID == loginID && p.Model != "" {
			model = p.Model
		}
	}
	a.cfg.Providers = slices.DeleteFunc(a.cfg.Providers, func(p Provider) bool { return p.ID == loginID })
	a.cfg.Providers = append([]Provider{{ID: loginID, Name: "OpenRouter", URL: orURL + "/api/v1", Model: model, Key: v.Key}}, a.cfg.Providers...)
	a.mu.Unlock()
	a.save()
	say(200, "<b>You are signed in.</b><p>Go back to Potts. The large models are ready in the Library.")
}

func (a *App) useCloud(id string) error {
	if !isFree(id) || len(id) > 120 {
		return errors.New("only free models can be used with this sign-in")
	}
	a.mu.Lock()
	defer func() { a.mu.Unlock(); a.save() }()
	for i := range a.cfg.Providers {
		if a.cfg.Providers[i].ID == loginID {
			a.cfg.Providers[i].Model, a.cfg.Providers[i].Error = id, ""
			return nil
		}
	}
	return errors.New("sign in first")
}

var cloudCache struct {
	sync.Mutex
	at   time.Time
	list []CloudModel
}

// freeTwins marks search results that also run online for free. Without the list nothing is marked.
func freeTwins(ctx context.Context, rs []HFRepo) {
	cloudCache.Lock()
	defer cloudCache.Unlock()
	if time.Since(cloudCache.at) > 10*time.Minute {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		l, err := cloudModels(ctx)
		if err != nil {
			return
		}
		cloudCache.list, cloudCache.at = l, time.Now()
	}
	for i := range rs {
		for _, m := range cloudCache.list {
			if m.HF != "" && (strings.EqualFold(m.HF, rs[i].Base) || strings.EqualFold(m.HF, rs[i].ID)) {
				rs[i].Online = m.ID
				break
			}
		}
	}
}
