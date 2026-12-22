package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// Node is one device the scheduler can give work to.
type Node struct {
	id   string
	info Info
	busy int
	done int
	tps  float64
	wmu  sync.Mutex
	ctx  context.Context
	send func(Msg) error
	dial func(context.Context, string) (net.Conn, error)
	hc   *http.Client
	bad  time.Time // skip until then, after a failure
}

func (n *Node) initHTTP() {
	n.hc = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1, IdleConnTimeout: 20 * time.Second, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return n.dial(ctx, "llm") }}}
}

type Sched struct {
	mu    sync.Mutex
	nodes []*Node
	wake  chan struct{}
	split bool // while one model spans devices, only the host node takes work
	queue int
}

func newSched() *Sched { return &Sched{wake: make(chan struct{})} }

func (s *Sched) signal() { close(s.wake); s.wake = make(chan struct{}) } // call with mu held

func (s *Sched) update(n *Node, i Info, first bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n.info.Model != i.Model || n.tps == 0 {
		n.tps = i.TPS // the device's own speed test, until real jobs refine it
	}
	n.info = i
	if first {
		keep := s.nodes[:0:0]
		for _, o := range s.nodes { // a reconnecting device replaces its old entry
			if o.id != n.id {
				keep = append(keep, o)
			}
		}
		s.nodes = append(keep, n)
	}
	s.signal()
}

func (s *Sched) remove(n *Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, o := range s.nodes {
		if o == n {
			s.nodes = append(s.nodes[:i:i], s.nodes[i+1:]...)
			break
		}
	}
	s.signal()
}

// Heat limits: a hot phone first stops working for others, then for its owner too.
const (
	heatShare = 3
	heatStop  = 4
	maxQueue  = 100
)

func (n *Node) usable() bool {
	i := n.info
	if n.send == nil { // this device itself: its owner may always use it
		return i.Engine == "ready" && time.Now().After(n.bad) && i.Heat < heatStop
	}
	return i.Share && i.Heat < heatShare && i.Engine == "ready" && n.ctx.Err() == nil && time.Now().After(n.bad) && (i.Charging || i.Battery < 0 || i.Battery >= 25)
}

// acquire waits for a free device: normally the fastest one, or with smart the one with the largest model.
func (s *Sched) acquire(ctx context.Context, smart, code bool) (*Node, error) {
	deadline := time.Now().Add(20 * time.Second)
	s.mu.Lock()
	if s.queue >= maxQueue {
		s.mu.Unlock()
		return nil, errors.New("the pool has too many jobs waiting; try again in a moment")
	}
	s.queue++
	defer func() { s.queue--; s.mu.Unlock() }()
	for {
		var best *Node
		coming, hot := false, false
		for _, n := range s.nodes {
			if s.split && !n.info.Host {
				continue
			}
			hot = hot || (n.info.Engine == "ready" && n.info.Heat >= heatShare)
			if n.info.Engine == "starting" || (n.usable() && n.busy > 0) {
				coming = true
			}
			if !n.usable() || n.busy > 0 {
				continue
			}
			better := best == nil || n.tps > best.tps
			if best != nil && smart && n.info.ModelMB != best.info.ModelMB {
				better = n.info.ModelMB > best.info.ModelMB
			}
			if best != nil && code {
				if x, y := codeRank(n.info.Model, n.info.ModelMB), codeRank(best.info.Model, best.info.ModelMB); x != y {
					better = x > y
				}
			}
			if better {
				best = n
			}
		}
		if best != nil {
			best.busy++
			return best, nil
		}
		if !coming && hot {
			return nil, errors.New("this device is too hot, so Potts is pausing to let it cool down")
		}
		if !coming && time.Now().After(deadline) {
			return nil, errors.New("no device in the pool is ready; choose a model on at least one device")
		}
		w := s.wake
		s.mu.Unlock()
		select {
		case <-w:
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
		s.mu.Lock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

func (s *Sched) release(n *Node, tps float64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n.busy--
	if err != nil {
		n.bad = time.Now().Add(5 * time.Second)
	} else {
		n.done++
		if tps > 0 {
			if n.tps == 0 {
				n.tps = tps
			}
			n.tps = 0.6*n.tps + 0.4*tps
		}
	}
	s.signal()
}

type ChatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatReq struct {
	Messages  []ChatMsg `json:"messages"`
	MaxTokens int       `json:"max_tokens"`
	Smart     bool      `json:"smart"`
	Online    bool      `json:"online"`
	Code      bool      `json:"code"`
	Local     bool      `json:"local"` // stay offline, whatever the automatic setting says
}

type Event struct {
	Node   string  `json:"node,omitempty"`
	Model  string  `json:"model,omitempty"`
	Text   string  `json:"text,omitempty"`
	Online bool    `json:"online,omitempty"`
	Reset  string  `json:"reset,omitempty"` // a device failed; its partial answer is void
	Note   string  `json:"note,omitempty"`
	Done   bool    `json:"done,omitempty"`
	Tokens int     `json:"tokens,omitempty"`
	TPS    float64 `json:"tps,omitempty"`
	Error  string  `json:"error,omitempty"`
}

type badRequest struct{ error }

// dispatch runs one job on the pool and moves it if the device drops out.
func (s *Sched) dispatch(ctx context.Context, rq ChatReq, emit func(Event)) error {
	if rq.MaxTokens <= 0 || rq.MaxTokens > 4096 {
		rq.MaxTokens = 1024
	}
	var last error
	for try := 0; try < 4; try++ {
		n, err := s.acquire(ctx, rq.Smart, rq.Code)
		if err != nil {
			if last != nil && ctx.Err() == nil {
				err = last
			}
			return err
		}
		s.mu.Lock()
		name, model := n.info.Name, n.info.Model
		s.mu.Unlock()
		emit(Event{Node: name, Model: model})
		started := false
		tok, tps, err := n.run(ctx, rq, func(t string) { started = true; emit(Event{Text: t}) })
		if ctx.Err() != nil {
			s.release(n, 0, nil)
			return ctx.Err()
		}
		var br badRequest
		if errors.As(err, &br) {
			s.release(n, 0, nil)
			return br.error
		}
		s.release(n, tps, err)
		if err == nil {
			emit(Event{Done: true, Tokens: tok, TPS: tps, Node: name, Model: model})
			return nil
		}
		last = fmt.Errorf("%s stopped: %w", name, err)
		if started {
			emit(Event{Reset: name})
		}
	}
	return last
}

func (n *Node) run(ctx context.Context, rq ChatReq, text func(string)) (int, float64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(n.ctx, cancel)()
	rq = fit(rq, n.info.Ctx)
	body := map[string]any{"messages": rq.Messages, "max_tokens": rq.MaxTokens, "stream": true, "chat_template_kwargs": map[string]any{"enable_thinking": false}}
	if rq.Code { // careful rather than creative
		body["temperature"], body["top_p"], body["repeat_penalty"] = 0.2, 0.9, 1.0
	}
	return complete(ctx, n.hc, "http://node/v1/chat/completions", n.info.Key, body, text)
}
