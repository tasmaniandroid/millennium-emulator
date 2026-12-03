package emu

import (
	"math"
	"os"
	"testing"
)

const stockMTR2ROM = "/home/clank/src/millennium-mtr-re/fixtures/nka1x02_combined_1mb.bin"

// TestSLE4442InsertDetect inserts an SLE4442 through the card device action and checks the
// stock firmware's card sensors (Status1 bits 1..2, CP/CFS) go partial -> seated, like a smart image,
// and clear again on remove.
func TestSLE4442InsertDetect(t *testing.T) {
	rom, err := os.ReadFile(stockMTR2ROM)
	if err != nil {
		t.Skip("stock ROM not found: " + err.Error())
	}
	m := NewMachine("mtr2")
	if err := m.Load(rom, stockMTR2ROM, nil, "mtr2"); err != nil {
		t.Fatal(err)
	}
	run := func(cycles int64) {
		if _, err := m.Run(RunOptions{Instructions: math.MaxInt64, Cycles: cycles}); err != nil {
			t.Fatal(err)
		}
	}
	sensors := func() int { return m.Input(m.Board.Status1) & 6 }
	run(20_000_000)
	if s := sensors(); s != 0 {
		t.Fatalf("empty reader sensors = %d, want 0", s)
	}
	data := map[string]any{"action": "insert", "kind": "sle4442", "hex": "4299", "psc": "112233"}
	if err := ValidateCard(data); err != nil {
		t.Fatal(err)
	}
	if err := CardEvent(m, data); err != nil {
		t.Fatal(err)
	}
	c := m.Devices.SLE4442
	if c == nil || !c.Present || len(c.Main) != 256 || c.Main[0] != 0x42 || c.Main[2] != 0xFF || c.Sec[1] != 0x11 {
		t.Fatalf("bad SLE4442 state: %+v", c)
	}
	if s := sensors(); s != 2 {
		t.Fatalf("just inserted: sensors = %d, want 2 (partial)", s)
	}
	run(30_000_000)
	if s := sensors(); s != 6 {
		t.Fatalf("after settle: sensors = %d, want 6 (seated)", s)
	}
	if err := CardEvent(m, map[string]any{"action": "remove"}); err != nil {
		t.Fatal(err)
	}
	if m.Devices.SLE4442.Present {
		t.Fatal("SLE4442 still present after remove")
	}
	run(30_000_000)
	if s := sensors(); s != 0 {
		t.Fatalf("after remove: sensors = %d, want 0", s)
	}
}
