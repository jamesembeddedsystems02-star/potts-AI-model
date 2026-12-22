package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ---- engine control ------------------------------------------------------------

func baseArgs(path string, ctx int) []string {
	return []string{"-m", path, "-c", fmt.Sprint(ctx), "-np", "1", "-t", fmt.Sprint(threads()), "--no-ui", "--jinja"}
}

func (a *App) UseModel(f string) error {
	f = filepath.Base(f)
	if _, err := os.Stat(a.modelPath(f)); err != nil {
		return errors.New("that model is not on this device")
	}
	if m, _ := inCatalog(f); m.Kind != "" {
		return errors.New("a voice model cannot answer questions")
	}
	for _, m := range a.Models() {
		if m.File == f && m.Pool {
			return errors.New("this model needs several devices: start it under Devices, Combine devices")
		}
	}
	a.StopSplit("")
	a.mu.Lock()
	a.cfg.Model, a.fails = f, 0
	a.mu.Unlock()
	a.save()
	return a.startEngine()
}

func (a *App) startEngine() error {
	a.mu.Lock()
	f := a.cfg.Model
	a.mu.Unlock()
	if f == "" {
		return nil
	}
	if _, err := os.Stat(a.modelPath(f)); err != nil {
		return nil
	}
	return a.llm.Start(a.eng, "llama-server", f, baseArgs(a.modelPath(f), a.context()), func() {
		a.mu.Lock()
		a.fails++
		again := a.fails <= 3
		a.mu.Unlock()
		if again {
			time.Sleep(2 * time.Second)
			if s, _ := a.llm.State(); s == "failed" {
				a.startEngine()
			}
		}
	})
}

// startRPC lends this device's memory and processor to one shared model.
func (a *App) startRPC() {
	a.mu.Lock()
	ok := a.cfg.Share
	a.mu.Unlock()
	if !ok {
		return
	}
	a.llm.Stop()
	if err := a.rpc.Start(a.eng, "ggml-rpc-server", "", []string{"-t", fmt.Sprint(threads())}, nil); err != nil {
		log.Print("rpc: ", err)
	}
}

func (a *App) stopRPC() {
	if s, _ := a.rpc.State(); s != "off" {
		a.rpc.Stop()
		a.startEngine()
	}
}

func (a *App) StartSplit(model string, ids []string) error {
	path := a.modelPath(model)
	layers, err := ggufLayers(path)
	if err != nil {
		return err
	}
	a.mu.Lock()
	isHost := a.host != nil
	a.mu.Unlock()
	if !isHost {
		return errors.New("combining devices is started on the device that hosts the pool")
	}
	want := map[string]bool{}
	for _, i := range ids {
		want[i] = true
	}
	var nodes []*Node
	var names []string
	a.sched.mu.Lock()
	for _, n := range a.sched.nodes {
		if n != a.self && want[n.info.ID] && n.info.Share {
			nodes = append(nodes, n)
			names = append(names, n.info.Name)
		}
	}
	a.sched.mu.Unlock()
	if len(nodes) == 0 {
		return errors.New("choose at least one other connected device")
	}
	a.StopSplit("")
	ctx, cancel := context.WithCancel(context.Background())
	sp := &Split{Model: filepath.Base(model), State: "starting", Note: "Preparing the devices", Devices: names, cancel: cancel}
	a.mu.Lock()
	a.split = sp
	a.mu.Unlock()
	a.sched.mu.Lock()
	a.sched.split = true
	a.sched.mu.Unlock()
	go func() {
		if err := a.runSplit(ctx, sp, path, layers, nodes); err != nil && ctx.Err() == nil {
			a.StopSplit("Combined mode ended: " + err.Error() + ". Devices are working separately again.")
		}
	}()
	return nil
}

func (a *App) runSplit(ctx context.Context, sp *Split, path string, layers int, nodes []*Node) error {
	defer func() {
		for _, n := range nodes {
			n.send(Msg{T: "rpc_stop"})
		}
	}()
	note := func(s string) { a.mu.Lock(); sp.Note = s; a.mu.Unlock() }
	a.llm.Stop()
	for _, n := range nodes {
		if err := n.send(Msg{T: "rpc_start"}); err != nil {
			return err
		}
	}
	limit := time.Now().Add(40 * time.Second)
	for {
		ready := 0
		a.sched.mu.Lock()
		for _, n := range nodes {
			if n.info.RPC == "ready" && n.ctx.Err() == nil {
				ready++
			}
		}
		a.sched.mu.Unlock()
		if ready == len(nodes) {
			break
		}
		if time.Now().After(limit) {
			return errors.New("a device did not get ready in time")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	gone := make(chan struct{}, len(nodes)+1)
	var addrs, shares []string
	sum := 0.0
	a.sched.mu.Lock()
	for _, n := range nodes {
		g := float64(n.info.Free) / (1 << 30)
		sum += g
		shares = append(shares, fmt.Sprintf("%.2f", math.Max(g, 0.1)))
	}
	a.sched.mu.Unlock()
	for _, n := range nodes {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer l.Close()
		addrs = append(addrs, l.Addr().String())
		go func() { // encrypted tunnel to the device's worker process
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					r, err := n.dial(ctx, "rpc")
					if err != nil {
						c.Close()
						return
					}
					defer context.AfterFunc(ctx, func() { c.Close(); r.Close() })()
					pipe(c, r)
				}()
			}
		}()
		go func() {
			select {
			case <-n.ctx.Done():
				gone <- struct{}{}
			case <-ctx.Done():
			}
		}()
	}
	_, mine := memInfo()
	ngl := int(math.Round(float64(layers) * sum / (sum + float64(mine)/(1<<30))))
	ngl = min(max(ngl, len(nodes)), layers)
	note(fmt.Sprintf("Sending %d of %d layers to the other devices", ngl, layers))
	args := append(baseArgs(path, a.context()), "--rpc", strings.Join(addrs, ","), "-ngl", fmt.Sprint(ngl), "-ts", strings.Join(shares, ","), "-fit", "off")
	exited := make(chan struct{}, 1)
	if err := a.llm.Start(a.eng, "llama-server", sp.Model, args, func() { exited <- struct{}{} }); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-gone:
			return errors.New("a device left")
		case <-exited:
			return errors.New("the model could not run across these devices")
		case <-time.After(400 * time.Millisecond):
			if s, _ := a.llm.State(); s == "ready" {
				a.mu.Lock()
				if sp.State != "ready" {
					sp.State, sp.Note = "ready", fmt.Sprintf("%d of %d layers run on other devices", ngl, layers)
				}
				a.mu.Unlock()
			}
		}
	}
}

func (a *App) StopSplit(note string) {
	a.mu.Lock()
	sp := a.split
	a.split = nil
	if sp != nil && note != "" {
		a.split = &Split{Model: sp.Model, State: "ended", Note: note}
	}
	a.mu.Unlock()
	if sp == nil || sp.State == "ended" {
		return
	}
	sp.cancel()
	a.llm.Stop()
	a.sched.mu.Lock()
	a.sched.split = false
	a.sched.mu.Unlock()
	a.startEngine()
}
