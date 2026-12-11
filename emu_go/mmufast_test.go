package cg50emu

import (
	"math/rand"
	"testing"
)

// The fast paths for add-ins (2026-12-11): ccn.xlate (a translation cache in front of
// translate) and CPU.runMMU (one recover per run of instructions, no register save for
// register-only opcodes, direct instruction fetch). The scheduled-vs-exact test
// (schedule_test.go) compares runMMU with stepMMU on a whole session; these check the parts.

// TestRegOnlyOpsTouchNoMemory: every opcode in regOnly runs without any memory access and
// without executing a delay slot. With the MMU on, an empty UTLB and every register (PC and
// GBR too) pointing into P0, any access or slot fetch would take an mmuFault.
func TestRegOnlyOpsTouchNoMemory(t *testing.T) {
	mmio := NewMMIOBus()
	mem := NewMemory([]byte{}, mmio)
	c := NewCPU(mem)
	mmio.ccn.setAT(true)
	n := 0
	for op := uint32(0); op < 1<<16; op++ {
		if regOnly[op>>6]>>(op&63)&1 == 0 {
			continue
		}
		n++
		for _, sr := range []uint32{0x00000000, srMD | 0x000000F0} {
			for i := range c.r {
				c.r[i] = 0x00010000 + uint32(i)*0x100
			}
			c.rbank1 = [8]uint32{0x20000, 0x20100, 0x20200, 0x20300, 0x20400, 0x20500, 0x20600, 0x20700}
			c.sr, c.gbr, c.pc, c.pr = sr, 0x00030000, 0x00040000, 0x00050000
			c.vbr, c.ssr, c.spc = 0x00060000, 0, 0x00070000
			func() {
				defer func() {
					if x := recover(); x != nil {
						t.Fatalf("op %04x: %v", op, x)
					}
				}()
				c.pc += 2
				c.execute(op)
			}()
			if c.inSlot {
				t.Fatalf("op %04x left a delay slot open", op)
			}
		}
	}
	if n < 20000 {
		t.Fatalf("only %d register-only opcodes", n)
	}
	t.Logf("%d register-only opcodes", n)
}

// TestXlateMatchesTranslate: random UTLB contents (all page sizes, protections, dirty bits,
// shared/ASID entries, overlapping entries), random register writes, ldtlb and array writes
// between random accesses: xlate (with its cache) and translate on a twin with no cache give
// the same address or the same fault, and leave the same `last`.
func TestXlateMatchesTranslate(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	mk := func() *ccn { return NewMMIOBus().ccn }
	a, b := mk(), mk() // a: xlate; b: translate only
	arrA, arrB := &utlbArrays{c: a}, &utlbArrays{c: b}
	vpns := []uint32{0x00300000, 0x00301000, 0x00310000, 0x08100000, 0x08110000, 0x00000000, 0xC0000000}
	randVA := func() uint32 {
		return vpns[rng.Intn(len(vpns))] + uint32(rng.Intn(0x30000))&^1
	}
	do := func(c *ccn, va uint32, write, md, cached bool) (pa uint32, f *mmuFault) {
		defer func() {
			if x := recover(); x != nil {
				ff := x.(mmuFault)
				f = &ff
			}
		}()
		if cached {
			return c.xlate(va, write, md), nil
		}
		return c.translate(va, write, md), nil
	}
	for step := 0; step < 400000; step++ {
		switch r := rng.Intn(100); {
		case r < 3: // ldtlb of a random entry
			pteh := vpns[rng.Intn(len(vpns))] + uint32(rng.Intn(4))<<12 | uint32(rng.Intn(3))
			ptel := uint32(0x0C000000+rng.Intn(0x100)<<12) | uint32(rng.Intn(0x200)) | 0x100*uint32(rng.Intn(8)/7^1)
			mmucr := uint32(rng.Intn(64))<<10 | uint32(rng.Intn(2))<<8 | 1
			for _, c := range []*ccn{a, b} {
				if step%2 == 0 { // through the registers (each write drops the cache)
					c.write(0xFF000000+ccnMMUCR, 4, mmucr)
					c.write(0xFF000000+ccnPTEH, 4, pteh)
					c.write(0xFF000000+ccnPTEL, 4, ptel)
				} else { // straight into the map: only ldtlb itself can drop the cache
					c.regs[ccnPTEH], c.regs[ccnPTEL] = c.regs[ccnPTEH]&0xFF|pteh&^0xFF, ptel
					c.regs[ccnMMUCR] = c.regs[ccnMMUCR]&^0xFC00 | mmucr&0xFC00
				}
				c.ldtlb()
			}
		case r < 4: // a new ASID
			pteh := uint32(rng.Intn(3))
			a.write(0xFF000000+ccnPTEH, 4, pteh)
			b.write(0xFF000000+ccnPTEH, 4, pteh)
		case r < 5: // a memory-mapped array write (address array, associative or not)
			va := 0xF6000000 | uint32(rng.Intn(64))<<8 | uint32(rng.Intn(2))<<7
			val := vpns[rng.Intn(len(vpns))] | uint32(rng.Intn(4))<<8 | uint32(rng.Intn(3))
			arrA.write(va, 4, val)
			arrB.write(va, 4, val)
		default:
			va, write, md := randVA(), rng.Intn(4) == 0, rng.Intn(3) == 0
			pa1, f1 := do(a, va, write, md, true)
			pa2, f2 := do(b, va, write, md, false)
			if (f1 == nil) != (f2 == nil) || f1 != nil && *f1 != *f2 || pa1 != pa2 || a.last != b.last {
				t.Fatalf("step %d va %08x w=%v md=%v: xlate %08x %v last %d, translate %08x %v last %d",
					step, va, write, md, pa1, f1, a.last, pa2, f2, b.last)
			}
		}
	}
}
