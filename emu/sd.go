package emu

import "fmt"

// SD-card SPI device on the shared Microwire bit-bang bus (read-only, MTR2).
//
// Models the physical wiring of the SD-provisioning hardware mod: the SD shares
// the EEPROM's bit-bang lines — SCLK = 0x42 bit7, MOSI = 0x41 bit0, MISO = 0x40
// bit3 (the EEPROM DO line) — with its own chip-select on 0x43 bit7 (active-high,
// a free output bit; 0x41 bit7 was rejected — the firmware drives it at boot).
// Only one device drives MISO at a time, gated by its chip-select.
//
// It implements the SPI-mode init handshake (CMD0 / CMD8 / ACMD41 / CMD58) and
// single-block read (CMD17), reporting SDHC (block addressing), backed by a raw
// disk image (a FAT filesystem). This is exactly the command set the firmware's
// sdcard.c drives. The device is opt-in: when m.Devices.SD is nil it has no
// effect, so normal emulation is unchanged.

// SDCard is the emulated SD card. Only Present/Image are persistent inputs; the
// rest is live SPI shift state.
type SDCard struct {
	Present bool     `json:"present"`
	Image   ByteList `json:"image"`

	cs      bool // selected (0x43 bit7 == 1, active-high)
	sckPrev bool // previous SCK level

	rxByte, rxBits int // byte being shifted in (MSB first)
	curTx, oBit    int // byte being shifted out, and which bit (0 = MSB)
	resp           []byte

	cmdBuf []byte
	inCmd  bool

	Trace     []string // debug: bus-write trace during the first transaction
	FirstSel  float64  // debug: CPU cycle when the SD was first selected (cs true)
	Commands  int      // debug: dispatched command count
	LastCmd  int   // debug: last command index
	Reads    int   // debug: CMD17 block reads served
	CmdLog   []int  // debug: sequence of dispatched command indices (capped)
	RxLog    []byte // debug: raw bytes received (capped)
	Blocks   []int  // debug: CMD17 block numbers read (capped)
}

// NewSD returns an inserted SD card backed by img.
func NewSD(img []byte) *SDCard {
	return &SDCard{Present: true, Image: ByteList(img), curTx: 0xFF}
}

// sdMiso is the bit the card currently presents on MISO (0x40 bit3). Idle high
// when the card is not selected.
func sdMiso(s *SDCard) int {
	if s == nil || !s.cs {
		return 1
	}
	return (s.curTx >> (7 - s.oBit)) & 1
}

func sdLoadTx(s *SDCard) {
	if len(s.resp) > 0 {
		s.curTx = int(s.resp[0])
		s.resp = s.resp[1:]
	} else {
		s.curTx = 0xFF
	}
	s.oBit = 0
}

// sdOutput taps writes to the shared bus ports. CS is read from port 0x41 bit7
// (updated before this runs); SCK edges on 0x42 bit7 clock the SPI exchange.
func sdOutput(m *Machine, port int) {
	s := m.Devices.SD
	if s == nil || !s.Present || m.Board.Family != "mtr2" {
		return
	}
	cs := (int(m.Ports[0x43]) & 0x80) != 0 // active-high: SD chip-select = 0x43 bit7 (a free output bit)
	if cs != s.cs {
		s.cs = cs
		if cs && s.FirstSel == 0 {
			s.FirstSel = float64(m.CPU.Cycles)
		}
		if cs { // just selected — reset shift state
			s.rxByte, s.rxBits = 0, 0
			s.curTx, s.oBit = 0xFF, 0
			s.resp, s.cmdBuf, s.inCmd = nil, nil, false
		}
		s.sckPrev = (int(m.Ports[0x42]) & 0x80) != 0
	}
	if s.cs && len(s.Trace) < 42 {
		s.Trace = append(s.Trace, fmt.Sprintf("w%02x(41=%02x,42=%02x)", port, int(m.Ports[0x41]), int(m.Ports[0x42])))
	}
	if !s.cs || port != 0x42 {
		if port == 0x42 {
			s.sckPrev = (int(m.Ports[0x42]) & 0x80) != 0
		}
		return
	}
	sck := (int(m.Ports[0x42]) & 0x80) != 0
	switch {
	case sck && !s.sckPrev: // rising edge — sample MOSI
		mosi := int(m.Ports[0x41]) & 1
		s.rxByte = ((s.rxByte << 1) | mosi) & 0xFF
		s.rxBits++
		if s.rxBits == 8 {
			if len(s.RxLog) < 48 {
				s.RxLog = append(s.RxLog, byte(s.rxByte))
			}
			sdByte(s, s.rxByte)
			s.rxByte, s.rxBits = 0, 0
		}
	case !sck && s.sckPrev: // falling edge — advance output
		s.oBit++
		if s.oBit == 8 {
			sdLoadTx(s)
		}
	}
	s.sckPrev = sck
}

// sdByte feeds one received byte into the 6-byte command accumulator.
func sdByte(s *SDCard, b int) {
	if !s.inCmd {
		if b&0xC0 == 0x40 { // command start token (01xxxxxx)
			s.inCmd = true
			s.cmdBuf = []byte{byte(b)}
		}
		return
	}
	s.cmdBuf = append(s.cmdBuf, byte(b))
	if len(s.cmdBuf) == 6 {
		sdDispatch(s, s.cmdBuf)
		s.inCmd, s.cmdBuf = false, nil
	}
}

func sdDispatch(s *SDCard, cmd []byte) {
	idx := int(cmd[0]) & 0x3F
	arg := uint32(cmd[1])<<24 | uint32(cmd[2])<<16 | uint32(cmd[3])<<8 | uint32(cmd[4])
	s.Commands++
	s.LastCmd = idx
	if len(s.CmdLog) < 48 {
		s.CmdLog = append(s.CmdLog, idx)
	}
	switch idx {
	case 0: // GO_IDLE_STATE -> R1 idle
		s.resp = []byte{0x01}
	case 8: // SEND_IF_COND -> R1 + R7 (echo 0x1AA)
		s.resp = []byte{0x01, 0x00, 0x00, 0x01, 0xAA}
	case 55: // APP_CMD -> R1
		s.resp = []byte{0x01}
	case 41: // ACMD41 -> ready immediately
		s.resp = []byte{0x00}
	case 58: // READ_OCR -> R1 + OCR with CCS (bit30) set => SDHC/block addressing
		s.resp = []byte{0x00, 0xC0, 0xFF, 0x80, 0x00}
	case 16: // SET_BLOCKLEN -> R1 ok
		s.resp = []byte{0x00}
	case 17: // READ_SINGLE_BLOCK (SDHC: arg is a block number)
		s.Reads++
		if len(s.Blocks) < 40 {
			s.Blocks = append(s.Blocks, int(arg))
		}
		off := int(arg) * 512
		out := []byte{0x00, 0xFE} // R1 + data-start token
		sec := make([]byte, 512)
		if off >= 0 && off+512 <= len(s.Image) {
			copy(sec, s.Image[off:off+512])
		}
		out = append(out, sec...)
		out = append(out, 0x00, 0x00) // CRC16 (firmware discards it)
		s.resp = out
	default:
		s.resp = []byte{0x00}
	}
}
