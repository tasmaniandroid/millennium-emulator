# Standing up the NCC loop: provision the emulator with mm_manager

This is the working recipe for taking an emulated **NKA1X02 MTR2.11** terminal from cold boot to a full
**NCC provisioning table download** using **mm_manager** as the NCC server over raw TCP. Driven end-to-end by
`python/examples/provision_ncc.py`.

## Prerequisites

1. **Build mm_manager** (`github.com/hharte/mm_manager` and the `github.com/vekejsn/mm_manager` fork). On modern GCC the bundled
   `third-party/sqlite3.c` trips the global `-Werror` (`add_compile_options(-Wall -Wextra -Werror)` in
   `CMakeLists.txt`); drop `-Werror` there, then:
   ```
   cmake -B build -DCMAKE_BUILD_TYPE=Release && cmake --build build -j
   ```
   Builds `build/mm_manager` + `build/mm_smcard` et al.

2. **Run mm_manager** as the NCC, listening for raw Millennium frames over TCP, with a table set
   (ships preset dirs: `tables/coin`, `tables/card_only`, `tables/default`, `tables/desk`):
   ```
   mm_manager -T 127.0.0.1:16420 -n 1234 \
       -d <mm_manager>/tables/default -t <mm_manager>/tables/coin
   ```
   (The startup `Error reading csv stream, line=190` on `config/control_rom_versions.csv` is **benign** —
   it's a missing trailing newline on the last row; NKA1X02 is matched at line 138.)

3. **Build + run the emulator server** (`go build -o mmemu . && ./mmemu`, serves `:8787`), or just let
   `Phone()` start its own private server (what the example does).

## Run

```
python python/examples/provision_ncc.py /path/to/nka1x02_combined_1mb.bin
```
Expected tail:
```
[AT-DOWNLOAD  ] 'Press * to start NCC |      download'
=== NCC download (continuous 64x realtime) ===
[RESULT       ] 'Completed:        02 | To continue, press *'
ncc: connected=False tx=1470 rx=30451
SUCCESS: NCC table download completed (30451 bytes received). Terminal clock/tables provisioned.
```
After this the terminal's display shows the **date from the NCC time-sync table** (tables applied).

## The install flow (craft menu)

Cover-open + PIN `55555*` → `#` INSTALL → **C.O. line check** (off-hook; "Completed: 00") → enter **line
tel number / serial / NCC tel number** (10 digits each, `*`=SAVE) → **Answer detect check** (off-hook) →
**"Press ∗ to start NCC download"**. Off-hook line tests need simulated **answer supervision**
(`phone.answer(method="both")`) partway through, or they never complete.

## The key finding: run continuously at 64× realtime for the download

mm_manager is a **real-time** peer — it sends a table and waits in **wall-clock** for the terminal's ACK
(`wait_for_mm_ack`), NACKing/retrying on timeout. The emulator advances **simulated** time only while running.
Driving the download with paused, bounded `run_ms` chunks lets mm_manager's ACK timeout expire between steps →
`did not receive an ACK ... Received NACK, retrying` → the terminal shows **"Failed: 24"** partway.

Fix: during the download, set `speed(64)` and `resume()` so the emulator runs **continuously** (up to 64×
realtime). The firmware then produces ACKs fast enough in wall-clock for mm_manager, and the whole ~155-table
set (~30 KB) downloads in a few wall-seconds. The modem **carrier** must be supplied once after pressing `*`
(`phone.answer(...)`), or the firmware dials but never transmits (the NCC TCP bridge opens only when the line
relay is seized *and* the firmware transmits on ASCI1).

## Remaining for full IN SERVICE (not done here)

After the download the terminal runs post-download **acceptance tests**: a keypad "Go offhook, press all
buttons" test and a **"Please insert and remove your card"** test. The card test runs **card recognition
against the provisioned Card table** — a default magnetic card gives **"Not an accepted card"**. Completing
these with an *accepted* card type is what finishes the install to in-service; that card-acceptance stage is
where smart-card support (e.g. the SLE4442 stored-value mod) plugs in.
