// Potts: one AI assistant that runs on one device or on a pool of devices.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

const Version = "0.4.0"

func main() {
	dataDir := flag.String("data", defaultDataDir(), "data folder")
	engineDir := flag.String("engine", "", "folder with the llama.cpp programs")
	uiAddr := flag.String("ui", "127.0.0.1:7707", "local UI address (loopback only)")
	poolPort := flag.Int("port", 7708, "pool port on the local network")
	name := flag.String("name", "", "device name")
	platform := flag.String("platform", runtime.GOOS, "platform label")
	token := flag.String("token", "", "UI token (random when empty)")
	guard := flag.Bool("stdin-guard", false, "exit when stdin closes")
	headless := flag.Bool("headless", false, "do not open a window")
	flag.IntVar(&threadsFlag, "threads", 0, "processor threads for the AI engine (0 = automatic)")
	flag.Parse()

	if err := os.MkdirAll(filepath.Join(*dataDir, "models"), 0o700); err != nil {
		log.Fatal(err)
	}
	if f, err := os.OpenFile(filepath.Join(*dataDir, "potts.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	}
	instance := filepath.Join(*dataDir, "instance.json")
	if !*headless && focusRunning(instance) {
		return
	}
	if *engineDir == "" {
		d, err := unpackEngine(*dataDir)
		if err != nil {
			fatalBox("Potts could not unpack its AI engine: " + err.Error())
		}
		*engineDir = d
	}
	if *token == "" {
		*token = randHex(16)
	}
	app, err := NewApp(*dataDir, *engineDir, *platform, *name, *poolPort, *token)
	if err != nil {
		fatalBox("Potts could not start: " + err.Error())
	}
	url, err := app.ServeUI(*uiAddr)
	if err != nil {
		fatalBox("Potts could not open its local page: " + err.Error())
	}
	b, _ := json.Marshal(map[string]string{"url": url})
	os.WriteFile(instance, b, 0o600)
	fmt.Println("READY " + url)
	app.Resume()

	quit := make(chan os.Signal, 2)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	if *guard {
		go func() {
			r := bufio.NewReader(os.Stdin)
			for {
				if _, err := r.ReadString('\n'); err != nil {
					quit <- os.Interrupt
					return
				}
			}
		}()
	}
	if !*headless {
		go func() {
			if openWindow(url, *dataDir) { // true: the window was ours and is now closed
				quit <- os.Interrupt
			}
		}()
	}
	select {
	case <-quit:
	case <-app.quit:
	}
	app.Shutdown()
	os.Remove(instance)
}

func focusRunning(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var v struct{ URL string }
	if json.Unmarshal(b, &v) != nil || v.URL == "" {
		return false
	}
	c := http.Client{Timeout: time.Second}
	r, err := c.Get(v.URL)
	if err != nil {
		return false
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		return false
	}
	openWindow(v.URL, filepath.Dir(path))
	return true
}

func defaultDataDir() string {
	d, err := os.UserConfigDir()
	if runtime.GOOS == "windows" {
		if l := os.Getenv("LOCALAPPDATA"); l != "" {
			d, err = l, nil
		}
	}
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "Potts")
}
