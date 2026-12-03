package emu

// SLE4442Card models the Infineon SLE4442 protected-memory smart card on the
// synchronous 2-wire card bus — the command-based protocol, distinct from the
// SLE4406 bit-stream card already modelled in cards.go. Bus mapping (matching
// mods/sle4442 and the reconstruction's sle4406.c):
//
//   I/O  bidirectional data   port 0xC0 bit1  (reader drives via the 0xC0 out
//                                              shadow; card drives for its output)
//   CLK  clock                port 0xC1 bit3
//   RST  reset                port 0xC2 bit3
//
// A command is {control, address, data} (3 bytes, LSB-first) framed by START
// (I/O 1->0 while CLK high) and STOP (I/O 0->1 while CLK high). READ commands
// then stream data out LSB-first; write/compare commands are followed by a
// PROCESSING burst (card holds I/O low until the internal write completes).
//
// Opt-in: when m.Devices.SLE4442 is nil the card bus is unchanged (the SLE4406
// model in cards.go runs). This device is the validation target for the
// mods/sle4442 driver.

const sle44ProcClocks = 4 // clocks the card holds I/O low during a write/compare

const (
	sle44Idle = iota // waiting for START / reset
	sle44Cmd         // receiving a 3-byte command
	sle44Out         // streaming data out (read / ATR)
	sle44Proc        // internal write/compare in progress
)

type SLE4442Card struct {
	Present bool     `json:"present"`
	Main    ByteList `json:"main"` // 256-byte main memory
	Sec     [4]byte  `json:"sec"`  // security memory: [0]=error counter, [1..3]=PSC
	ATR     [4]byte  `json:"atr"`

	// live bus state
	mode                    int
	clkPrev, ioPrev, rstPrev bool
	rstClocked              bool

	// command accumulation (LSB-first)
	rxBits, rxByte int
	cmd            []byte

	// data output (flattened LSB-first bit queue)
	outBits []int
	outIdx  int

	// processing
	procClocks int

	// PSC state
	cmpMatch [3]bool // per-byte COMPARE result (addresses 1..3)
	pscOK    bool    // writes authorised

	// debug
	Commands []int    `json:"commands,omitempty"`
	Reads    int      `json:"reads,omitempty"`
}

// NewSLE4442 returns an inserted card with the given 256-byte main image and a
// 3-byte PSC; error counter starts at 0x07 (all attempts), PSC reads back 0xFF.
func NewSLE4442(main []byte, psc [3]byte) *SLE4442Card {
	c := &SLE4442Card{Present: true, ATR: [4]byte{0xA2, 0x13, 0x10, 0x91}}
	c.Main = make(ByteList, 256)
	for i := range c.Main {
		c.Main[i] = 0xFF
	}
	copy(c.Main, main)
	c.Sec = [4]byte{0x07, psc[0], psc[1], psc[2]}
	return c
}

func (c *SLE4442Card) loadOut(data []byte) {
	c.outBits = c.outBits[:0]
	for _, b := range data {
		for i := 0; i < 8; i++ { // LSB-first
			c.outBits = append(c.outBits, int((b>>i)&1))
		}
	}
	c.outIdx = 0
}

func (c *SLE4442Card) allMatch() bool { return c.cmpMatch[0] && c.cmpMatch[1] && c.cmpMatch[2] }

// sle44Miso is the bit the card drives on I/O (0xC0 bit1). Released high except
// while streaming data out, and low during processing until the write finishes.
func sle44Miso(c *SLE4442Card) int {
	if c == nil || !c.Present {
		return 1
	}
	switch c.mode {
	case sle44Out:
		if c.outIdx < len(c.outBits) {
			return c.outBits[c.outIdx]
		}
	case sle44Proc:
		if c.procClocks < sle44ProcClocks {
			return 0 // busy
		}
	}
	return 1
}

// sle44Output taps writes to the card bus ports and advances the protocol FSM.
func sle44Output(m *Machine, port int) {
	c := m.Devices.SLE4442
	if c == nil || !c.Present || m.Board.Family != "mtr2" {
		return
	}
	if port != 0xC0 && port != 0xC1 && port != 0xC2 {
		return
	}
	clk := (int(m.Ports[0xC1]) & 0x08) != 0
	io := (int(m.Ports[0xC0]) & 0x02) != 0 // reader-driven I/O
	rst := (int(m.Ports[0xC2]) & 0x08) != 0

	// RESET: RST pulsed high with one clock, then dropped -> card emits its ATR.
	if rst && !c.rstPrev {
		c.rstClocked = false
	}
	if clk && !c.clkPrev && rst {
		c.rstClocked = true
	}
	if !rst && c.rstPrev && c.rstClocked {
		c.loadOut(c.ATR[:])
		c.mode = sle44Out
		c.pscOK = false
		c.cmpMatch = [3]bool{}
	}

	// START / STOP: an I/O transition while CLK is high.
	if clk {
		if c.ioPrev && !io { // START
			c.mode = sle44Cmd
			c.cmd = nil
			c.rxBits, c.rxByte = 0, 0
		} else if !c.ioPrev && io && c.mode == sle44Cmd { // STOP -> dispatch
			sle44Dispatch(c)
		}
	}

	// Everything advances on the CLK rising edge — after the reader has set its
	// command bit (CMD) or read the card's output bit (OUT). Advancing here (not
	// on the falling edge) avoids the STOP's trailing clock-low eating the first
	// output bit of a READ, since dispatch happens on the STOP itself.
	if clk && !c.clkPrev {
		switch c.mode {
		case sle44Cmd:
			if len(c.cmd) < 3 { // sample until the 3-byte command is in; STOP ends the frame
				if io {
					c.rxByte |= 1 << c.rxBits
				}
				c.rxBits++
				if c.rxBits == 8 {
					c.cmd = append(c.cmd, byte(c.rxByte))
					c.rxByte, c.rxBits = 0, 0
				}
			}
		case sle44Out:
			c.outIdx++
		case sle44Proc:
			c.procClocks++
			if c.procClocks >= sle44ProcClocks {
				c.mode = sle44Idle
			}
		}
	}

	c.clkPrev, c.ioPrev, c.rstPrev = clk, io, rst
}

func sle44Dispatch(c *SLE4442Card) {
	if len(c.cmd) < 3 {
		c.mode = sle44Idle
		return
	}
	cb, ab, db := c.cmd[0], c.cmd[1], c.cmd[2]
	c.Commands = append(c.Commands, int(cb))
	switch cb {
	case 0x30: // READ MAIN MEMORY from `ab` to the end
		if int(ab) < len(c.Main) {
			c.loadOut(c.Main[ab:])
		} else {
			c.loadOut(nil)
		}
		c.Reads++
		c.mode = sle44Out
	case 0x31: // READ SECURITY MEMORY (counter + PSC-as-0xFF)
		sec := [4]byte{c.Sec[0], 0xFF, 0xFF, 0xFF}
		c.loadOut(sec[:])
		c.mode = sle44Out
	case 0x33: // COMPARE VERIFICATION DATA: compare db against stored PSC byte at ab (1..3)
		if ab >= 1 && ab <= 3 {
			c.cmpMatch[ab-1] = db == c.Sec[ab]
		}
		c.mode, c.procClocks = sle44Proc, 0
	case 0x38: // UPDATE MAIN MEMORY at ab = db (needs PSC verified)
		if c.pscOK && int(ab) < len(c.Main) {
			c.Main[ab] = db
		}
		c.mode, c.procClocks = sle44Proc, 0
	case 0x39: // UPDATE SECURITY MEMORY at ab = db
		if ab == 0 {
			if db <= c.Sec[0] {
				c.Sec[0] = db // spend an attempt (clear bits) — always allowed
			} else if c.allMatch() {
				c.Sec[0] = db // restore — only after a correct PSC compare
				c.pscOK = true
			}
		}
		c.mode, c.procClocks = sle44Proc, 0
	default:
		c.mode, c.procClocks = sle44Proc, 0
	}
}
