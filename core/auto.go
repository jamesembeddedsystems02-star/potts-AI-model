package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Auto mode keeps answers quick: it measures how fast the model really is on
// this device, watches free memory, and steps down to a lighter setup if needed.

const slowTPS = 7.0 // below this, reading along feels slow

func (a *App) autoOn() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg.Auto }

func (a *App) setAuto(on bool) {
	a.mu.Lock()
	a.cfg.Auto, a.autoNote, a.ctxSize = on, "", 0
	a.mu.Unlock()
	a.save()
}

func (a *App) context() int {
	total, _ := memInfo()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctxSize == 0 && a.cfg.Ctx > 0 {
		a.ctxSize = a.cfg.Ctx
	}
	if a.ctxSize == 0 {
		switch {
		case total < 5<<30:
			a.ctxSize = 2048
		case total < 7<<30:
			a.ctxSize = 4096
		default:
			a.ctxSize = 8192 // room for whole programs
		}
	}
	return a.ctxSize
}

func (a *App) note(s string) { a.mu.Lock(); a.autoNote = s; a.mu.Unlock(); log.Print("auto: ", s) }

// best returns the largest installed model that fits this device and is not known to be slow.
func (a *App) best() string {
	total, _ := memInfo()
	a.mu.Lock()
	speed := map[string]float64{}
	for k, v := range a.cfg.Speed {
		speed[k] = v
	}
	code := a.codeMode
	a.mu.Unlock()
	pick, size, least := "", int64(0), ""
	rank := 0.0
	var leastSize int64
	for _, m := range a.Models() {
		if !m.Have || m.Kind != "" || m.Pool {
			continue
		}
		if least == "" || m.Size < leastSize {
			least, leastSize = m.File, m.Size
		}
		v, known := speed[m.File]
		if m.Size*2 > int64(total) || (known && v < slowTPS) {
			continue
		}
		if code {
			if k := codeRank(m.File, m.Size>>20); k > rank {
				pick, rank = m.File, k
			}
			continue
		}
		if m.Size <= size || onlyCoder(m.File) {
			continue
		}
		pick, size = m.File, m.Size
	}
	if pick == "" {
		return least
	}
	return pick
}

func (a *App) autoPick() {
	f := a.best()
	if f == "" {
		return
	}
	a.mu.Lock()
	same := a.cfg.Model == f
	a.mu.Unlock()
	if s, m := a.llm.State(); same && m == f && (s == "ready" || s == "starting") {
		return
	}
	a.UseModel(f)
}

func (a *App) modelAdded(f string) {
	if m, _ := inCatalog(f); m.Kind != "" {
		return
	}
	for _, m := range a.Models() {
		if m.File == f && m.Pool {
			a.note("Installed. It is too large for this device alone: start it under Devices, Combine devices.")
			return
		}
	}
	a.mu.Lock()
	first := a.cfg.Model == ""
	a.mu.Unlock()
	for i := 0; i < 600 && !a.idle(); i++ { // let the current answer finish first
		time.Sleep(200 * time.Millisecond)
	}
	if a.autoOn() {
		a.autoPick()
	} else if first {
		a.UseModel(f)
	}
}

func (a *App) autoLoop() {
	low := 0
	for range time.Tick(2 * time.Second) {
		state, model := a.llm.State()
		a.mu.Lock()
		busy := a.split != nil && a.split.State != "ended"
		_, known := a.cfg.Speed[model]
		on := a.cfg.Auto
		a.mu.Unlock()
		if busy || state != "ready" {
			low = 0
			continue
		}
		if !known {
			if s := a.measure(); s > 0 {
				a.mu.Lock()
				a.cfg.Speed[model] = s
				a.mu.Unlock()
				a.save()
				if on && s < slowTPS {
					if f := a.best(); f != model {
						a.note(fmt.Sprintf("%s ran at only %.1f words a second here, so Potts switched to a lighter model.", trimModel(model), s*0.75))
						a.UseModel(f)
					} else if model != catalog[0].File {
						a.note("This model is slow on this device. Download the Light model for quicker answers.")
					}
				}
			}
			continue
		}
		if !on {
			continue
		}
		total, free := memInfo()
		if free < max(300<<20, total/20) {
			low++
		} else {
			low = 0
		}
		if low < 4 || !a.idle() {
			continue
		}
		low = 0
		if a.context() > 2048 {
			a.mu.Lock()
			a.ctxSize /= 2
			a.mu.Unlock()
			a.note("Memory is low, so Potts shortened how much of a chat it keeps in mind.")
			a.startEngine()
		} else if f := a.lighter(model); f != "" {
			a.note("Memory is low, so Potts switched to a lighter model.")
			a.UseModel(f)
		}
	}
}

func trimModel(f string) string {
	return strings.TrimSuffix(strings.TrimSuffix(f, ".gguf"), "-Q4_0")
}

func (a *App) lighter(than string) string {
	var cur int64
	ms := a.Models()
	for _, m := range ms {
		if m.File == than {
			cur = m.Size
		}
	}
	out, size := "", int64(0)
	for _, m := range ms {
		if m.Have && m.Kind == "" && m.Size < cur && m.Size > size {
			out, size = m.File, m.Size
		}
	}
	return out
}

func (a *App) idle() bool { a.sched.mu.Lock(); defer a.sched.mu.Unlock(); return a.self.busy == 0 }

// measure runs one short private job on this device.
func (a *App) measure() float64 {
	a.sched.mu.Lock()
	if a.self.busy > 0 || a.self.info.Engine != "ready" {
		a.sched.mu.Unlock()
		return 0
	}
	a.self.busy++
	a.sched.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	t := time.Now()
	n := 0
	_, tps, err := a.self.run(ctx, ChatReq{Messages: []ChatMsg{{"user", "Count from one to thirty in words."}}, MaxTokens: 40}, func(string) { n++ })
	a.sched.release(a.self, 0, nil)
	a.sched.mu.Lock()
	a.self.done--
	a.sched.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil && n > 0 { // too slow to finish
			return float64(n) / time.Since(t).Seconds()
		}
		return 0
	}
	return tps
}

// bigCores counts the fast cores of a phone processor: slow cores hold the others back.
func bigCores() int {
	fs, _ := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*/cpufreq/cpuinfo_max_freq")
	var v []int
	top := 0
	for _, f := range fs {
		b, _ := os.ReadFile(f)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		v = append(v, n)
		top = max(top, n)
	}
	c, all := 0, true
	for _, n := range v {
		if n*100 >= top*75 {
			c++
		} else {
			all = false
		}
	}
	if all || c == 0 {
		return 0 // not a mixed-core processor
	}
	return max(c, 2)
}

// importModel copies a model file the person picked, so a device never needs the internet.
func (a *App) importModel(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.ReplaceAll(r.URL.Query().Get("name"), `\`, "/"))
	if !strings.HasSuffix(name, ".gguf") || strings.HasPrefix(name, ".") {
		http.Error(w, "Choose a model file that ends in .gguf", 400)
		return
	}
	tmp := a.modelPath(name) + ".import"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		_, err = io.Copy(f, r.Body)
		f.Close()
	}
	if err != nil {
		os.Remove(tmp)
		http.Error(w, "Could not save the file. Is storage full?", 500)
		return
	}
	if _, err := ggufLayers(tmp); err != nil {
		os.Remove(tmp)
		http.Error(w, "That file is not a chat model Potts can read.", 400)
		return
	}
	if s, m := a.llm.State(); m == name && s != "off" {
		a.llm.Stop() // Windows cannot replace a file in use
	}
	if err := os.Rename(tmp, a.modelPath(name)); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	a.modelAdded(name)
	w.Write([]byte("{}"))
}

// guestSetup makes a fresh install usable without any choices: it fetches the
// light model by itself, except on mobile data, and tries again after an outage.
func (a *App) guestSetup() {
	for ; ; time.Sleep(5 * time.Second) {
		have := false
		for _, m := range a.Models() {
			have = have || (m.Have && m.Kind == "")
		}
		a.mu.Lock()
		wait := a.paused || a.metered || (a.platform == "android" && !a.reported) || (a.dl != nil && a.dl.Error == "")
		a.mu.Unlock()
		if have {
			return
		}
		if wait {
			continue
		}
		if err := a.StartDownload(catalog[0].File); err != nil {
			log.Print(err)
		}
		time.Sleep(10 * time.Second)
	}
}
