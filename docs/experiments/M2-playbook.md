# M2 Experiment Playbook — Invisible Coordination Signals

This playbook walks through running the M2 probe (`wat-czz.2`) with two
WhatsApp accounts **A** and **B** to test whether coordination claims (`V1`)
and transcription tags (`V3`–`V5`) are completely invisible across WhatsApp
clients and reliably delivered.

## 1. What you need

- **Two WhatsApp accounts:** **A** (sender of `!probe`) and **B** (observer).
- **Clients to watch:** at least one **Android** phone and one **iPhone**
  between A and B, plus **WhatsApp Web** (and desktop app, if you use one).
- **Two chats:**
  1. A **private chat** between A and B.
  2. A **group chat** with A, B, and a **3rd person C** (who does not run
     `wa-transcriber`).

## 2. Build and start two local instances

Both instances can run on your dev machine with separate `-data` directories
and `-listen` ports (no boards required):

```sh
git pull
go build -o /tmp/wa-transcriber ./cmd/wa-transcriber
mkdir -p /tmp/wat-m2-a /tmp/wat-m2-b
```

Start **Instance A** (terminal 1):

```sh
WAT_EXPERIMENTS=1 /tmp/wa-transcriber \
  -data /tmp/wat-m2-a \
  -listen 127.0.0.1:8081 \
  -network none \
  2>&1 | tee /tmp/wat-m2-a.log
```

Start **Instance B** (terminal 2):

```sh
WAT_EXPERIMENTS=1 /tmp/wa-transcriber \
  -data /tmp/wat-m2-b \
  -listen 127.0.0.1:8082 \
  -network none \
  2>&1 | tee /tmp/wat-m2-b.log
```

### Link accounts A and B

1. Open `http://127.0.0.1:8081` → set any temporary password → scan the QR
   code with **Phone A**.
2. Open `http://127.0.0.1:8082` → set any temporary password → scan the QR
   code with **Phone B**.
3. Leave the transcription provider **unconfigured** (or turn transcription off)
   so neither instance tries to transcribe your test voice notes during the
   probe.

## 3. What `!probe` sends

When **Account A** replies `!probe` to a voice note, Instance A sends 6
messages **10 seconds apart** (~50 s total) and logs `probe-tx` for each:

| Variant | Wire format | What it tests |
|---|---|---|
| **V1** | Empty reaction (`""`) with `GroupingKey = "wat/claim/1"` | Proposed invisible **claim** |
| **V2** | Empty reaction (`""`) without `GroupingKey` | Control for V1 |
| **V3** | Reply `probe V3` with `ContextInfo.ConversionSource = "wat/1"` | Proposed invisible **tag** (preferred) |
| **V4** | Reply `probe V4` with `ContextInfo.ConversionData = "wat/1"` | Alternate tag |
| **V5** | Reply `probe V5` with `ContextInfo.EntryPointConversionSource = "wat/1"` | Alternate tag |
| **V6** | Plain reply `probe V6` | Control for V3–V5 |

Instance B logs `probe-rx variant=... field=... value=... latency_ms=...` for
every incoming reaction and conversion field.

## 4. Phase 1 — Visibility & notification checks (2 careful runs)

From **Phone B**, send a short 1-second voice note in the **A–B private chat**.

### Run 1 (clients in foreground)
1. Keep the A–B chat open on Phone A, Phone B, and WhatsApp Web.
2. From **Phone A**, reply to B's voice note with:
   ```text
   !probe
   ```
3. Watch both phones and Web for 60 seconds and note:
   - **V1 (t=0 s) & V2 (t=10 s):** Does *anything* appear on the voice note or
     in the chat (reaction badge, toast, "deleted" placeholder, system line)?
   - **V3 (t=20 s), V4 (t=30 s), V5 (t=40 s) vs V6 (t=50 s):** Do V3, V4, or V5
     look *any* different from plain control V6 (e.g. "from ad" banner,
     special label, formatting)?

### Run 2 (background + locked screen — critical for V1!)
1. Put WhatsApp in the **background** and **lock the screen** on Phone B (and
   move out of the A–B chat on Web so the chat is not at the top of the list,
   if possible — send a message in another chat first).
2. From **Phone A**, reply `!probe` to B's voice note and watch Phone B for
   the first **20 seconds** (before V3 arrives at t=20 s!):
   - Does **V1 (t=0 s)** or **V2 (t=10 s)** trigger a **push notification**,
     wake the screen, vibrate/chime, add an **unread badge**, or **jump the
     A–B chat to the top** of the chat list?
   - Note: V3–V6 at t=20–50 s *are* normal text replies, so they *will* notify;
     only V1 and V2 must stay completely silent.

Repeat the same quick visual check once in the **3-person group** (note whether
person C sees anything for V1/V2 or any label on V3–V5).

## 5. Phase 2 — Delivery & latency repetitions (20 runs)

To measure reliability (`≥ 19/20` received) and latency (`p95 < 2 s`):

1. **Private chat (A–B):** From Phone A, reply `!probe` to B's voice note
   **10 times** (wait ~60 s between runs so each sequence finishes cleanly).
2. **Group chat (A + B + C):** Have B send a short voice note in the group,
   then from Phone A reply `!probe` to it **10 times** (~60 s apart).

*(Tip: you can run a quick 2–3× check first before committing to all 20 runs —
if V1 already causes a push notification or fails to arrive on B, you have your
answer immediately.)*

## 6. Extract counts and latency from the logs

Run this against the saved logs to get the exact summary table for
`docs/experiments/M2-results.md`:

```sh
python3 - <<'EOF'
import re, statistics
from collections import defaultdict

tx = defaultdict(int)
rx = defaultdict(list)

for line in open("/tmp/wat-m2-a.log"):
    if "probe-tx" in line and "failed" not in line and "aborted" not in line:
        m = re.search(r"variant=(\S+)", line)
        if m:
            tx[m.group(1)] += 1

for line in open("/tmp/wat-m2-b.log"):
    if "probe-rx" in line:
        mv = re.search(r"variant=(\S+)", line)
        ml = re.search(r"latency_ms=(-?\d+)", line)
        if mv and ml:
            rx[mv.group(1)].append(int(ml.group(1)))

print(f"{'Variant':<10} {'TX':>4} {'RX':>4} {'p50 ms':>8} {'p95 ms':>8}")
for v in ["V1", "V2", "V3", "V4", "V5", "V6"]:
    vals = sorted(rx[v])
    p50 = int(statistics.median(vals)) if vals else "-"
    p95 = vals[max(0, int(len(vals) * 0.95) - 1)] if vals else "-"
    print(f"{v:<10} {tx[v]:>4} {len(vals):>4} {str(p50):>8} {str(p95):>8}")
EOF
```

*(Note: V6 is a plain control reply without conversion fields, so `probe-rx`
intentionally logs 0 for V6 — V6 is only for visual side-by-side comparison.)*

## 7. Decision criteria (from `docs/PLAN.md#m2`)

| Observation | Decision |
|---|---|
| **V1** invisible everywhere (no bubble, badge, notification, or chat jump), received ≥ 19/20, p95 < 2 s | **Claim = V1** — turn `-coord-claims` on by default (`wat-czz.4`). |
| **V1** visible, notifies, or unreliable | **No claims** — keep observe-only mode by default. |
| At least one of **V3–V5** looks identical to V6 and received 20/20 | **Tag = first passing variant** (prefer V3, which is already wired). |
| None of **V3–V5** acceptable | **Tag = visible prefix** (`🎤 `). |

## 8. Cleanup

When finished, unlink both test devices from Phone A and Phone B (Linked
Devices → Log out) and remove `/tmp/wat-m2-*` and `/tmp/wa-transcriber`.

Share back:
1. Client OS / WhatsApp versions tested (Android, iPhone, Web/desktop).
2. What you saw in Phase 1 (foreground + background/locked) for V1–V6.
3. The Python summary table from step 6.
