"""Provision an NKA1X02 MTR2.11 terminal over the mm_manager NCC (raw TCP).

Extends install_mtr2.py past the C.O. tests through a full NCC table download.
It drives the craft install (PIN 55555*), the line/answer tests, enters the
line/serial/NCC numbers, then starts the NCC download and runs the emulator
*continuously at 64x realtime* so the mm_manager ACK protocol (which times out
in wall-clock) stays in sync. On success mm_manager pushes the full table set
(~155 tables) and the terminal's clock is set from the time-sync table.

Prereq: start mm_manager first, e.g.
    mm_manager -T 127.0.0.1:16420 -n 1234 \
        -d <tables>/default -t <tables>/coin

Run:
    python python/examples/provision_ncc.py PATH_TO_combined_1mb.bin \
        [--ncc-host 127.0.0.1] [--ncc-port 16420]

NOTE: the download completing is the NCC milestone. Reaching full IN SERVICE
also requires the post-download acceptance tests (keypad "press all buttons" and
a card insert/remove with an *accepted* card type per the provisioned Card
table) -- that card-acceptance stage is left to the caller / the card work.
"""
import argparse, sys, time
from pathlib import Path
sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
from millennium import Phone  # noqa: E402

ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
ap.add_argument("rom", type=Path, help="combined U2+X1 1MB image")
ap.add_argument("--ncc-host", default="127.0.0.1")
ap.add_argument("--ncc-port", type=int, default=16420)
ap.add_argument("--line-num", default="5551234567")
args = ap.parse_args()

def disp(p): return "".join(p.display)
def show(p, tag): print(f"[{tag:13}] {' | '.join(x.rstrip() for x in p.display)!r}")

DONE = ("completed", "press *", "to continue", "= save", "enter line",
        "enter the", "start ncc", "download")

def offhook_test(p):
    p.handset(True); answered = False
    for i in range(45):
        if any(w in disp(p).lower() for w in DONE): break
        if i == 5 and not answered:
            try: p.answer(method="both", delay_ms=1000)
            except Exception: pass
            answered = True
        p.run_ms(500)
    p.handset(False); p.run_ms(1200)

with Phone() as p:
    p.load(str(args.rom), board="mtr2"); p.reset(cold=True); p.pause()
    p.ncc_configure(host=args.ncc_host, port=args.ncc_port)
    p.run_ms(10_000); show(p, "BOOT")

    p.open_cover(); p.run_ms(2_000)
    p.keys("55555*", per_key=700_000)
    p.key("#"); p.run_ms(2_000); show(p, "INSTALL")

    seen = set()
    for _ in range(50):
        t = disp(p).lower(); sig = t[:18]
        if "start ncc" in t or ("download" in t and "press" in t):
            show(p, "AT-DOWNLOAD"); break
        if "offhook" in t: offhook_test(p); continue
        if ("enter" in t and ("num" in t or "tel" in t) or "enter the" in t) and sig not in seen:
            seen.add(sig); p.keys(args.line_num, per_key=300_000); p.run_ms(1000); continue
        if "save" in t: p.key("*"); p.run_ms(2000); continue
        if any(w in t for w in ("continue", "press *", "again", "accept", "yes", "ready")):
            p.key("*"); p.run_ms(2500); continue
        p.key("#"); p.run_ms(2500)
    else:
        raise SystemExit("did not reach the NCC download prompt")

    print("=== NCC download (continuous 64x realtime) ===")
    p.speed(64); p.resume()
    p.device("key", {"key": "*"}); time.sleep(0.6)
    try: p.answer(method="both", delay_ms=600)      # modem carrier
    except Exception: pass
    ok = False
    for _ in range(45):
        time.sleep(2)
        t = disp(p).lower()
        if "completed" in t: ok = True; break
        if "failed" in t: break
    p.pause(); show(p, "RESULT")
    n = p.ncc_state()
    print(f"ncc: connected={n['connected']} tx={n['transmitted']} rx={n['received']}")
    if ok and n["received"] > 10_000:
        print("SUCCESS: NCC table download completed "
              f"({n['received']} bytes received). Terminal clock/tables provisioned.")
    else:
        raise SystemExit("NCC download did not complete")
