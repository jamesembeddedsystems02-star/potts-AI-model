# Security

## What is protected, and how

| Threat | Protection |
|---|---|
| A stranger on the Wi-Fi joins | Both owners compare a 6-digit number and approve. Unpaired devices are refused |
| Someone in the middle of pairing | Each side commits to a random value before seeing the other's, so a matching number is a 1 in 1,000,000 guess per attempt |
| Eavesdropping, impersonation | TLS 1.3 both ways, with each device's certificate fingerprint pinned at pairing |
| A lost or sold device | Remove it on the host. Its open connections stop too |
| A web page attacking the local screen | Secret token, strict cookie, Host and Origin checks, no outside content |
| A hostile host sending code to a member's screen | Pool data is decoded into plain numbers and text before display |
| Flooding | Limits on connections, pairing attempts, jobs per device, queue and message size |
| Generated code that is faulty or hostile | Potts never runs Python or other scripts. Web pages run only in a sandboxed frame with its own empty origin: no network, cookies, files or access to Potts, and a time limit on loops |
| A stolen sign-in | OpenRouter sign-in uses PKCE and a one-time secret that expires in 10 minutes. Potts never sees a password, and the key is never shown again |
| Surprise costs | The sign-in is limited to models marked free with a price of zero |
| A harmful plugin or skill | Plugins run only in the sealed frame. Skills are text and cannot start anything |
| A damaged or swapped model | SHA-256 check against the value the server publishes, over HTTPS |
| A changed engine file (Windows) | Compared with the copy inside Potts.exe on every start |
| A saved online key leaking | Never shown again, never sent to members, dropped if the address changes |

## Known limits

- Generated code that you save and run yourself has your full rights. Read it first.
- Any device that answers a job can read that job. Pair only devices you trust.
- The checksum comes from the same site as the model. It catches damage, not a compromised publisher.
- Settings, keys and the device identity are stored unencrypted in the user's private app folder. Someone with access to your account can read them.
- In combined mode llama.cpp's RPC worker listens on 127.0.0.1 without a password, so another program on that device could reach it. It runs only while combined mode is on.
- The OpenRouter key itself could be used for paid models by someone who copies it from the settings file. Set a spending limit there or sign out.
- Open only model files from sources you trust: the engine that reads them is native code.
- Potts.exe is not signed with a publisher certificate, and nobody outside the project has audited the code.

Report problems privately to the repository owner before publishing them.
