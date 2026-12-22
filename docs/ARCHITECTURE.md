# Architecture

Every device runs the same core. One device hosts the pool, the others join it.

    Screen (one web page, shown in the app window)
      |  127.0.0.1 only, secret token
    Core (Go, one program)
      |- chat routing      http.go, app.go     online -> pool -> this device
      |- scheduler         sched.go            picks a device, queues, moves failed jobs
      |- pool network      pool.go             pairing, TLS 1.3, heartbeats, tunnels
      |- auto-tuning       auto.go             speed test, lighter model, shorter memory
      |- models            models.go           download, checksum, copy between devices
      |- online gateway    gateway.go          OmniRoute and other compatible services
      |- engine control    engine.go, control.go
      |  127.0.0.1 only, random key
    Engine (llama.cpp, separate program)
      |
    Model file (Qwen 3.5, 0.8B to 9B)

## One job

1. The screen sends the chat to the local core.
2. A member forwards it to the host over an encrypted connection. A device on its own handles it itself.
3. The scheduler picks a device that is free, sharing, cool and charged.
4. The host reaches that device's engine through a tunnel the device opened, so only the host needs an open port.
5. Words stream back. If the device disappears, the job restarts on another one.

## Two ways to use several devices

- **Pool (default):** each device holds a whole model and takes whole jobs. More devices finish more jobs.
- **Combined (experimental):** one model's layers are split by free memory over llama.cpp RPC. This allows a larger model, not faster answers.

## Ports

| Port | Open to | Use |
|---|---|---|
| 7707 TCP | this device | screen and OpenAI-compatible API |
| 7708 TCP | local network, host only | pool, TLS 1.3 |
| 7708 UDP | local network, host only | "find a pool" replies: name, port, public fingerprint |
