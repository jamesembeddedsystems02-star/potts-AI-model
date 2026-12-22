package main

import (
	"fmt"
	"log"
	"slices"
	"time"
)

// Automatic installs: when a task would go better with another model, Potts
// fetches it in the background while the current model keeps answering. It later
// removes models it fetched itself once they are unused, too slow, or storage
// runs out. Models the owner installed or chose are never removed.

const (
	keepUnused  = 14 * 24 * time.Hour
	autoMaxSize = 3_000_000_000 // larger models are only installed by hand
	diskSpare   = 2_000_000_000
	diskLow     = 1_000_000_000
)

type Manage struct {
	Install bool             `json:"install"`
	Remove  bool             `json:"remove"`
	Got     map[string]bool  `json:"got"`  // fetched by Potts, not by the owner
	Skip    map[string]bool  `json:"skip"` // refused by the owner, or too slow here
	Used    map[string]int64 `json:"used"` // unix time of the last job
}

func newManage() Manage {
	return Manage{Install: true, Remove: true, Got: map[string]bool{}, Skip: map[string]bool{}, Used: map[string]int64{}}
}

func (m *Manage) fill() {
	if m.Got == nil {
		m.Got = map[string]bool{}
	}
	if m.Skip == nil {
		m.Skip = map[string]bool{}
	}
	if m.Used == nil {
		m.Used = map[string]int64{}
	}
}

// taskModel names the catalog model that suits a task on this device.
func taskModel(task, platform string, ramGB int) string {
	phone := platform == "android"
	switch task {
	case "code":
		if !phone && ramGB >= 10 {
			return codeL
		}
		if ramGB >= 4 {
			return codeS
		}
	case "write":
		if !phone && ramGB >= 10 {
			return codeL // the 4B general model writes well too
		}
		if ramGB >= 6 {
			return "Qwen3.5-2B-Q4_0.gguf"
		}
	case "voice":
		if ramGB >= 6 {
			return "ZONOS3-Mini.Q4_0.gguf"
		}
	}
	return ""
}

// need is told which task the owner is doing. It returns a line for the page when it starts something.
func (a *App) need(task string) string {
	total, _ := memInfo()
	f := taskModel(task, a.platform, int((total+1<<29)>>30))
	if f == "" {
		return ""
	}
	have := false
	var m Model
	chat := false
	for _, x := range a.Models() {
		if x.File == f {
			m, have = x, x.Have
		}
		chat = chat || (x.Have && x.Kind == "")
	}
	a.mu.Lock()
	g := &a.cfg.Manage
	inPool := a.wk != nil && a.wk.Online() // the pool host's models do the work
	ok := g.Install && !have && chat && !g.Skip[f] && !a.metered && !inPool && a.dl == nil && m.Size <= autoMaxSize
	a.mu.Unlock()
	if !ok || diskFree(a.dir) < m.Size+diskSpare {
		return ""
	}
	if err := a.StartDownload(f); err != nil {
		return ""
	}
	a.mu.Lock()
	g.Got[f] = true
	g.Used[f] = time.Now().Unix()
	a.mu.Unlock()
	a.save()
	return fmt.Sprintf("Installing %s (%.1f GB) for this task. The current model answers until it is ready.", m.Label, float64(m.Size)/1e9)
}

// owner marks a model as the owner's choice: it is never removed automatically.
func (a *App) owner(f string) {
	a.mu.Lock()
	delete(a.cfg.Manage.Got, f)
	delete(a.cfg.Manage.Skip, f)
	a.mu.Unlock()
}

type spare struct {
	file string
	why  string
}

// removable decides what may go. It is a plain function so that its rules can be tested.
func removable(ms []Model, g Manage, inUse []string, speed map[string]float64, free int64, now time.Time) *spare {
	chats := 0
	for _, m := range ms {
		if m.Have && m.Kind == "" {
			chats++
		}
	}
	var oldest *Model
	for i, m := range ms {
		if !m.Have || !g.Got[m.File] || slices.Contains(inUse, m.File) || (m.Kind == "" && chats <= 1) {
			continue
		}
		if v, ok := speed[m.File]; ok && v < slowTPS/2 {
			return &spare{m.File, "it was too slow on this device"}
		}
		if now.Sub(time.Unix(g.Used[m.File], 0)) > keepUnused {
			return &spare{m.File, "it was not used for two weeks"}
		}
		if oldest == nil || g.Used[m.File] < g.Used[oldest.File] {
			oldest = &ms[i]
		}
	}
	if oldest != nil && free >= 0 && free < diskLow {
		return &spare{oldest.File, "storage is almost full"}
	}
	return nil
}

func (a *App) manageLoop() {
	last := 0
	for range time.Tick(30 * time.Second) {
		_, cur := a.llm.State()
		ts, voice := a.tts.State()
		a.sched.mu.Lock()
		done := a.self.done
		a.sched.mu.Unlock()
		a.mu.Lock()
		g := &a.cfg.Manage
		dirty := false
		if cur != "" && done != last {
			g.Used[cur], last, dirty = time.Now().Unix(), done, true
		}
		if ts != "off" && voice != "" {
			g.Used[voice], dirty = time.Now().Unix(), true
		}
		on := g.Remove && a.dl == nil && (a.split == nil || a.split.State == "ended")
		speed := map[string]float64{}
		for k, v := range a.cfg.Speed {
			speed[k] = v
		}
		copyG := Manage{Got: map[string]bool{}, Used: map[string]int64{}}
		for k, v := range g.Got {
			copyG.Got[k] = v
		}
		for k, v := range g.Used {
			copyG.Used[k] = v
		}
		a.mu.Unlock()
		if dirty {
			a.save()
		}
		if !on {
			continue
		}
		if x := removable(a.Models(), copyG, []string{cur, voice}, speed, diskFree(a.dir), time.Now()); x != nil {
			m, _ := inCatalog(x.file)
			slow := speed[x.file] > 0 && speed[x.file] < slowTPS/2
			if err := a.uninstall(x.file); err != nil {
				log.Print("auto uninstall: ", err)
				continue
			}
			a.mu.Lock()
			delete(g.Got, x.file)
			if slow {
				g.Skip[x.file] = true // do not fetch it again and again
			}
			a.mu.Unlock()
			a.save()
			a.note(fmt.Sprintf("Uninstalled %s because %s. You can install it again any time.", m.Label, x.why))
		}
	}
}
