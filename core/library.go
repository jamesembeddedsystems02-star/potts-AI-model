package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Library is everything the owner has added: skills, mini apps, websites and
// extra models. None of it is native code: skills are text, mini apps are web
// pages that run only in the sealed preview frame, websites open in the browser.
type Library struct {
	Skills []string `json:"skills"` // installed built-in skills
	Mine   []Skill  `json:"mine"`
	Apps   []Mini   `json:"apps"`
	Sites  []Site   `json:"sites"`
	Models []Model  `json:"models"`
}

type Skill struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
}

type Mini struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

type Site struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

const maxItems = 200

var idRe = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

func webURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || !strings.Contains(u.Host, ".") {
		return "", errors.New("enter a website address that starts with https://")
	}
	return u.String(), nil
}

type libReq struct {
	Kind, ID, Name, Text, URL string
	Repo, File                string
}

func (a *App) appPath(id string) string { return filepath.Join(a.dir, "apps", id+".html") }

func (a *App) libAdd(v libReq) error {
	a.mu.Lock()
	defer func() { a.mu.Unlock(); a.save() }()
	l := &a.cfg.Lib
	switch v.Kind {
	case "skill": // built in: the text lives in the page
		if !idRe.MatchString(v.ID) {
			return errors.New("unknown skill")
		}
		if !slices.Contains(l.Skills, v.ID) && len(l.Skills) < maxItems {
			l.Skills = append(l.Skills, v.ID)
		}
	case "mine":
		t := strings.TrimSpace(v.Text)
		if strings.TrimSpace(v.Name) == "" || t == "" {
			return errors.New("give the skill a name and instructions")
		}
		if len(t) > 6000 {
			return errors.New("keep the instructions under 6,000 characters, or small models lose track")
		}
		s := Skill{ID: v.ID, Name: clip(v.Name, 40), Text: t}
		for i := range l.Mine {
			if l.Mine[i].ID == v.ID && v.ID != "" {
				l.Mine[i] = s
				return nil
			}
		}
		if len(l.Mine) >= maxItems {
			return errors.New("too many skills; remove some first")
		}
		s.ID = "my-" + randHex(5)
		l.Mine = append(l.Mine, s)
	case "app":
		if len(v.Text) == 0 || len(v.Text) > 1<<20 {
			return errors.New("the app must be a web page of at most 1 MB")
		}
		if len(l.Apps) >= maxItems {
			return errors.New("too many apps; remove some first")
		}
		m := Mini{ID: "app-" + randHex(6), Name: clip(v.Name, 40), Size: len(v.Text)}
		if err := os.MkdirAll(filepath.Join(a.dir, "apps"), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(a.appPath(m.ID), []byte(v.Text), 0o600); err != nil {
			return errors.New("could not save the app; is storage full?")
		}
		l.Apps = append(l.Apps, m)
	case "site":
		u, err := webURL(v.URL)
		if err != nil {
			return err
		}
		if len(l.Sites) >= maxItems {
			return errors.New("too many websites; remove some first")
		}
		n := v.Name
		if strings.TrimSpace(n) == "" {
			p, _ := url.Parse(u)
			n = p.Host
		}
		l.Sites = append(l.Sites, Site{ID: "site-" + randHex(5), Name: clip(n, 40), URL: u})
	default:
		return errors.New("unknown kind")
	}
	return nil
}

func (a *App) libRemove(v libReq) error {
	a.mu.Lock()
	defer func() { a.mu.Unlock(); a.save() }()
	l := &a.cfg.Lib
	switch v.Kind {
	case "skill":
		l.Skills = slices.DeleteFunc(l.Skills, func(s string) bool { return s == v.ID })
	case "mine":
		l.Mine = slices.DeleteFunc(l.Mine, func(s Skill) bool { return s.ID == v.ID })
	case "site":
		l.Sites = slices.DeleteFunc(l.Sites, func(s Site) bool { return s.ID == v.ID })
	case "app":
		n := len(l.Apps)
		l.Apps = slices.DeleteFunc(l.Apps, func(s Mini) bool { return s.ID == v.ID })
		if len(l.Apps) < n && idRe.MatchString(v.ID) {
			os.Remove(a.appPath(v.ID))
		}
	default:
		return errors.New("unknown kind")
	}
	return nil
}

func (a *App) libApp(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.mu.Lock()
	ok := slices.ContainsFunc(a.cfg.Lib.Apps, func(m Mini) bool { return m.ID == id })
	a.mu.Unlock()
	if !ok || !idRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(a.appPath(id))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8") // the page decides where it runs
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

// ---- Hugging Face -----------------------------------------------------------------

var hfURL = "https://huggingface.co"

var repoRe = regexp.MustCompile(`^[A-Za-z0-9][\w.-]{0,95}/[A-Za-z0-9][\w.-]{0,95}$`)

type HFRepo struct {
	ID        string `json:"id"`
	Downloads int64  `json:"downloads"`
	License   string `json:"license"`
	Locked    bool   `json:"locked"` // needs an account on the site
	Base      string `json:"base"`   // the original model
	Online    string `json:"online"` // the same model at a free online host
}

type HFFile struct {
	File string `json:"file"`
	Size int64  `json:"size"`
	Fits bool   `json:"fits"`
	Pool bool   `json:"pool"` // fits when the pool's devices are combined
	Best bool   `json:"best"`
}

func hfGet(ctx context.Context, p string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, "GET", hfURL+p, nil)
	if err != nil {
		return err
	}
	r, err := webClient().Do(rq)
	if err != nil {
		return errors.New("Hugging Face cannot be reached; check the internet connection")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("Hugging Face answered %s", r.Status)
	}
	if json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(v) != nil {
		return errors.New("Hugging Face sent an answer Potts does not understand")
	}
	return nil
}

// hfRef reads a pasted link or name: huggingface.co/maker/model, with or without a file.
func hfRef(q string) (repo, file string) {
	q = strings.TrimSpace(q)
	if u, err := url.Parse(q); err == nil && u.Host != "" {
		if h := strings.TrimPrefix(u.Host, "www."); h != "huggingface.co" && h != "hf.co" {
			return "", ""
		}
		q = u.Path
	}
	q = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(q, "huggingface.co/"), "hf.co/"), "/")
	p := strings.Split(strings.Trim(q, "/"), "/")
	if len(p) < 2 || !repoRe.MatchString(p[0]+"/"+p[1]) {
		return "", ""
	}
	if len(p) > 4 && (p[2] == "blob" || p[2] == "resolve") && strings.HasSuffix(p[len(p)-1], ".gguf") {
		file = strings.Join(p[4:], "/")
	}
	return p[0] + "/" + p[1], file
}

type hfRaw struct {
	ID        string
	Downloads int64
	Private   bool
	Gated     any
	Tags      []string
	Pipeline  string `json:"pipeline_tag"`
}

func (m hfRaw) repo() (HFRepo, bool) {
	if !repoRe.MatchString(m.ID) || m.Private {
		return HFRepo{}, false
	}
	switch m.Pipeline {
	case "", "text-generation", "image-text-to-text", "any-to-any", "text2text-generation", "conversational":
	default: // speech, pictures and search models cannot chat
		return HFRepo{}, false
	}
	r := HFRepo{ID: m.ID, Downloads: m.Downloads, Locked: m.Gated != nil && m.Gated != false}
	for _, t := range m.Tags {
		if s, ok := strings.CutPrefix(t, "license:"); ok {
			r.License = clip(s, 40)
		}
		if s, ok := strings.CutPrefix(t, "base_model:quantized:"); ok && repoRe.MatchString(s) {
			r.Base = s
		}
	}
	return r, true
}

// hfSearch finds models that can be installed. A pasted link shows that model; if it
// is an original without installable files, its converted versions are shown instead.
func hfSearch(ctx context.Context, q, sort string) ([]HFRepo, error) {
	ref, _ := hfRef(q)
	base := ""
	if ref != "" {
		var m hfRaw
		if err := hfGet(ctx, "/api/models/"+ref, &m); err != nil {
			return nil, err
		}
		if slices.Contains(m.Tags, "gguf") {
			m.Pipeline = "" // the owner asked for this one
			if r, ok := m.repo(); ok {
				return []HFRepo{r}, nil
			}
		}
		base, q = ref, ref[strings.Index(ref, "/")+1:]
	}
	if sort != "likes" && sort != "createdAt" && sort != "trendingScore" {
		sort = "downloads"
	}
	var raw []hfRaw
	if err := hfGet(ctx, "/api/models?filter=gguf&sort="+sort+"&limit=40&full=true&search="+url.QueryEscape(clipEmpty(q, 80)), &raw); err != nil {
		return nil, err
	}
	out := []HFRepo{}
	for _, m := range raw {
		if r, ok := m.repo(); ok && (base == "" || strings.EqualFold(r.Base, base)) {
			out = append(out, r)
		}
	}
	return out, nil
}

func hfFiles(ctx context.Context, repo string, poolRAM uint64) ([]HFFile, error) {
	if !repoRe.MatchString(repo) {
		return nil, errors.New("unknown model page")
	}
	var raw []struct {
		Type, Path string
		Size       int64
		LFS        struct{ OID string }
	}
	if err := hfGet(ctx, "/api/models/"+repo+"/tree/main?recursive=true", &raw); err != nil {
		return nil, err
	}
	total, _ := memInfo()
	out := []HFFile{}
	best := -1
	for _, f := range raw {
		l := strings.ToLower(path.Base(f.Path))
		// helper files, split files and files without a checksum cannot be installed alone
		if f.Type != "file" || !strings.HasSuffix(l, ".gguf") || strings.HasPrefix(l, "mmproj") || strings.Contains(l, ".mmproj") || strings.Contains(l, "-of-0") || strings.HasPrefix(l, "mtp-") || len(f.LFS.OID) != 64 || !cleanPath(f.Path) {
			continue
		}
		x := HFFile{File: f.Path, Size: f.Size, Fits: f.Size*10 < int64(total)*7}
		x.Pool = !x.Fits && f.Size*10 < int64(poolRAM)*6
		out = append(out, x)
		if x.Fits && (strings.Contains(l, "q4_0") || (best < 0 && strings.Contains(l, "q4_k_m"))) {
			best = len(out) - 1
		}
	}
	if best >= 0 {
		out[best].Best = true
	}
	slices.SortStableFunc(out, func(a, b HFFile) int { return int(min(max(a.Size-b.Size, -1), 1)) })
	return out, nil
}

func cleanPath(p string) bool {
	return p != "" && len(p) < 200 && path.Clean(p) == p && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, ".") && !strings.ContainsAny(p, "\\?#%:")
}

// poolRAM is the memory of all sharing devices, when this device hosts a pool of several.
func (a *App) poolRAM() uint64 {
	a.mu.Lock()
	host := a.host != nil
	a.mu.Unlock()
	if !host {
		return 0
	}
	a.sched.mu.Lock()
	defer a.sched.mu.Unlock()
	var sum uint64
	for _, n := range a.sched.nodes {
		if n == a.self || n.info.Share {
			sum += n.info.RAM
		}
	}
	return sum
}

// addHF remembers a model file from Hugging Face and starts its download.
func (a *App) addHF(ctx context.Context, v libReq) error {
	fs, err := hfFiles(ctx, v.Repo, a.poolRAM())
	if err != nil {
		return err
	}
	i := slices.IndexFunc(fs, func(f HFFile) bool { return f.File == v.File })
	if i < 0 {
		return errors.New("that file is no longer there")
	}
	if !fs[i].Fits && !fs[i].Pool {
		return errors.New("that model needs more memory than this device has")
	}
	f := path.Base(v.File)
	if free := diskFree(a.dir); free >= 0 && free < fs[i].Size+500_000_000 {
		return errors.New("there is not enough free storage for this model")
	}
	for _, m := range a.Models() {
		if m.File == f && m.Have {
			return errors.New("a model with this name is already installed")
		}
	}
	if _, ok := inCatalog(f); !ok {
		a.mu.Lock()
		l := &a.cfg.Lib
		l.Models = slices.DeleteFunc(l.Models, func(m Model) bool { return m.File == f })
		l.Models = append(l.Models, Model{File: f, Path: v.File, Label: "Added by you", Repo: v.Repo, Size: fs[i].Size, RAM: int(fs[i].Size>>30)*2 + 2, Extra: true, Pool: fs[i].Pool})
		a.mu.Unlock()
		a.save()
	}
	return a.StartDownload(f)
}

func inCatalog(f string) (Model, bool) {
	for _, m := range catalog {
		if m.File == f || (m.MM != "" && m.MM == f) {
			return m, true
		}
	}
	return Model{}, false
}

// uninstall deletes a model with its helper files and any half-finished download.
func (a *App) uninstall(f string) error {
	f = filepath.Base(f)
	if !strings.HasSuffix(f, ".gguf") {
		return errors.New("unknown model")
	}
	files := []string{f}
	m, ok := inCatalog(f)
	if ok && m.MM != "" {
		files = []string{m.File, m.MM}
	}
	a.mu.Lock()
	cur := a.cfg.Model == f
	if cur {
		a.cfg.Model = ""
	}
	a.cfg.Lib.Models = slices.DeleteFunc(a.cfg.Lib.Models, func(m Model) bool { return m.File == f })
	delete(a.cfg.Speed, f)
	delete(a.cfg.Manage.Got, f)
	if a.dl != nil && a.dl.File == f && a.dlCancel != nil {
		a.dlCancel()
	}
	a.mu.Unlock()
	if ok && m.Kind == "voice" {
		a.tts.Stop()
	}
	if cur {
		a.StopSplit("")
		a.llm.Stop()
	}
	a.save()
	var err error
	for _, x := range files {
		if e := os.Remove(a.modelPath(x)); e != nil && !os.IsNotExist(e) {
			err = errors.New("the file is still in use; try again in a moment")
		}
		os.Remove(a.modelPath(x) + ".sha256")
		os.Remove(a.modelPath(x) + ".part")
	}
	if cur && a.autoOn() {
		a.autoPick()
	}
	return err
}

// ---- voice ------------------------------------------------------------------------

func (a *App) voiceModel() (Model, bool) {
	for _, m := range a.Models() {
		if m.Kind == "voice" && m.Have {
			return m, true
		}
	}
	return Model{}, false
}

// speak turns a short text into a WAV file with the installed voice model.
func (a *App) speak(ctx context.Context, text, lang string) ([]byte, error) {
	m, ok := a.voiceModel()
	if !ok {
		return nil, errNoVoice
	}
	a.ttsOne.Lock() // one sentence at a time
	defer a.ttsOne.Unlock()
	a.mu.Lock()
	a.ttsUsed = time.Now()
	a.mu.Unlock()
	if s, _ := a.tts.State(); s != "ready" && s != "starting" {
		args := []string{"-m", a.modelPath(m.File), "-mm", a.modelPath(m.MM), "-np", "1", "-t", fmt.Sprint(threads()), "--no-ui"}
		if err := a.tts.Start(a.eng, "llama-server", m.File, args, nil); err != nil {
			return nil, err
		}
	}
	for i := 0; ; i++ {
		s, _ := a.tts.State()
		if s == "ready" {
			break
		}
		if s != "starting" || i > 300 {
			return nil, errors.New("the voice model could not start on this device")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	a.tts.mu.Lock()
	base, key := fmt.Sprintf("http://127.0.0.1:%d", a.tts.port), a.tts.key
	a.tts.mu.Unlock()
	do := func(method, p string, body []byte) (*http.Response, error) {
		rq, _ := http.NewRequestWithContext(ctx, method, base+p, bytes.NewReader(body))
		rq.Header.Set("Authorization", "Bearer "+key)
		rq.Header.Set("Content-Type", "application/json")
		return http.DefaultClient.Do(rq)
	}
	q := map[string]any{"model": "tts", "input": text, "response_format": "wav"}
	if lang != "" {
		q["lang"] = lang
		if r, err := do("GET", "/props", nil); err == nil { // a voice that belongs to the language, if there is one
			var p struct{ Voices []any }
			json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&p)
			r.Body.Close()
			if v := voiceFor(p.Voices, lang); v != "" {
				q["voice"] = v
			}
		}
	}
	b, _ := json.Marshal(q)
	r, err := do("POST", "/v1/audio/speech", b)
	if err != nil {
		return nil, errors.New("the voice model stopped")
	}
	defer r.Body.Close()
	out, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil || r.StatusCode != 200 || !bytes.HasPrefix(out, []byte("RIFF")) {
		return nil, errors.New("the voice model could not read this text")
	}
	a.mu.Lock()
	a.ttsUsed = time.Now()
	a.mu.Unlock()
	return out, nil
}

var errNoVoice = errors.New("no voice model is installed")

func voiceFor(vs []any, lang string) string {
	for _, v := range vs {
		n, _ := v.(string)
		if m, ok := v.(map[string]any); ok {
			for _, k := range []string{"id", "name"} {
				if s, ok := m[k].(string); ok && n == "" {
					n = s
				}
			}
		}
		l := strings.ToLower(n)
		if strings.Contains(l, "_"+lang+"-") || strings.Contains(l, "_"+lang+"_") {
			return n
		}
	}
	return ""
}

// voiceIdle frees the voice model's memory a while after the last sentence.
func (a *App) voiceIdle() {
	for range time.Tick(20 * time.Second) {
		a.mu.Lock()
		old := time.Since(a.ttsUsed) > 2*time.Minute
		a.mu.Unlock()
		if s, _ := a.tts.State(); old && s != "off" {
			a.tts.Stop()
		}
	}
}

func (a *App) speakHTTP(w http.ResponseWriter, r *http.Request, forward bool) {
	var v struct{ Text, Lang string }
	if !decode(w, r, &v) {
		return
	}
	v.Text = clipEmpty(v.Text, 600)
	if v.Text == "" || !regexp.MustCompile(`^[a-z]{0,3}$`).MatchString(v.Lang) {
		http.Error(w, "nothing to read", 400)
		return
	}
	b, err := a.speak(r.Context(), v.Text, v.Lang)
	if wk := a.worker(); errors.Is(err, errNoVoice) && forward && wk != nil && wk.Online() {
		j, _ := json.Marshal(v)
		q, _ := http.NewRequestWithContext(r.Context(), "POST", "http://pool/speak", bytes.NewReader(j))
		if s, e := wk.httpClient().Do(q); e == nil {
			b, _ = io.ReadAll(io.LimitReader(s.Body, 64<<20))
			s.Body.Close()
			if s.StatusCode == 200 && bytes.HasPrefix(b, []byte("RIFF")) {
				err = nil
			}
		}
	}
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	w.Write(b)
}
