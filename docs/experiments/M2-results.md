# M2 Experiment Results — Invisible Coordination Signals

- **Date:** 2026-12-22 (`10:54`–`12:45 CET`)
- **Setup:** Two real WhatsApp accounts (**A** sending `!probe`, **B** observing)
  in a group chat, both running `wa-transcriber` with `WAT_EXPERIMENTS=1`.
- **Procedure:** [M2-playbook.md](M2-playbook.md) — 20 runs of `!probe` (each
  sending variants V1–V6 10 s apart, quoting a voice note from B), plus manual
  visibility/notification inspection on the recipient phone.

## 1. Delivery & latency (20 runs)

Extracted from `probe-tx` (Account A) and `probe-rx` (Account B) logs:

| Variant | Wire format | TX | RX (group) | Min (ms) | p50 (ms) | p95 (ms) | Max (ms) | Distinct RX values |
|---|---|---:|---:|---:|---:|---:|---:|---|
| **V1** | Empty reaction `""` + `GroupingKey = "wat/claim/1"` | 20 | **20 / 20** | 145 | **428** | **950** | 1098 | `wat/claim/1` |
| **V2** | Empty reaction `""` (no `GroupingKey`, control) | 20 | **20 / 20** | 217 | 519 | 923 | 1073 | `""` |
| **V3** | Reply `probe V3` + `ContextInfo.ConversionSource = "wat/1"` | 20 | **20 / 20** | 182 | **620** | **1003** | 1063 | `wat/1` |
| **V4** | Reply `probe V4` + `ContextInfo.ConversionData = "wat/1"` | 20 | **20 / 20** | 116 | 703 | 947 | 1093 | `wat/1` |
| **V5** | Reply `probe V5` + `ContextInfo.EntryPointConversionSource = "wat/1"` | 20 | **20 / 20** (+3 private*) | 208 | 829 | 1063 | 1113 | `wat/1`, `global_search_new_chat` |
| **V6** | Plain reply `probe V6` (control) | 20 | 0 *(expected)* | — | — | — | — | — |

\* During the test window, official WhatsApp itself populated
`ContextInfo.EntryPointConversionSource = "global_search_new_chat"` on 3
unrelated private-chat messages. `ConversionSource` (V3) had zero organic
collisions.

## 2. Visibility & notifications

- **V1 & V2 (empty reactions):** Triggered **no push notifications**, no
  reaction badges, and no visible chat bubbles or placeholders on the second
  account's phone.
- **V3–V5 vs V6 (text replies):** Normal quoted text replies (`probe V3`..`V6`)
  appeared identically in chat with no ad/conversion banners.

## 3. Decision (applying `docs/PLAN.md#m2` gate-out table)

1. **Claim = V1 (`ReactionMessage` empty `""`, `GroupingKey = "wat/claim/1"`):**
   Passed all criteria — invisible, no notifications, **20/20** received
   (gate: ≥ 19/20), **p95 = 950 ms** (gate: < 2000 ms, worst sample 1098 ms).
   - **Action:** Turn coordination claims **on by default** (`-coord-claims`
     defaults to `true`; `-coord-claims=false` or `WAT_COORD_CLAIMS=0` reverts
     to observe-only mode).
2. **Tag = V3 (`ContextInfo.ConversionSource = "wat/1"`):**
   Passed **20/20** with zero organic collisions (preferred over V5, which
   WhatsApp itself populates on some chats). Already wired in
   `internal/wa/wa.go` (`TagSource = "wat/1"`).
3. **Experiment code (`WAT_EXPERIMENTS=1`):**
   Kept isolated in `internal/bot/experiment.go` and `internal/wa/experiment.go`
   behind `WAT_EXPERIMENTS=1` (unreachable by default) so the matrix can be
   re-verified if a future WhatsApp client update changes how reactions or
   `ContextInfo` fields are handled.
