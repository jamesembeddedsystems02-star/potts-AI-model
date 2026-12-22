package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Proc supervises one engine program (llama-server or the rpc worker).
type Proc struct {
	mu    sync.Mutex
	state string // off, starting, ready, failed
	port  int
	model string
	last  string // last log lines, for error messages
	kill  context.CancelFunc
	done  chan struct{}
	key   string
	op    sync.Mutex // one start or stop at a time
}

func (p *Proc) State() (string, string) { p.mu.Lock(); defer p.mu.Unlock(); return p.state, p.model }

func (p *Proc) Stop() { p.op.Lock(); defer p.op.Unlock(); p.stop() }

func (p *Proc) stop() {
	p.mu.Lock()
	k, d := p.kill, p.done
	p.mu.Unlock()
	if k != nil {
		k()
		<-d
	}
	p.mu.Lock()
	p.state, p.model = "off", ""
	p.mu.Unlock()
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func enginePath(dir, prog string) string {
	v := "base"
	if cpuFast() {
		v = "fast"
	}
	for _, v := range []string{v, "base", "fast"} {
		for _, f := range []string{prog + "-" + v, prog + "-" + v + ".exe", "lib" + strings.ReplaceAll(prog, "-", "_") + "_" + v + ".so"} {
			p := filepath.Join(dir, f)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

var threadsFlag int // set with -threads; 0 means automatic

func threads() int {
	if threadsFlag > 0 {
		return threadsFlag
	}
	n := runtime.NumCPU()
	if b := bigCores(); b > 0 {
		return b
	}
	switch {
	case n >= 12:
		return n / 2 // physical cores on most PCs
	case n >= 6:
		return n - 2
	case n > 2:
		return n - 1
	}
	return n
}

// Start launches prog and waits in the background until it answers.
func (p *Proc) Start(dir, prog, model string, args []string, onExit func()) error {
	p.op.Lock()
	defer p.op.Unlock()
	p.stop()
	exe := enginePath(dir, prog)
	if exe == "" {
		return errors.New("AI engine file is missing for this processor")
	}
	port := freePort()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, exe, append(args, "--port", fmt.Sprint(port), "--host", "127.0.0.1")...)
	key := randHex(16)
	cmd.Env = append(os.Environ(), "LLAMA_API_KEY="+key, "LLAMA_CACHE="+os.TempDir())
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	done := make(chan struct{})
	p.mu.Lock()
	p.state, p.model, p.port, p.kill, p.done, p.last, p.key = "starting", model, port, cancel, done, "", key
	p.mu.Unlock()
	go func() {
		s := bufio.NewScanner(pr)
		s.Buffer(make([]byte, 64<<10), 1<<20)
		for s.Scan() {
			l := s.Text()
			low := strings.ToLower(l)
			if strings.Contains(low, "error") || strings.Contains(low, "fail") || strings.Contains(low, "unable") {
				p.mu.Lock()
				p.last = l
				p.mu.Unlock()
				log.Print(prog, ": ", l)
			}
		}
		io.Copy(io.Discard, pr)
	}()
	res := make(chan error, 1)
	go func() {
		err := runChild(cmd, func(e error) { res <- e })
		pw.Close()
		stopped := ctx.Err() != nil
		cancel()
		p.mu.Lock()
		if !stopped {
			p.state = "failed"
			log.Printf("%s ended: %v (%s)", prog, err, p.last)
		}
		p.kill = nil
		p.mu.Unlock()
		close(done)
		if !stopped && onExit != nil {
			onExit()
		}
	}()
	if err := <-res; err != nil {
		return err
	}
	go func() {
		c := http.Client{Timeout: 2 * time.Second}
		for ctx.Err() == nil {
			ok := false
			if prog == "llama-server" {
				if r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port)); err == nil {
					r.Body.Close()
					ok = r.StatusCode == 200
				}
			} else if n, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
				n.Close()
				ok = true
			}
			if ok {
				p.mu.Lock()
				if p.state == "starting" {
					p.state = "ready"
				}
				p.mu.Unlock()
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
	}()
	return nil
}

// ggufLayers reads "<arch>.block_count" from a GGUF header.
func ggufLayers(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	var bad error
	rd := func(v any) {
		if bad == nil {
			bad = binary.Read(r, binary.LittleEndian, v)
		}
	}
	str := func() string {
		var n uint64
		rd(&n)
		if bad != nil || n > 1<<24 {
			bad = errors.New("not a valid GGUF file")
			return ""
		}
		b := make([]byte, n)
		_, bad = io.ReadFull(r, b)
		return string(b)
	}
	var h struct {
		Magic, Ver     uint32
		Tensors, Pairs uint64
	}
	rd(&h)
	if h.Magic != 0x46554747 || h.Pairs > 1<<20 {
		return 0, errors.New("not a GGUF model file")
	}
	skip := func(n int) {
		if n == 0 {
			bad = errors.New("not a valid GGUF file")
		} else if bad == nil {
			_, bad = r.Discard(n)
		}
	}
	size := map[uint32]int{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}
	for i := uint64(0); i < h.Pairs && bad == nil; i++ {
		k := str()
		var t uint32
		rd(&t)
		if strings.HasSuffix(k, ".block_count") && t == 4 {
			var n uint32
			rd(&n)
			return int(n), bad
		}
		switch t {
		case 8:
			str()
		case 9:
			var et uint32
			var n uint64
			rd(&et)
			rd(&n)
			for j := uint64(0); j < n && bad == nil; j++ {
				if et == 8 {
					str()
				} else {
					skip(size[et])
				}
			}
		default:
			skip(size[t])
		}
	}
	if bad != nil {
		return 0, errors.New("not a valid GGUF file")
	}
	return 0, errors.New("layer count not found in model file")
}
