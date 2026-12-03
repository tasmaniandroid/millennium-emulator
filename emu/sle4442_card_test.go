package emu

import "testing"

// sleH drives the SLE4442 card bus exactly as mods/sle4442/src/sle4442.c does,
// so this test validates both the emulator device model AND the driver's
// protocol logic (they mirror each other). It bit-bangs 0xC0/0xC1/0xC2 through
// m.Output and reads the card's I/O on m.Input(0xC0) bit1.
type sleH struct {
	m          *Machine
	c0, c1, c2 int
}

func newSleH(m *Machine) *sleH {
	h := &sleH{m: m, c0: 0x02} // idle: I/O released high, CLK low, RST low
	h.m.Output(0xC0, h.c0)
	h.m.Output(0xC1, h.c1)
	h.m.Output(0xC2, h.c2)
	return h
}

func (h *sleH) clkHigh() { h.c1 |= 0x08; h.m.Output(0xC1, h.c1) }
func (h *sleH) clkLow()  { h.c1 &^= 0x08; h.m.Output(0xC1, h.c1) }
func (h *sleH) ioDrive(bit int) {
	if bit != 0 {
		h.c0 |= 0x02
	} else {
		h.c0 &^= 0x02
	}
	h.m.Output(0xC0, h.c0)
}
func (h *sleH) ioRelease() { h.c0 |= 0x02; h.m.Output(0xC0, h.c0) }
func (h *sleH) ioRead() int {
	if h.m.Input(0xC0)&0x02 != 0 {
		return 1
	}
	return 0
}
func (h *sleH) rst(level int) {
	if level != 0 {
		h.c2 |= 0x08
	} else {
		h.c2 &^= 0x08
	}
	h.m.Output(0xC2, h.c2)
}

func (h *sleH) start() { h.ioDrive(1); h.clkHigh(); h.ioDrive(0); h.clkLow() }
func (h *sleH) stop()  { h.ioDrive(0); h.clkHigh(); h.ioDrive(1); h.clkLow() }

func (h *sleH) sendByte(b int) {
	for i := 0; i < 8; i++ {
		h.ioDrive(b & 1)
		h.clkHigh()
		h.clkLow()
		b >>= 1
	}
}
func (h *sleH) readByte() byte {
	h.ioRelease()
	b := 0
	for i := 0; i < 8; i++ {
		if h.ioRead() != 0 {
			b |= 1 << i
		}
		h.clkHigh()
		h.clkLow()
	}
	return byte(b)
}
func (h *sleH) cmd(cb, ab, db int) { h.start(); h.sendByte(cb); h.sendByte(ab); h.sendByte(db); h.stop() }
func (h *sleH) proc() {
	h.ioRelease()
	for n := 0; n < 160; n++ {
		h.clkHigh()
		h.clkLow()
		if h.ioRead() != 0 {
			break
		}
	}
}

func (h *sleH) reset() [4]byte {
	h.clkLow()
	h.rst(1)
	h.clkHigh()
	h.clkLow()
	h.rst(0)
	var atr [4]byte
	for i := range atr {
		atr[i] = h.readByte()
	}
	return atr
}
func (h *sleH) readMain(addr int, buf []byte) {
	h.cmd(0x30, addr, 0)
	for i := range buf {
		buf[i] = h.readByte()
	}
}
func (h *sleH) readSecurity() [4]byte {
	h.cmd(0x31, 0, 0)
	var s [4]byte
	for i := range s {
		s[i] = h.readByte()
	}
	return s
}
func (h *sleH) verifyPSC(psc [3]byte) bool {
	s := h.readSecurity()
	ctr := int(s[0])
	if ctr == 0 {
		return false
	}
	h.cmd(0x39, 0, ctr&(ctr-1)) // spend an attempt
	h.proc()
	h.cmd(0x33, 1, int(psc[0]))
	h.proc()
	h.cmd(0x33, 2, int(psc[1]))
	h.proc()
	h.cmd(0x33, 3, int(psc[2]))
	h.proc()
	h.cmd(0x39, 0, 0x07) // restore the counter (only sticks on a correct PSC)
	h.proc()
	return h.readSecurity()[0] == 0x07
}
func (h *sleH) updateMain(addr, data int) {
	h.cmd(0x38, addr, data)
	h.proc()
}

func TestSLE4442Protocol(t *testing.T) {
	m := NewMachine("mtr2")
	psc := [3]byte{0x11, 0x22, 0x33}
	main := make([]byte, 256)
	main[0], main[1], main[0x10] = 0x42, 0x99, 0x00
	m.Devices.SLE4442 = NewSLE4442(main, psc)
	h := newSleH(m)

	atr := h.reset()
	t.Logf("ATR: % X", atr)
	if atr == ([4]byte{0xFF, 0xFF, 0xFF, 0xFF}) || atr == ([4]byte{0, 0, 0, 0}) {
		t.Fatalf("reset: implausible ATR % X", atr)
	}

	var buf [4]byte
	h.readMain(0, buf[:])
	t.Logf("main[0..3] = % X", buf)
	if buf[0] != 0x42 || buf[1] != 0x99 {
		t.Fatalf("READ MAIN mismatch: got % X want 42 99 ..", buf)
	}

	if !h.verifyPSC(psc) {
		t.Fatal("VERIFY PSC with the correct code should succeed")
	}
	t.Log("PASS: correct PSC accepted (counter restored to 0x07)")

	h.updateMain(0x10, 0x55)
	var rb [1]byte
	h.readMain(0x10, rb[:])
	if rb[0] != 0x55 {
		t.Fatalf("UPDATE MAIN read-back = %02X want 55", rb[0])
	}
	t.Log("PASS: PSC-gated UPDATE MAIN wrote + verified")

	if h.verifyPSC([3]byte{0x00, 0x00, 0x00}) {
		t.Fatal("VERIFY PSC with a wrong code must fail")
	}
	t.Log("PASS: wrong PSC rejected")
	t.Logf("SLE4442 device commands dispatched: %v", m.Devices.SLE4442.Commands)
}
