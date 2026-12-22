# Safety

This borrows the hazard and safe-state way of thinking from functional safety. Potts is **not** developed to ISO 26262 and must not control vehicles, machines or medical equipment.

| Hazard | Detected by | Safe state |
|---|---|---|
| Phone overheats | Android thermal status, every 5 s | Severe: no pool work. Critical: no work at all |
| Battery drained by others | Battery level | No pool work below 25% unless charging |
| Memory runs out | Free memory, every 2 s | Shorter chat memory, then a lighter model |
| Device disappears mid-answer | Broken connection, or 9 s silence | Partial answer is discarded and the job moves |
| Engine crashes | Process exit | Restart, at most 3 times, then a clear message |
| Combined model loses a device | Tunnel or heartbeat lost | Back to separate devices |
| Host disappears | 9 s silence | Each device answers by itself and keeps looking |
| Potts itself crashes | Windows job object, Linux/Android parent signal | The engine is closed too |
| Settings file damaged | Parse check at start | Reset. All devices must pair again |
| Wrong or harmful answer | Not reliably detectable | Notice under the chat, cautious instructions to the model. A person must check |

The thermal limit depends on the phone maker reporting temperature. Not every phone does.
