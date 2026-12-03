package emu

import (
	"math"
	"os"
	"testing"
)

const sle4442ROMPath = "/home/clank/src/Millennium_Mods/mods/sle4442/build/FW_2.11_NKA1X02_SLE4442test_1mb.bin"

// TestSLE4442InROM boots the SLE4442 self-test ROM (the SC180-compiled driver in a code-cave, run
// once at boot via the config_load hook) with the emulator SLE4442 device inserted, and checks the
// driver drove the card correctly end-to-end. This is the SD-mod playbook applied to the SLE4442:
// it proves the real compiled C driver — not just a Go mirror — talks to the card in-ROM.
func TestSLE4442InROM(t *testing.T) {
	rom, err := os.ReadFile(sle4442ROMPath)
	if err != nil {
		t.Skip("SLE4442 test ROM not found (run mods/sle4442/build/build_rom.sh): " + err.Error())
	}
	m := NewMachine("mtr2")
	if err := m.Load(rom, sle4442ROMPath, nil, "mtr2"); err != nil {
		t.Fatal(err)
	}
	// Insert the card the selftest expects: main[0]=0x42, main[1]=0x99, PSC 11 22 33.
	main := make([]byte, 256)
	main[0], main[1] = 0x42, 0x99
	main[4], main[5] = 100, 0 // prepaid balance = 100 units (u16 LE at main[4..5])
	// issuer-provisioned 3-byte serial/PAN (902600) in the card's identity region (main[20..22]);
	// stage 12 READS this from the card for recognition, proving the identity is sourced from the SLE4442.
	// (main[16] is used by stages 4/5 as the update-main read-back scratch, so the serial lives above it.)
	main[20], main[21], main[22] = 0x90, 0x26, 0x00
	m.Devices.SLE4442 = NewSLE4442(main, [3]byte{0x11, 0x22, 0x33})

	m.Breakpoints = []Breakpoint{{Space: "logical", Address: 0x1C3D}} // the cave hook (stub9)
	res, err := m.Run(RunOptions{Instructions: math.MaxInt64, Cycles: 150_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fault != nil {
		t.Fatalf("boot fault before hook: %s @ pc=0x%X phys=0x%X", res.Fault.Message, res.Fault.PC, res.Fault.Physical)
	}
	if res.Reason != "breakpoint" {
		t.Fatalf("cave hook (0x1C3D) never fired: reason=%s cycles=%d", res.Reason, res.Cycles)
	}
	t.Logf("hook fired @ %d cycles; running the cave selftest", res.Cycles)

	// Let the cave run the selftest; it then spins in cave_tail (so budget is the expected reason).
	m.Breakpoints = nil
	// Budget must cover all 12 stages; stage 12 reads the serial off the card, and the SLE4442
	// bit-bang timing is cycle-heavy, so the full run lands around ~40M cycles — 60M gives margin.
	res2, _ := m.Run(RunOptions{Instructions: math.MaxInt64, Cycles: 60_000_000})
	finalPC := int(m.CPU.PC)
	t.Logf("res2: reason=%s cycles=%d finalPC=0x%04X", res2.Reason, res2.Cycles, finalPC)
	if res2.Fault != nil {
		t.Logf("res2 FAULT: %s @ pc=0x%X phys=0x%X", res2.Fault.Message, res2.Fault.PC, res2.Fault.Physical)
	}
	rb := func(a int) int { return m.ReadPhysical(0xB8000 + a) } // absolute phys of common1 addr
	// The selftest must run under di and spin in the cave at the end; if it derailed (e.g. preempted
	// into the RTOS) the PC lands in resident firmware (< 0x5000) and the result block is clobbered.
	if finalPC < 0x5000 || finalPC >= 0x7000 {
		t.Fatalf("selftest derailed out of the cave: finalPC=0x%04X (expected the cave spin ~0x5C45)", finalPC)
	}
	result, stage := rb(0xE000), rb(0xE001)
	b0, b1, atr0, updRB := rb(0xE002), rb(0xE003), rb(0xE004), rb(0xE005)
	t.Logf("selftest: result=0x%02X stage=%d main[0]=0x%02X main[1]=0x%02X atr0=0x%02X updRB=0x%02X",
		result, stage, b0, b1, atr0, updRB)
	if sle := m.Devices.SLE4442; sle != nil {
		t.Logf("SLE4442 device commands: %v", sle.Commands)
	}
	if result != 0x00 || stage != 12 {
		t.Fatalf("SLE4442 in-ROM selftest FAILED: result=0x%02X stage=%d (want result 0x00, stage 12)", result, stage)
	}
	if b0 != 0x42 || b1 != 0x99 {
		t.Fatalf("in-ROM READ MAIN mismatch: 0x%02X 0x%02X want 42 99", b0, b1)
	}
	// prepaid adapter: initial units (0xE006), after -30 debit (0xE007), after +50 credit (0xE009)
	pInit, pDebit, pCredit := rb(0xE006), rb(0xE007), rb(0xE009)
	t.Logf("prepaid: value=%d  after debit 30 => %d  after credit 50 => %d", pInit, pDebit, pCredit)
	if pInit != 100 || pDebit != 70 || pCredit != 120 {
		t.Fatalf("prepaid units flow mismatch: got %d/%d/%d want 100/70/120", pInit, pDebit, pCredit)
	}
	// VALUE TRAMPOLINE: the firmware's resident value veneer (0x33E8), repointed to the cave, must now
	// report the SLE4442 balance (120) instead of decoding SLE4406 cells.
	vtramp := rb(0xE00A)
	t.Logf("value trampoline: firmware veneer 0x33E8 returned %d (want 120 = SLE4442 balance)", vtramp)
	if vtramp != 120 {
		t.Fatalf("value trampoline FAILED: veneer returned %d want 120", vtramp)
	}
	// DEBIT TRAMPOLINE: the firmware's resident debit veneer (0x3412), repointed to the cave, must now
	// debit the SLE4442 (120 - 25 = 95) instead of planning an SLE4406 cell burn.
	dtramp := rb(0xE00B)
	t.Logf("debit trampoline: firmware veneer 0x3412 debited the card -> balance %d (want 95 = 120-25)", dtramp)
	if dtramp != 95 {
		t.Fatalf("debit trampoline FAILED: balance after veneer debit = %d want 95", dtramp)
	}
	t.Log("PASS: full SLE4442 prepaid integration in-ROM — driver + adapter + BOTH firmware veneers (value & debit) redirect to the card")

	// STAGE 12 — card-type RECOGNITION: the cave builds a GPM103 record whose serial is READ FROM THE
	// real SLE4442 (main[20..22], the issuer-provisioned identity), seeds the matching NCC Card-table
	// entry + DES key, computes the DES check byte with the firmware's own scard_des_encrypt, then the
	// RG stub far-calls card_type_match_lookup (bank_33:57ac) via the resident veneer 0x3A42. It must
	// ACCEPT (0x01) with all three sub-checks passing — so the firmware recognises the SLE4442 as a
	// full card, with the recognition identity sourced from the card itself (the production read path).
	rec := rb(0xE00C)
	prog := rb(0xE00D)
	des := rb(0xE00E)
	nib := rb(0xE00F)
	pfx := rb(0xE050)
	t.Logf("recognition: full=0x%02X prog=0x%02X | sub-checks DES=0x%02X nibble=0x%02X prefix=0x%02X | finalPC=0x%04X",
		rec, prog, des, nib, pfx, finalPC)
	if prog == 0xDD {
		t.Fatalf("RG never reached (cave_tail wiring)")
	}
	if prog == 0xA1 {
		t.Fatalf("recognition crashed inside the call (prog stuck at 0xA1)")
	}
	if des != 0x01 || nib != 0x01 || pfx != 0x01 {
		t.Fatalf("a recognition sub-check failed: DES=0x%02X nibble=0x%02X prefix=0x%02X (want all 0x01)", des, nib, pfx)
	}
	if rec != 0x01 {
		t.Fatalf("card_type_match_lookup rejected (0x%02X) despite sub-checks passing", rec)
	}
	t.Logf("*** SLE4442 RECOGNISED AS A FULL CARD: card_type_match_lookup ACCEPTED (0x01); DES+nibble+prefix all pass ***")

	// PRODUCTION READ-TRAMPOLINE HOOK: the build repointed card_record_build_to_956e's resident veneer
	// (descriptor @0x33F7) to the cave stub RB. cave_tail then invoked it THROUGH the production veneer
	// 0x33F4 (as the firmware's card session does). RB must have run (0xE052=0xB2) and recognised the
	// SLE4442 at the real record location ram:0x956e (0xE053=0x01) — proving the dispatch, not just the
	// recognition function in isolation.
	rbDone := rb(0xE052)
	rbAccept := rb(0xE053)
	t.Logf("read-trampoline hook (0x33F4 veneer -> RB): done=0x%02X accept=0x%02X", rbDone, rbAccept)
	if rbDone != 0xB2 {
		t.Fatalf("RB (production veneer hook) did not complete: 0xE052=0x%02X (want 0xB2)", rbDone)
	}
	if rbAccept != 0x01 {
		t.Fatalf("RB via the production veneer 0x33F4 did not ACCEPT: 0xE053=0x%02X (want 0x01)", rbAccept)
	}
	t.Logf("*** PRODUCTION READ-TRAMPOLINE PROVEN: repointed veneer 0x33F4 -> cave RB -> record @0x956e -> ACCEPT ***")
	t.Log("FULL-CARD PATH PROVEN IN-ROM: recognition (card_type_match_lookup, incl. via the production veneer hook) + value + debit all drive the SLE4442 via the firmware's own functions")
}
