package emu

import (
	"math"
	"os"
	"testing"
)

const (
	sdROMPath = "/home/clank/src/Millennium_Mods/mods/sd-provisioning/build/FW_2.11_NKA1X02_SDprov_1mb.bin"
	sdImgPath = "/home/clank/src/Millennium_Mods/mods/sd-provisioning/build/test_sd.img"
)

// bootPatched loads the SD-patched ROM, cold-resets (EEPROM all-0xFF = invalid
// config, so provisioning fires), optionally inserts the SD card, runs until the
// provisioning hook (stub9 @ 0x1C3D) fires, then runs on to let config_load
// finish. Returns whether the hook fired and config_image.sig2.
func bootPatched(t *testing.T, withSD bool) (hookFired bool, sig2 int) {
	t.Helper()
	rom, err := os.ReadFile(sdROMPath)
	if err != nil {
		t.Skip("patched ROM not found: " + err.Error())
	}
	m := NewMachine("mtr2")
	if err := m.Load(rom, sdROMPath, nil, "mtr2"); err != nil {
		t.Fatal(err)
	}
	if withSD {
		img, err := os.ReadFile(sdImgPath)
		if err != nil {
			t.Skip("FAT image not found: " + err.Error())
		}
		m.Devices.SD = NewSD(img)
	}
	// Breakpoint at the provisioning hook (stub9, common0). It is executed only
	// when config_load jumps to it, so a hit means the hook fired.
	m.Breakpoints = []Breakpoint{{Space: "logical", Address: 0x1C3D}}
	res, err := m.Run(RunOptions{Instructions: math.MaxInt64, Cycles: 150_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fault != nil {
		t.Fatalf("boot fault before hook: %s @ pc=0x%X phys=0x%X", res.Fault.Message, res.Fault.PC, res.Fault.Physical)
	}
	hookFired = res.Reason == "breakpoint"
	t.Logf("boot run: reason=%s cycles=%d hookFired=%v", res.Reason, res.Cycles, hookFired)
	if hookFired {
		// Let the cave (sd_provision_try) + config_load finish, then continue the boot.
		m.Breakpoints = nil
		res2, err := m.Run(RunOptions{Instructions: math.MaxInt64, Cycles: 80_000_000})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("res2: reason=%s cycles=%d", res2.Reason, res2.Cycles)
		// A fault is tolerated here: when the terminal stays OUT of service (no/invalid card), the
		// stock out-of-service boot continuation runs on into firmware the emulator doesn't fully
		// model and traps (illegal ED opcode ~0x86EA). That path is NOT the SD cave; the provisioning
		// decision (config_image.sig2) is already settled by the time it is reached. The provisioned
		// (in-service) path does not hit it. So we record the fault but let the sig2 assertion judge.
		if res2.Fault != nil {
			t.Logf("post-hook fault (tolerated; OOS boot continuation, not the SD cave): %s @ pc=0x%X phys=0x%X",
				res2.Fault.Message, res2.Fault.PC, res2.Fault.Physical)
		}
	}
	phys := m.Physical(0x9724) // config_image.sig2 (@0x970c + 0x18)
	sig2 = m.ReadPhysical(phys) | m.ReadPhysical(phys+1)<<8
	t.Logf("config_image.sig2 @0x9724 (phys 0x%X) = 0x%04X", phys, sig2)
	if sd := m.Devices.SD; sd != nil {
		t.Logf("SD device: commands=%d lastCmd=%d reads=%d blocks=%v", sd.Commands, sd.LastCmd, sd.Reads, sd.Blocks)
		t.Logf("SD cmdlog: %v  firstSel=%.0f", sd.CmdLog, sd.FirstSel)
	}
	return hookFired, sig2
}

// TestSDProvisioningBoot: with a valid MILLENNI.CFG on the card, config_load's
// hook should provision from SD and drive the terminal in service (sig2=0x1F2E).
func TestSDProvisioningBoot(t *testing.T) {
	hook, sig2 := bootPatched(t, true)
	if !hook {
		t.Fatal("SD-provisioning hook (0x1C3D) never fired")
	}
	if sig2 != 0x1F2E {
		t.Fatalf("SD provisioning did not set the in-service signature: sig2=0x%04X want 0x1F2E", sig2)
	}
	t.Log("PASS: SD provisioning carried the terminal in service (sig2=0x1F2E)")
}

// TestSDNoCardBoot (control): with no card, the hook must be non-destructive —
// sd_init fails fast and config_load falls through to the stock path, leaving
// the terminal NOT in service (NCC path intact).
func TestSDNoCardBoot(t *testing.T) {
	hook, sig2 := bootPatched(t, false)
	t.Logf("no-card: hookFired=%v sig2=0x%04X", hook, sig2)
	if sig2 == 0x1F2E {
		t.Fatal("no-card boot went in service — SD path is not gated on a present card")
	}
	t.Log("PASS: no card => terminal stays out of service (stock/NCC path intact)")
}