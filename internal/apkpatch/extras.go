package apkpatch

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
)

// A small ARM64 encoder for the v1.23.0 extras (its output was checked against capstone when the Python
// version was written; TestMatchesPython compares the whole library with tools/patch_client.py's).

func imm(v, bits int, what string) uint32 {
	if v < 0 || v >= 1<<bits {
		panic(errf("arm64: %s %#x out of range", what, v))
	}
	return uint32(v)
}

func aMovzW(rd, v int) uint32 { return 0x52800000 | imm(v, 16, "movz")<<5 | uint32(rd) }
func aMovWzr(rd int) uint32   { return 0x2A1F03E0 | uint32(rd) }
func aMovX(rd, rm int) uint32 { return 0xAA0003E0 | uint32(rm)<<16 | uint32(rd) }
func aLdrX(rt, rn, off int) uint32 {
	return 0xF9400000 | imm(off/8, 12, "ldr")<<10 | uint32(rn)<<5 | uint32(rt)
}
func aStrX(rt, rn, off int) uint32 {
	return 0xF9000000 | imm(off/8, 12, "str")<<10 | uint32(rn)<<5 | uint32(rt)
}
func aStrW(rt, rn, off int) uint32 {
	return 0xB9000000 | imm(off/4, 12, "str")<<10 | uint32(rn)<<5 | uint32(rt)
}
func aStrXPre(rt, rn, off int) uint32 {
	return 0xF8000C00 | imm(off, 8, "str pre")<<12 | uint32(rn)<<5 | uint32(rt)
}

func aBranch(pc, target int, link bool) uint32 {
	d := (target - pc) >> 2
	if d < -(1<<25) || d >= 1<<25 {
		panic(errf("arm64: branch out of range"))
	}
	op := uint32(0x14000000)
	if link {
		op = 0x94000000
	}
	return op | uint32(d)&0x3FFFFFF
}

func aAdrp(pc, rd, target int) uint32 {
	d := (target >> 12) - (pc >> 12)
	return 0x90000000 | uint32(d&3)<<29 | uint32((d>>2)&0x7FFFF)<<5 | uint32(rd)
}

// v1.23.0 functions and data (Il2CppDumper names; notes/protocol.md, "Client patches needed", 7-10).
const (
	concatFn           = 0x18BE130 // System.String.Concat(string, string)
	objectNew          = 0x92D5B4  // il2cpp_codegen_object_new(Il2CppClass*)
	writeBarrier       = 0x92D47C  // il2cpp_codegen_write_barrier(void**, void*)
	menuDataCtor       = 0x9F1678  // HeaderMenuPopupTask.MenuData..ctor(uiStr, buttonType, icon, lockIcon, transition, id, option, optionParam, se)
	cctorArrayLen      = 0xCC6D9C  // HeaderMenuPopupTask..cctor: mov w1, #0xb (new MenuData[11])
	cctorHook          = 0xCC74C4  // after entry 10 (help) is stored: ldr x8, [x21]
	cave               = 0x28F2450 // zero padding between the R-X and RW PT_LOAD segments (file offset = vaddr)
	titleLinkage       = 0x1E1EFC0 // TitleMainView.initialize: setButtonGameObjectActive(AccountLinkage, false)
	tutorialBattle     = 0x1E032C8 // TutorialBattleScene.updateFrame, TutorialQuestStartInit: bl initTutorialBattle
	tutorialBattleExit = 0x1E032D4 // same function: restore the frame, tail-call changeNextTutorialScene (scene 44)
	tutorialDoneEvent  = 0x1D9CEBC // UITutorialManager.updateFrame: completed reloaded == 10000 -> AppsFlyer event
	notTapEnable       = 0x1D9D704 // UITutorialManager.setStepChangeNotTapTutorialUIMaskViewEnable(bool)
	appsflyerTutorial  = 0x1F5506C // AppsFlyerUtility.sendTutorialTrackEvent(step, bool)
	tutorialCreateOld  = 0x1D9BBD4 // UITutorialManager.createTask: the singleton exists (x8): class-init check, return it
	tutorialCreateRet  = 0x1D9BC94 // same function: epilogue, returns x8
	tutorialInitialize = 0x1D9C834 // UITutorialManager.initialize (reloads OwnerRecordUserData, now = completed)
	isDmmEnv           = 0xFB3010  // PlatformTypeExtensions.isDmmEnvironment(PlatformType)
	transferIssueDmm   = 0x1DFF82C // TransferCodeIssueTask.initialize: bl isDmmEnvironment(current platform)
	transferVerifyDmm  = 0x1DFFF2C // TransferCodeVerifyTask.initialize: same
)

var (
	strMenuMHelp    = [2]int{0x2A97000, 0xF18} // GOT slot of '/menu_m_help' (initialized by the .cctor's prologue)
	strMenuMProfile = [2]int{0x2AA0000, 0xE20} // '/menu_m_profile'
)

type asm struct {
	base  int
	words []uint32
}

func (a *asm) pc() int       { return a.base + 4*len(a.words) }
func (a *asm) emit(w uint32) { a.words = append(a.words, w) }
func (a *asm) bytes() []byte {
	b := make([]byte, 4*len(a.words))
	for i, w := range a.words {
		binary.LittleEndian.PutUint32(b[4*i:], w)
	}
	return b
}

// menuCave is run at the end of HeaderMenuPopupTask's static constructor: two more MenuData in the
// (now 13-long) s_MenuDataArray. Registers at cctorHook: x19 the array, x23/x24 the
// UIMenuHeaderFilePathUtility / MenuData type-info slots, x21 HeaderMenuPopupTask's (kept); x20, x22 free.
func menuCave() []byte {
	a := &asm{base: cave}
	entry := func(lit [2]int, uiStr, transition, target, option, index int) {
		a.emit(aAdrp(a.pc(), 22, lit[0]))
		a.emit(aLdrX(22, 22, lit[1]))
		a.emit(aLdrX(8, 23, 0))   // UIMenuHeaderFilePathUtility class
		a.emit(aLdrX(1, 22, 0))   // the literal
		a.emit(aMovX(2, 31))      // mov x2, xzr
		a.emit(aLdrX(8, 8, 0xB8)) // static fields
		a.emit(aLdrX(0, 8, 0x8))  // ASSET_DATA_BASE_PATH
		a.emit(aBranch(a.pc(), concatFn, true))
		a.emit(aMovX(22, 0)) // x22 = icon path
		a.emit(aLdrX(0, 24, 0))
		a.emit(aBranch(a.pc(), objectNew, true))
		a.emit(aMovX(20, 0))
		a.emit(aMovzW(8, 0x2AF9))   // click SE, as every entry
		a.emit(aStrX(31, 31, 0x10)) // method info
		a.emit(aStrW(8, 31, 8))     // SE
		a.emit(aStrX(31, 31, 0))    // optionParam
		a.emit(aMovzW(1, uiStr))
		a.emit(aMovzW(2, 1)) // ButtonType.MButton
		a.emit(aMovX(3, 22))
		a.emit(aMovX(4, 31)) // no lock icon
		if transition != 0 {
			a.emit(aMovzW(5, transition))
		} else {
			a.emit(aMovWzr(5))
		}
		a.emit(aMovzW(6, target))
		if option != 0 {
			a.emit(aMovzW(7, option))
		} else {
			a.emit(aMovWzr(7))
		}
		a.emit(aBranch(a.pc(), menuDataCtor, true))
		a.emit(aMovX(0, 19))
		a.emit(aStrXPre(20, 0, 0x20+8*index))
		a.emit(aMovX(1, 20))
		a.emit(aBranch(a.pc(), writeBarrier, true))
	}
	// 11: transfer code issue (HEADER_MENU_PASSING_CODE 174, TransitionType.Popup, PopupId.PassingCode).
	entry(strMenuMHelp, 174, 1, 1, 0, 11)
	// 12: back to the title (BUTTON_CAPTION_TO_TITLE 47, TransitionType.Scene, SceneId.Title, mode 1).
	entry(strMenuMProfile, 47, 0, 2, 1, 12)
	a.emit(aLdrX(8, 21, 0)) // the instruction cctorHook replaced
	a.emit(aBranch(a.pc(), cctorHook+4, false))
	return a.bytes()
}

func w32(ws ...uint32) []byte {
	b := make([]byte, 4*len(ws))
	for i, w := range ws {
		binary.LittleEndian.PutUint32(b[4*i:], w)
	}
	return b
}

// libExtras1230: the title transfer button, transfer codes over HTTP, two header menu entries, the
// tutorial fixes, and (only with skipBattles) the prologue without its two training battles.
func libExtras1230(b []byte, skipBattles bool) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*Error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	put := func(off int, old, new []byte, what string) {
		if !bytes.Equal(b[off:off+len(old)], old) {
			panic(errf("%s @%#x (%s): expected %x got %x", LibName, off, what, old, b[off:off+len(old)]))
		}
		copy(b[off:], new)
	}
	put(titleLinkage, w32(aMovWzr(2)), w32(aMovzW(2, 1)), "title transfer button shown")
	if skipBattles {
		put(tutorialBattle, w32(aBranch(tutorialBattle, 0x1E03448, true)),
			w32(aBranch(tutorialBattle, tutorialBattleExit, false)), "tutorial battles skipped")
	}
	put(tutorialDoneEvent,
		w32(aMovzW(0, 10000), aMovzW(1, 1), aMovX(2, 31), aBranch(tutorialDoneEvent+12, appsflyerTutorial, true)),
		w32(aMovX(0, 19), aMovWzr(1), aMovX(2, 31), aBranch(tutorialDoneEvent+12, notTapEnable, true)),
		"tutorial no-tap mask off when the server completes the tutorial")
	wantOld, _ := hex.DecodeString("09cc4439e905083609e040b9a90500356946ae97a80240f9085d40f9080140f928000014")
	pc := tutorialCreateOld
	put(tutorialCreateOld, wantOld, w32(
		0xB9400000|(0x28/4)<<10|8<<5|9, // ldr w9, [x8, #0x28] (completed)
		aMovzW(10, 10000), 0x6B0A013F,  // mov w10, #10000; cmp w9, w10
		0x54000000|uint32(((tutorialCreateRet-(pc+12))>>2)&0x7FFFF)<<5|1, // b.ne ret
		aMovX(19, 8), aMovX(0, 8),
		aBranch(pc+24, tutorialInitialize, true),
		aMovX(8, 19), aBranch(pc+32, tutorialCreateRet, false)),
		"tutorial manager reloaded for a new account")
	for _, s := range []struct {
		off  int
		what string
	}{{transferIssueDmm, "transfer code issue over HTTP"}, {transferVerifyDmm, "transfer code verify over HTTP"}} {
		put(s.off, w32(aBranch(s.off, isDmmEnv, true)), w32(aMovWzr(0)), s.what)
	}
	put(cctorArrayLen, w32(aMovzW(1, 11)), w32(aMovzW(1, 13)), "menu array 11 -> 13")
	code := menuCave()
	put(cave, make([]byte, len(code)), code, "menu code")
	put(cctorHook, w32(aLdrX(8, 21, 0)), w32(aBranch(cctorHook, cave, false)), "menu hook")
	// Grow the first PT_LOAD (R-X, file offset = vaddr) over the code.
	phoff := int(binary.LittleEndian.Uint64(b[0x20:]))
	ph := b[phoff:]
	pType := binary.LittleEndian.Uint32(ph)
	pOff := binary.LittleEndian.Uint64(ph[8:])
	pVaddr := binary.LittleEndian.Uint64(ph[16:])
	pFilesz := binary.LittleEndian.Uint64(ph[32:])
	pMemsz := binary.LittleEndian.Uint64(ph[40:])
	end := uint64(cave + len(code))
	if pType != 1 || pOff != 0 || pVaddr != 0 || pFilesz != 0x28F2444 || pMemsz != 0x28F2444 {
		return errf("%s: first PT_LOAD is not the expected one", LibName)
	}
	if nxt := binary.LittleEndian.Uint64(b[phoff+56+8:]); end > nxt {
		return errf("menu code overruns the next segment")
	}
	binary.LittleEndian.PutUint64(ph[32:], end)
	binary.LittleEndian.PutUint64(ph[40:], end)
	return nil
}
