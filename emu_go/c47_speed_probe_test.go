//go:build probe

package cg50emu

// Probe (2026-12-11): how fast C47.g3a runs in the emulator. For each key of C47_KEYS (as in
// TestC47) it reports the instructions the CPU executed (not slept) to handle the key, the
// emulated time that is at the phone's time base, and the host time it took.
//   C47_G3A, CG50_FLASH, CG50_STATE as TestC47; C47_IPS the time base (default 45 M);
//   C47_PROF=<file> writes a CPU profile of the key handling;
//   C47_HIST=1 samples the PC (every 997 instructions) into $TMPDIR/C47_HIST.txt (symbolize
//   with sh-elf-addr2line -f -e build-cg/c47);
//   C47_LCDLOG=N logs the LCD window and DMA pushes of the last N keys, and with
//   C47_VCHK=<VRAM address, e.g. ac0f00a0 = gint_vram> the rows where the panel differs from
//   the VRAM before each push (after a push only rows written straight to the panel differ);
//   C47_LAUNCHLOG=1 logs CPU writes to the panel's top 24 rows while C47 starts;
//   C47_DUMP=addr,len saves add-in memory to $TMPDIR/C47_DUMP.bin; the last line hashes the
//   machine (registers, cycles, DRAM, frame) to compare two emulator builds.
//   go -C emu_go test -tags probe -run TestC47Speed -count=1 -v .

import (
	"crypto/sha256"
	"fmt"
	"os"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

func TestC47Speed(t *testing.T) {
	g3a, err := os.ReadFile(envOr("C47_G3A", "../../c47-cg/C47.g3a"))
	if err != nil {
		t.Skip("no C47.g3a: ", err)
	}
	flash, err := os.ReadFile(envOr("CG50_FLASH", "../os/flash_dump/flash_full_32mb.bin"))
	if err != nil {
		t.Skip("no 32 MB flash image")
	}
	st, err := os.ReadFile(envOr("CG50_STATE", "../os/flash_dump/cg50_state_32mb.bin"))
	if err != nil {
		t.Skip("no 32 MB save-state")
	}
	ips := uint64(45_000_000)
	fmt.Sscanf(os.Getenv("C47_IPS"), "%d", &ips)
	e := NewEmulator(flash)
	if err := e.Resume(st); err != nil {
		t.Fatal(err)
	}
	e.SetInstrPerSecond(ips)
	e.Step(20_000_000)
	s := &rcSession{t, e}
	if err := e.InstallAddin("C47.g3a", g3a); err != nil {
		t.Fatal(err)
	}
	e.Step(20_000_000)
	if os.Getenv("C47_LAUNCHLOG") != "" { // GRAM writes to rows 0..23 outside DMA pushes
		var last uint64
		e.mem.mmioHook = func(va, size, val uint32) {
			if va&0x1FFFFFFF >= 0x14000000 && va&0x1FFFFFFF < 0x14020000 && e.mmio.lcd.rs() && e.mmio.lcd.idx == 0x202 {
				if l := e.mmio.lcd; l.v < 24 && e.cpu.cycles-last > 100000 {
					fmt.Printf("  CPU GRAM write at h=%d v=%d val=%04x pc=%08x pr=%08x cycles=%d mmu=%v\n", l.h, l.v, val, e.cpu.pc, e.cpu.pr, e.cpu.cycles, e.mem.mmuAt)
					last = e.cpu.cycles
				}
			}
		}
	}
	c47Launch(s)
	e.mem.mmioHook = nil
	e.Step(int(ips)) // settle

	if p := os.Getenv("C47_PROF"); p != "" {
		f, _ := os.Create(p)
		pprof.StartCPUProfile(f)
		defer pprof.StopCPUProfile()
	}
	// C47_HIST=1: sample the PC every 997 instructions the CPU executes (C47_HIST.txt in $TMPDIR)
	hist := map[uint32]int{}
	run := func(n int) { e.Step(n) }
	if os.Getenv("C47_HIST") != "" {
		run = func(n int) {
			end := e.cpu.cycles + uint64(n)
			for e.cpu.cycles < end {
				e.Step(int(min(997, end-e.cpu.cycles)))
				if !e.cpu.sleeping {
					hist[e.cpu.pc]++
				}
			}
		}
		defer func() {
			f, _ := os.Create(os.TempDir() + "/C47_HIST.txt")
			for pc, n := range hist {
				fmt.Fprintf(f, "%08x %d\n", pc, n)
			}
			f.Close()
		}()
	}
	// C47_LCDLOG=N: log LCD register writes and LCD DMA starts during the last N keys
	lcdLog := 0
	fmt.Sscanf(os.Getenv("C47_LCDLOG"), "%d", &lcdLog)
	logLCD := func() {
		e.mem.mmioHook = func(va, size, val uint32) {
			switch {
			case va&0x1FFFFFFF >= 0x14000000 && va&0x1FFFFFFF < 0x14020000:
				l := e.mmio.lcd
				if !l.rs() {
					fmt.Printf("  LCD idx %03x\n", val)
				} else if l.idx != 0x202 {
					fmt.Printf("  LCD R%03x = %04x\n", l.idx, val)
				}
			case va >= 0xFE008020 && va < 0xFE008090 && va&0xF == 0xC && val&1 != 0:
				o := va &^ 0xF
				var vram uint32 // C47_VCHK=<gint_vram's value>: the panel against the VRAM, before this push
				if n, _ := fmt.Sscanf(os.Getenv("C47_VCHK"), "%x", &vram); n == 1 {
					var bad []int
					for y := 0; y < 224; y++ {
						for x := 0; x < 396; x++ {
							if uint16(e.mem.Read(vram+uint32(y*792+2*x), 2)) != e.mmio.lcd.gram[y*396+395-x] {
								bad = append(bad, y)
								break
							}
						}
					}
					fmt.Printf("  panel != VRAM in rows %v (pc %08x pr %08x)\n", bad, e.cpu.pc, e.cpu.pr)
				}
				fmt.Printf("  DMA ch@%x CHCR %08x SAR %08x DAR %08x TCR %d\n", o&0xFF, val,
					e.mem.Read(o, 4), e.mem.Read(o+4, 4), e.mem.Read(o+8, 4))
			}
		}
	}
	var totBusy uint64
	var totHost time.Duration
	keys := envOr("C47_KEYS", "1,2,3,4,5,EXE,7,/,2,EXE,3,0,0,0,^")
	for ki, k := range strings.Split(keys, ",") {
		if lcdLog > 0 && ki == len(strings.Split(keys, ","))-lcdLog {
			logLCD()
		}
		rc, ok := c47Keys[k]
		if !ok {
			t.Fatalf("unknown key %q", k)
		}
		b0, x0 := e.cpu.cycles-e.cpu.idle, e.cpu.excCnt
		t0 := time.Now()
		e.KeyDown(rc[0], rc[1])
		run(int(ips / 10)) // 0.1 s held
		e.KeyUp(rc[0], rc[1])
		// run until 0.2 s of emulated time passes with the CPU nearly idle (< 2 % busy)
		quiet, span := 0, int(ips/100)
		for n := 0; quiet < 20 && n < 6000; n++ {
			bb := e.cpu.cycles - e.cpu.idle
			run(span)
			if (e.cpu.cycles-e.cpu.idle)-bb < uint64(span/50) {
				quiet++
			} else {
				quiet = 0
			}
		}
		host := time.Since(t0)
		busy := e.cpu.cycles - e.cpu.idle - b0
		totBusy += busy
		totHost += host
		fmt.Printf("key %-5s busy %8.2f M instr = %6.3f s at %d M/s; host %6.3f s (%.1f M busy instr/s); %d exceptions\n",
			k, float64(busy)/1e6, float64(busy)/float64(ips), ips/1_000_000, host.Seconds(),
			float64(busy)/1e6/host.Seconds(), e.cpu.excCnt-x0)
		if f := e.Fault(); f != "" {
			t.Fatal(f)
		}
	}
	b0, t0 := e.cpu.cycles-e.cpu.idle, time.Now()
	e.Step(int(ips))
	e.mem.mmioHook = nil
	fmt.Printf("IDLE 1 s: %.2f M instr busy, host %.3f s\n", float64(e.cpu.cycles-e.cpu.idle-b0)/1e6, time.Since(t0).Seconds())
	fmt.Printf("TOTAL busy %.2f M instr = %.3f s emulated; host %.3f s\n",
		float64(totBusy)/1e6, float64(totBusy)/float64(ips), totHost.Seconds())
	c47Panel(t, e, "c47speed")
	// C47_DUMP=addr,len: bytes of the add-in's memory (virtual) into $TMPDIR/C47_DUMP.bin
	var da, dl uint32
	if n, _ := fmt.Sscanf(os.Getenv("C47_DUMP"), "%x,%d", &da, &dl); n == 2 {
		b := make([]byte, dl)
		for i := range b {
			b[i] = byte(e.mem.Read(da+uint32(i), 1))
		}
		os.WriteFile(os.TempDir()+"/C47_DUMP.bin", b, 0o644)
	}
	frame := make([]byte, fbBytes)
	e.FramebufferRGB565(frame)
	fmt.Printf("STATE regs %x cycles %d idle %d exc %d dram %x frame %x\n", e.cpu.snapshotRegs(),
		e.cpu.cycles, e.cpu.idle, e.cpu.excCnt, sha256.Sum256(e.mem.dram), sha256.Sum256(frame))
}
