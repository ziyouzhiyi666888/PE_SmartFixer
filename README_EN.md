# 🚀 PE-SmartFixer: AI System Repair Tool for WinPE

`Version: v1.3` │ `Target: WinPE` │ `Core: Go (no third-party deps)` │ `Brain: Qwen` │ `License: GPL-3.0`

Drop in a BSOD screenshot, let the AI read it and tell you what's wrong; if the usual routes don't fix it, let it do the repair itself.

<img width="620" alt="PE-SmartFixer v1.2 main window" src="img/main.png" />

<img width="620" alt="PE-SmartFixer v1.2 deep-repair agreement dialog" src="img/agreement.png" />

---

This tool completely replaces the fragmented WinPE workflow of manually looking up documentation and hand-editing scripts. A multimodal vision model (VLM) acts as the diagnostic entry point, while Go handles the low-level system work — **read the symptom, fix the machine in one pass**.

---

## ✨ Key Features

- ⚡ **Diagnose from a screenshot**: drop in a BSOD photo; the AI reads the cause directly. No error-code memorising, no manual lookups.
- 🪶 **Single file, no install**: one `.exe`, no runtime, no Python. Copy it to a USB stick and run.
- 🧠 **Remembers what you tried** (v1.2): repair attempts and applied actions are stored in `pe_fix_memory.json` on the *target* disk, isolated per machine.
- 🛑 **Stops itself after repeated failures** (v1.2): three failed rounds within 24 hours and it stops — no more token burn, no more blind changes.
- 🎯 **Changes only what it should**: limited to specified registry start values and files under `X:\Windows\`. Out-of-scope writes are rejected; backups are taken before every change, and no backup means no change.
- 🤖 **It investigates and decides on its own** (new in v1.2): v1.1 executed fixed instructions produced by the model. In v1.2, pressing `🔧 Deep Repair` lets the AI open a shell, inspect, change, and verify by itself — not limited to a preset list of operations.
- 🔐 **Three permission tiers, your choice** (new in v1.2): 👁 read-only, ✋ ask-before-each-change, ⚡ hands-off. You decide.
- 🚫 **19 classes of high-risk commands never run** (new in v1.2): `diskpart`, `format`, `bcdboot`, `shutdown` and others are hard-blocked in every tier.
- 📄 **Export a report when repair fails** (new in v1.2): when everything is exhausted, export a `.txt` with the full diagnosis trail, attempted actions and where it got stuck.
- 🩺 **BSOD dump & event log cross-analysis** (new in v1.3): parses `Minidump` / `MEMORY.DMP` (`MDMP` & `PAGEDU64`) plus `System.evtx` BugCheck events, and correlates multiple dumps to spot repeated stop codes, memory errors, and high-frequency crashes.
- 🖼️ **Vision & safe registry apply in Deep Repair** (new in v1.3): sends screenshots directly to the deep-repair agent, and routes registry changes through a structured request workflow with backup, confirmation, write, and read-back verification.
- 🔑 **In-app API key setup & WinPE portability** (new in v1.3): configure your API key via the `🔑 Key` dialog without editing JSON, and run from any USB or WinPE folder with automatic relative-path resolution.

---

## 💬 Questions or Issues?

Open an issue on [GitHub](https://github.com/ziyouzhiyi666888/PE_SmartFixer/issues), or join the QQ group below (Chinese-language community).

<img width="160" alt="PE-SmartFixer official QQ group QR code" src="https://github.com/user-attachments/assets/22a38a96-9494-4a26-843e-fd6d9c7dca1b" />

---

## ✨ Two Buttons, Two Workflows

v1.2 keeps the safe, predictable diagnostic flow from v1.1 and adds a repair agent that can actually act. Start with the diagnosis; escalate only if it isn't enough.

| | 🚀 Start Diagnosis (classic) | 🔧 Deep Repair (new) |
|---|---|---|
| **What it is** | Vision + text; the AI returns fixed repair instructions | An AI agent that investigates, reasons and executes |
| **What it does** | Applies `REG\|service` / `FILE\|name\|relpath` instructions: boot start values, missing system files | Opens a shell, inspects, changes, verifies — not limited to preset operations |
| **How you control it** | Risk grading: SAFE / WARNING / CRITICAL; high risk requires manual confirmation | Three permission tiers of your choice (below) |
| **What it needs** | Main binary + `config.json` (~10 MB) | Plus the `reasonix` and `bash` folders (~400 MB total) |
| **Network** | Required | Required |

---

## 🛡️ Three Permission Tiers

After pressing `🔧 Deep Repair`, the agreement dialog lets you pick one:

| Tier | Behaviour | When to use |
|---|---|---|
| 👁 **Read-only check** | Observation only; any attempt to modify the system is rejected | You want the cause identified, not fixed |
| ✋ **Guarded** (recommended) | Every potentially modifying action prompts for approval | Default for most situations |
| ⚡ **Full** | Executes directly, no per-action prompting | You already know the cause and want it fixed in one pass |

**In every tier, the following commands are hard-blocked and never executed:**

`diskpart` / `format` / `bcdboot` / `bcdedit` / `mbr2gpt` / `reg delete` / `reg add` / `reg import` / `reg restore` / `sc delete` / `sc stop` / `net stop` / `taskkill` / `rm -rf` / `rmdir` / `del /f` / `del /s` / `shutdown` / `restart-computer`

**Write scope is confined to the target system drive** — the agent cannot reach outside it.

---

## 📦 Two Packages

### Lite (~10 MB)

```
PE_SmartFixer_v1.3_lite.zip
├── PE_SmartFixer.exe    # main binary
├── config.json          # put your API key here
└── README.txt           # short instructions
```

Classic diagnosis only. Same usage and size as v1.1.

### Full (~400 MB)

```
PE_SmartFixer_v1.3_full.zip
├── PE_SmartFixer.exe
├── config.json
├── reasonix\            # the AI agent itself (~191 MB)
├── bash\                # portable shell environment (~199 MB)
└── README.txt
```

Both workflows available. **`reasonix` and `bash` must sit next to the executable — missing either one disables Deep Repair.**

> Why so large: Deep Repair does not call a single cloud endpoint. It ships a complete agent that runs commands, reads output and decides the next step, together with the shell environment it needs. Neither compresses down much.

---

## 📖 Quick Start

> **Requirements**: Windows PE (Win7 – Win11 kernels), **network access required**.
> **Download**: see the [Releases page](https://github.com/ziyouzhiyi666888/PE_SmartFixer/releases/); pick the lite or full package.

1. **Extract** everything into one folder (e.g. `X:\PE_SmartFixer\` on a USB stick)
2. **Set your key**: launch the tool and press the `🔑 Key` button at the bottom right, paste your API key and save.
   > It takes effect immediately after saving; tick "Show plaintext" if you want to verify the paste.
3. **Run as administrator** — right-click → *Run as administrator*
   > A plain double-click lacks the privileges needed to write to the system drive.
   > Inside WinPE you are usually already administrator; a double-click will do.
4. **Describe the problem**: type the symptom (e.g. `BSOD 0x0000007B`), or press `📷 Select Screenshot` to attach BSOD photos (optional, up to 3)
5. **Diagnose first**: press `🚀 Start Diagnosis`, wait 10–60 s, read the result
6. **Escalate if needed**: press `🔧 Deep Repair`, choose a tier, accept the agreement, start

---

## 🔄 What Happens After Repeated Failures

The tool remembers what was attempted. On the same system drive:

- **3 failed classic diagnoses** → screenshot and diagnosis buttons are locked; only Deep Repair remains
- **3 more failed Deep Repair rounds** → everything is locked except `📄 Export Report`

**This is not a restriction; it protects your disk.** Repeated failure usually means failing hardware or a severe infection — further blind attempts make things worse. Once locked:

- `📄 Export Report` produces a `.txt` with the full diagnosis trail, attempted actions and failure point
- Reset: delete `X:\Windows\pe_fix_memory.json` on the target drive (X = your system drive)

**Where is the record stored?** On the **target system drive** at `X:\Windows\pe_fix_memory.json`, never inside the PE image — automatically isolated per machine.

---

## ✅ What It Can Fix

- `0x0000007B` BSOD caused by storage mode mismatch (AHCI / RAID / IDE)
- Boot failures caused by a critical service being disabled
- Missing or corrupted storage driver files (e.g. `iaStorV.sys`)
- Crashes caused by optimisation tools that edited the registry incorrectly
- Driver conflicts and driver load failures
- **New in v1.2**: system-level issues not covered above — Deep Repair works out the approach itself

## ❌ What It Cannot Fix

- Physical hardware faults (bad sectors, faulty RAM, dead mainboard)
- Broken boot records (MBR / UEFI) — **the required commands are hard-blocked; use your PE's own boot-repair tools**
- BIOS / UEFI firmware settings (boot order, storage mode)
- Full-disk encryption (BitLocker)
- Data recovery (deleted or formatted files)
- Diagnosis without network access

---

## ❓ FAQ

**Q1: "Cannot read config.json"?**
Make sure `config.json` sits next to the executable and was not mangled by Notepad.

**Q2: "api_key missing"?**
Fill it in. Do not delete the quotes.

**Q3: AI request times out or fails?**
Confirm the PE has network access. The endpoint used is Alibaba Cloud's Qwen service.

**Q4: `Deep Repair` does nothing / agent not found?**
You are on the lite package, or `reasonix` / `bash` are not next to the executable. Download the full package or move the two folders over.

**Q5: Deep Repair reports "blocked" halfway through — is it broken?**
Not necessarily. **It may have already changed something.** Verify the current state yourself instead of trusting the summary alone. The usual cause is a command caught by a safety rule.

**Q6: Still BSOD after repair?**
Backups are kept:
- File backups: `.bak` next to the original
- Registry backups: `X:\Windows\<service>_Start_backup.reg`
- Running the tool again rolls back the previous start-value changes automatically

**Q7: What is `pe_fix_memory.json`? Can I delete it?**
It records repair attempts on that machine. After 24 hours the tool treats the last round as successful and removes it. Deleting it manually resets the counters.

**Q8: Can it work offline in the PE?**
No. Both diagnosis and repair require network access.

**Q9: Does it run on a normal Windows install?**
It launches and diagnoses, but registry surgery must happen in the PE. In a live system the target hive is locked, and you will see a "failed to mount registry: required privilege not held" message — expected behaviour, not a bug.

**Q10: Is there a 32-bit build?**
**v1.3 is 64-bit only.** The agent behind Deep Repair is a 64-bit program. A 32-bit build (classic diagnosis only) will be released separately.

---

## ⚖️ Licensing

**Free for individuals; commercial licensing for vendors:**

- ✅ Individual users: free, no licence required
- ✅ Personal PE builders (non-commercial): free, keep the author credit and source reference, do not alter copyright notices
- 💰 Commercial PE vendors, commercial products, for-profit integration: commercial licence required — contact the author
- ❌ Unlicensed commercial integration is an infringement; the author reserves the right to pursue legal action

## ⚠️ Disclaimer

This tool is free software provided **as is**, without warranty of any kind, express or implied.

By using it you acknowledge that:

- It modifies the target system's registry and system files — **this carries risk**
- **In Full tier the AI acts autonomously; a wrong change may be irreversible**
- The author accepts no liability for data loss, system damage or any other loss resulting from use of this tool
- Back up important data before attempting repairs

If you do not accept these terms, do not use the tool.

---

## 📝 Changelog

### v1.3 — BSOD Dump & Event Log Analysis + Full WinPE Portability

> Builds on v1.2's deep-repair agent with BSOD dump / event log parsing, multimodal vision in deep repair, a safe registry-apply workflow, in-app API key setup, and relative-path portability for WinPE.

#### 🆕 New: BSOD Dump & Event Log Cross-Analysis
- **Dump Parsing**: Scans `Minidump\*.dmp` and `MEMORY.DMP` on the target Windows drive, supporting both `MDMP` minidumps and `PAGEDU64` kernel/full dumps to extract stop codes, parameters, faulting modules, and crash timestamps
- **System.evtx BugCheck Reader**: Extracts BugCheck (EventID 1001) records from offline `System.evtx` for cross-verification against dump files
- **Multi-Dump Correlation**: Detects repeated stop codes, memory-related crash patterns, and high-frequency crashes within 24 hours, feeding hardware/root-cause hints to the AI

#### 🆕 New: Vision in Deep Repair & Safe Registry Apply
- **Multimodal Vision**: Attaches user-selected BSOD screenshots directly to deep-repair messages so the agent can see them regardless of `--workspace-only` restrictions
- **Registry Apply Workflow**: Allows the deep-repair agent to submit structured registry change requests; the host app mounts the offline hive, backs up the old value, asks the user for confirmation, writes, reads back to verify, and logs to `pe_fix_memory.json`

#### ✨ Enhancements & Fixes
- **In-App API Key Setup**: Added `🔑 Key` button to configure and validate the API key without editing `config.json` manually; startup model probe failures no longer block the main window
- **Full WinPE Portability**: `config.json` and `reasonix/config.toml` resolve relative paths against the executable directory so the package runs from any USB or WinPE folder

---

### v1.2 — From executing orders to making judgement calls

> The core change: in both versions the AI performs repairs, but v1.1 executed fixed instructions supplied by the program, while v1.2 investigates and decides for itself. **Classic diagnosis from v1.1 is fully preserved** — you can always fall back to the safe, predictable workflow.

#### 🆕 New: Deep Repair (AI agent)

- Press `🔧 Deep Repair` and the AI opens a shell, investigates, changes and verifies
- Three permission tiers: 👁 read-only / ✋ guarded / ⚡ full
- Approval dialogs show the exact command it wants to run
- Progress is streamed into the main window — no black console to guess from
- A live progress window with an interrupt button

#### 🆕 New: 19 hard-blocked command classes

`diskpart`, `format`, `bcdboot`, `shutdown` and 15 more **never execute in any tier**. A single mistake with these can destroy data or brick a disk.

#### 🆕 New: Confined write scope

The agent can only modify files inside the target system drive.

#### 🆕 New: Export diagnostic report

When every repair attempt fails, `📄 Export Report` writes a `.txt` containing the full trail, attempted actions and failure point.

#### 🆕 New: Human-readable report

Raw instructions such as `REG|iaStorV` are translated into plain language.

#### ✅ Preserved from v1.1

- Classic diagnosis (vision + `REG|` instructions) — **unchanged**, identical behaviour
- Four-layer safety whitelist (instruction format, service name, file name, path traversal)
- On-disk black box memory (`pe_fix_memory.json`)
- 24-hour active defence and the 3-failure fuse
- Automatic rollback of previous changes
- Automatic backups (no backup → no modification)

#### 🔧 Fixed

- Crash when pressing "Allow" in the approval dialog
- Approval dialog computed a width of 0 and became invisible
- Line breaks lost in dialog body text
- Text written into the input box was cleared immediately

#### 📋 Known Limitations

- Deep Repair occasionally reports "blocked" after the change already took effect
- 32-bit build not released yet

---

### v1.1 — Long-Term Memory & Multi-Stage Adaptive Risk Fusing

> The tool evolved from a stateless one-shot repair utility into a **self-adapting repair system with persistent memory**. All new code relies exclusively on the Go standard library, so the binary size is essentially unchanged (amd64: 4.93 MB) and the project remains **dependency-free**.

#### 🆕 New: On-disk black box (long-term memory)

- After every applied repair round, the tool writes `X:\Windows\pe_fix_memory.json` on the **target** system drive (never on the PE itself):
  `{"last_repair_time":"YYYY-MM-DD HH:MM:SS","diagnose_count":X,"last_action":"REG|a;REG|b"}`
- **Atomic write**: content is written to a `.tmp` file and then renamed, so a power loss can never leave a half-written record.
- **Per-machine isolation**: the record travels with the target disk and never pollutes other machines.
- **Forward compatible**: tolerates a UTF-8 BOM and ignores unknown fields.
- **Exact de-duplication**: actions are compared token-by-token (a substring match can no longer swallow `REG|iaStor` into `REG|iaStorV`).

#### 🆕 New: Multi-stage adaptive risk fusing

- **24-hour active defence**: on startup, if the last repair is older than 24 hours the system assumes the previous fix succeeded, **deletes the record** and returns to a clean first diagnosis.
- **Hard fuse after 3 consecutive failures**: within 24 hours, `diagnose_count >= 3` makes the tool intercept **locally and issue no network request at all** (saving tokens). The main UI shows a high-risk warning and locks the "Start Diagnosis" button.
- **Clock-skew safe**: if a dead CMOS battery pushed the clock into the future, the record is treated as *not expired* — conservative fusing, never a free pass.

#### 🆕 New: Asymmetric pre-flight transaction rollback

- On startup the tool parses previously failed `REG|<service>` tickets and, **before the AI is consulted again**, restores the previous `Start` value: `reg load` the target SYSTEM hive → **rewrite the path** → `reg import` → `reg unload`.
- ⚠️ **Implementation detail that matters**: paths inside the backup `.reg` are *online* paths (`HKLM\SYSTEM\...`). Importing that file directly only modifies **the PE's own registry**. v1.1 rewrites the mount point (`SYSTEM` → `SysTemp`) so the restore truly lands on the offline target hive — and aborts the rollback if the rewrite fails, rather than silently writing to the wrong place.
- **Non-blocking**: the rollback outcome is merged into the main window text instead of a modal dialog that would stall startup.

#### 🆕 New: In-memory negative constraint prompt

- The static `config.json` is **never rewritten**; the historical failure ticket is evaluated at runtime.
- A "historical intensive-care record" is appended to the `systemPrompt`, forcing the model to **seal off every previously failed path**, discard its earlier hypotheses and change its reasoning dimension.
- Special characters (`%`, quotes, backslashes) in the ticket cannot corrupt the prompt.

#### 🆕 New: Four-layer safety whitelist (defends against wrong AI instructions)

| Layer | Purpose | Blocked example |
|-------|---------|-----------------|
| Instruction format | `REG\|service` (max 2 segments) / `FILE\|name\|relpath` (exactly 3) | `REG\|a\|b` |
| **Service-name whitelist** | letters, digits, `_`, `.`, `-` only | `REG\|svc&calc` (command injection) |
| **File-name whitelist** | rejects `\ / : * ? " < > \|` | `FILE\|a/b.sys\|drivers` |
| **Path-traversal guard** | target must stay inside `X:\Windows\` | `FILE\|x\|..\..\..\Users` |

> Validation runs twice — at parse time and again at execution time — so a bypassed first layer is still stopped before any directory is created or file written.

#### 🔧 Fixed since v1.0

- **32-bit build was completely unusable on 64-bit Windows.** Root cause: **WOW64 file-system redirection** maps `C:\Windows\System32` to `C:\Windows\SysWOW64` for 32-bit processes, and `SysWOW64\config\SYSTEM` does not exist — so the system drive could not be found (all repairs silently disabled) and repairs targeting `System32` would have written to `SysWOW64`. Fixed by calling `Wow64DisableWow64FsRedirection()` at startup.
- **AI JSON containing Windows paths failed to parse** (`invalid character 'D' in string escape code` because `\D` is not a legal JSON escape). Illegal escapes are now repaired before parsing — idempotently, leaving `\n` / `\uXXXX` untouched.
- **Placeholder hint text did not disappear on click.** Now uses focus-gained/focus-lost handling.
- **AI received an empty description** because the status message was inserted *before* the user input was read. Reading now happens first, text length uses `GetWindowTextLengthW`, and unclosed marker lines are filtered.
- **Registry modification continued even when its `.reg` backup failed** — a real data-safety hole. The mutation is now aborted when the backup cannot be written.
- **Backup failure reasons are now explained in plain language**: `Access is denied` → insufficient privileges, `write protected` → read-only media, `I/O error` / `CRC` → suspected bad sectors, etc.
- **Robustness & quality**: 5-second timeouts on every registry command, DNS pre-flight before cloud downloads, `atomic.Pointer` for the cross-thread AI result, whole-project `gofmt`, zero `go vet` warnings, and **212 automated tests**.

#### 📋 Known Limitations

- A record timestamped *exactly* 24 hours ago is treated as slightly older than 24 hours (process start latency), i.e. it returns to a clean first diagnosis — the threshold semantics are `> 24h`.
- The [WMP specification](WMP_SPEC_EN.md) has **no reference implementation yet**: no stdin/stdout JSON-RPC interface and no `wmp_manifest.json` in this project.
- `CRITICAL` is a **human-confirmed** action (high-risk warning plus the AI's suggested operations) rather than a hard block.

---

### v1.0

- Initial release
- AI diagnosis from text and screenshots
- Registry service repair (`REG|service`)
- System file restoration (`FILE|name|relpath`)
- Automatic backup and rollback guidance
- Three-level risk grading (SAFE / WARNING / CRITICAL)

---

## 🗺️ Roadmap

Being explored, not yet shipped — contributions welcome:

- **Fully offline inference**: mount a GGUF VLM from the USB partition and route requests to a local engine, keeping the WinPE image small
- **Minidump analysis**: feed `.dmp` crash snapshots alongside the BSOD screenshot
- **DISM offline driver injection**: provision storage drivers (e.g. Intel VMD) without booting the target system
- **Localisation**: decouple Win32 strings into a translation layer
- **32-bit build**: classic diagnosis only

---

## 🤝 Contributing

Pull requests and issue discussions are welcome on any of the tracks above. Please open an issue first for larger changes.

---

## 📬 Contact & Copyright

- **Author**: ziyouzhiyi666888
- **Email**: 865796217@qq.com
- **License**: **GNU General Public License v3.0 (GPL-3.0)**. Commercial distributors and PE deployment vendors must obtain separate commercial licensing from the author before integration. Unauthorized closed-source distribution is prohibited.

---

## ☕ Support the Author

If this tool helped you, you're welcome to buy the author a coffee 🙏

<img width="260" alt="WeChat reward QR code" src="https://github.com/user-attachments/assets/0c3f45dd-2a43-4dcf-99a7-dd4a0c604481" />

<img width="260" alt="Alipay reward QR code" src="https://github.com/user-attachments/assets/832b0429-5a31-4d21-b928-78a94497596b" />

Donations are entirely voluntary and unlock no additional features.
