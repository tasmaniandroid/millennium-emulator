# Mod-support test devices

Two opt-in device models were added to validate the hardware mods under
development in the companion `Millennium_Mods` tree. Both are **additive and
nil-gated**: when their `Devices` field is unset the emulator behaves exactly as
before, so they do not change stock emulation.

They are driven directly in Go tests (not wired to the browser Phone I/O or the
HTTP API), so they live here as developer/test infrastructure rather than in the
user-facing `PERIPHERALS.md`.

## SD card — `sd.go` (`Devices.SD`)

Models the SD-provisioning mod's bit-bang SD card on the shared Microwire bus:
`SCLK 0x42 bit7`, `MOSI 0x41 bit0`, `MISO 0x40 bit3` (the shared EEPROM DO line),
`CS 0x43 bit7` (active-high, a free output bit). Implements the SPI-mode init
handshake (CMD0 / CMD8 / CMD55 / ACMD41 / CMD58, reporting SDHC) and single-block
read (CMD17) over a raw disk image (a FAT filesystem).

- **Use:** `m.Devices.SD = NewSD(img)`; `nil` leaves the bus unchanged.
- **Hooks:** `sdOutput` taps port writes in `Output`; `Input` presents the card's
  MISO on Status1 bit3 while CS is asserted.
- **Tests:** `sd_integration_test.go` boots the SD-patched 1 MB ROM and checks the
  `config_load` code-cave provisions `config_image` from a FAT image's
  `MILLENNI.CFG` (terminal in service, `sig2 = 0x1F2E`), and that a no-card boot
  stays non-destructive.
- **Bugs this surfaced in the mod/firmware** (not the emulator): the MISO pin
  (bit1 → bit3), the CS polarity/pin (0x41 bit7 is firmware-driven → 0x43 bit7),
  an SC180 `do{}while(0)` miscompile, and a `config_save` argument-signature
  mismatch. The emulator earned its keep here.

## SLE4442 smart card — `sle4442.go` (`Devices.SLE4442`)

Models the SLE4442 protected-memory card as a **command-based FSM** on the
synchronous card bus (`I/O 0xC0 bit1`, `CLK 0xC1 bit3`, `RST 0xC2 bit3`) —
distinct from the SLE4406 bit-stream card already modelled in `cards.go`.
Implements START/STOP bus conditions, 3-byte LSB-first commands, READ MAIN /
READ SECURITY, the PSC verify flow (COMPARE + error-counter spend/restore gating
writes), PSC-gated UPDATE MAIN, UPDATE SECURITY, the reset ATR, and the
processing busy phase.

- **Use:** `m.Devices.SLE4442 = NewSLE4442(main, psc)`; `nil` leaves the bus
  unchanged. `cardInput` routes to `sle44Miso` when it is present.
- **Test:** `sle4442_card_test.go` bit-bangs the bus exactly as the `mods/sle4442`
  driver does, so it validates both the device model and the driver's protocol
  logic (reset/ATR, READ MAIN, correct-PSC accept, PSC-gated UPDATE MAIN with
  read-back, wrong-PSC rejection).
- **Bug this surfaced in the device model:** output/sample must advance on the
  **CLK rising** edge, else the STOP's trailing clock-low eats a READ's first
  output bit (dispatch happens on the STOP).

## Using a device in a test

```go
m := NewMachine("mtr2")
m.Devices.SLE4442 = NewSLE4442(main, psc) // or m.Devices.SD = NewSD(img)
// drive the card ports with m.Output(...) and read with m.Input(...)
```

No ROM is required for a bus-level device test; `NewMachine` plus the device is
enough. The SD integration test additionally boots a patched ROM.

## Upstream (vekejsn/millennium-emulator) notes

- **These two devices are additive mod-support features**, not fixes. They could
  be offered upstream if wanted, but they exist to validate the mods and are
  gated off by default.
- **No base-emulator bug *fixes* were made in this work** — every change is
  additive: the two new device files, their `nil`-gated hooks in
  `cardInput`/`Output`, and the `Devices` fields.
- **Two base-emulator fidelity items were *observed* (not fixed) — verify before
  any PR:**
  1. **SLE4406 reset bit.** `smartOutput` (`cards.go`) maps `0xC2` **bit2**
     (`e&4`) to the SLE4406 reset line, while the reconstruction's `sle4406.c`
     documents RST = `0xC2` **bit3** (and `smartOutput` itself uses bit3 for the
     address-reset). Possible discrepancy — confirm against the hardware /
     original reference before changing, since the model may have been validated
     that way.
  2. **Out-of-service boot trap.** A no-card / invalid-config boot runs on into
     the out-of-service boot continuation and traps on an illegal Z180 `ED`
     opcode (~`0x86EA`) — a fidelity gap (likely an unmodelled peripheral leading
     to a bad branch), tolerated in the SD test. Candidate for an upstream issue.
