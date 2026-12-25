package apkpatch

// A minimal dex writer for the one class the server-in-the-APK build adds (classes2.dex), so no
// Android SDK is needed. The class, in Java:
//
//	package barcarolle;
//	public class App extends com.dmm.asdk.unity.DmmApplication {
//	    public void onCreate() {
//	        super.onCreate();
//	        try {
//	            getExternalFilesDir(null); // makes the folder: the server writes there from its first start
//	        } catch (Throwable t) {
//	        }
//	        try {
//	            ApplicationInfo ai = getApplicationInfo();
//	            String apk = ai.sourceDir, lib = ai.nativeLibraryDir;
//	            String exe = lib.concat("x86_64".equals(Build.SUPPORTED_ABIS[0])
//	                    ? "/libbarcarolle_x86_64.so" : "/libbarcarolle.so");
//	            String[] args = {exe, "android", "-apk", apk, "-lib", lib, "-files", getFilesDir().getPath(),
//	                    "-sdk", Build.VERSION.SDK, "-data", "", "-data", "", "-data", "", "-data", ""};
//	            PackageManager pm = getPackageManager();
//	            for (int i = 0; i < 4; i++) { // the data apps (DataPackages) installed: their APKs
//	                try {
//	                    args[11 + 2 * i] = pm.getApplicationInfo(DataPackages[i], 0).sourceDir;
//	                } catch (Throwable t) {
//	                }
//	            }
//	            new ProcessBuilder(args).start();
//	        } catch (Throwable t) {
//	        }
//	    }
//	}
//
// (The loop is unrolled, one try block per data app.)
//
// The manifest's <application android:name> is pointed at it (setApplicationClass). Android unpacks
// lib/<abi>/lib*.so on install (extractNativeLibs="true"), and files in the native library folder may
// be executed, so the server is shipped as libbarcarolle.so. The x86_64 build is for x86_64 emulators,
// whose ARM translation runs the game's arm64 libraries in an x86_64 process. Build.SUPPORTED_ABIS is the
// device's own list, its native ABI first. Not os.arch: the translation may set that to aarch64 for the
// game's process (Android 14's emulator does), and the arm64 server crashes when translated.

import (
	"crypto/sha1"
	"encoding/binary"
	"hash/adler32"
	"sort"
	"strings"
)

// AppClass is the Application subclass in classes2.dex.
const AppClass = "barcarolle.App"

type dexMethod struct{ class, name, ret, params string } // params: descriptors joined by ","
type dexField struct{ class, name, typ string }

type dexProto struct{ ret, params string }

func (p dexProto) shorty() string {
	s := shortyOf(p.ret)
	if p.params != "" {
		for _, t := range strings.Split(p.params, ",") {
			s += shortyOf(t)
		}
	}
	return s
}

func shortyOf(t string) string {
	if t[0] == 'L' || t[0] == '[' {
		return "L"
	}
	return t[:1]
}

// dexAsm assembles method code. In the collect pass it only records the references it uses; in the
// emit pass the indexes are known.
type dexAsm struct {
	d    *dexBuilder
	code []uint16
}

func (a *dexAsm) u(v ...uint16) { a.code = append(a.code, v...) }

func (a *dexAsm) invoke(op uint16, m dexMethod, regs ...int) {
	var r [5]uint16
	for i, x := range regs {
		r[i] = uint16(x)
	}
	a.u(op|uint16(len(regs))<<12, a.d.methodIdx(m), r[0]|r[1]<<4|r[2]<<8|r[3]<<12)
}
func (a *dexAsm) invokeVirtual(m dexMethod, regs ...int) { a.invoke(0x6e, m, regs...) }
func (a *dexAsm) invokeSuper(m dexMethod, regs ...int)   { a.invoke(0x6f, m, regs...) }
func (a *dexAsm) invokeDirect(m dexMethod, regs ...int)  { a.invoke(0x70, m, regs...) }
func (a *dexAsm) moveResult(r int)                       { a.u(0x0a | uint16(r)<<8) }
func (a *dexAsm) moveResultObject(r int)                 { a.u(0x0c | uint16(r)<<8) }
func (a *dexAsm) constString(r int, s string)            { a.u(0x1a|uint16(r)<<8, a.d.stringIdx(s)) }
func (a *dexAsm) const4(r, v int) {
	if v < -8 || v > 7 {
		panic("const/4 out of range")
	}
	a.u(0x12 | uint16(r)<<8 | uint16(v&0xf)<<12)
}
func (a *dexAsm) const16(r, v int)            { a.u(0x13|uint16(r)<<8, uint16(v)) }
func (a *dexAsm) newInstance(r int, t string) { a.u(0x22|uint16(r)<<8, a.d.typeIdx(t)) }
func (a *dexAsm) newArray(dst, size int, t string) {
	a.u(0x23|uint16(dst)<<8|uint16(size)<<12, a.d.typeIdx(t))
}
func (a *dexAsm) agetObject(dst, arr, idx int) { a.u(0x46|uint16(dst)<<8, uint16(arr)|uint16(idx)<<8) }
func (a *dexAsm) aputObject(val, arr, idx int) { a.u(0x4d|uint16(val)<<8, uint16(arr)|uint16(idx)<<8) }
func (a *dexAsm) igetObject(dst, obj int, f dexField) {
	a.u(0x54|uint16(dst)<<8|uint16(obj)<<12, a.d.fieldIdx(f))
}
func (a *dexAsm) sgetObject(dst int, f dexField) { a.u(0x62|uint16(dst)<<8, a.d.fieldIdx(f)) }
func (a *dexAsm) ifEqz(r int, off int)           { a.u(0x38|uint16(r)<<8, uint16(int16(off))) }
func (a *dexAsm) returnVoid()                    { a.u(0x0e) }

type dexCode struct {
	registers, ins, outs int
	insns                []uint16
	tries                []dexTry // sorted, not overlapping
}

// dexTry is a try block (code units [start, end)) with a catch-all handler at handler.
type dexTry struct{ start, end, handler int }

type dexBuilder struct {
	collect bool
	strs    map[string]int
	types   map[string]int
	protos  map[dexProto]int
	fields  map[dexField]int
	methods map[dexMethod]int
}

func (d *dexBuilder) stringIdx(s string) uint16 {
	if d.collect {
		d.strs[s] = 0
		return 0
	}
	return uint16(d.strs[s])
}

func (d *dexBuilder) typeIdx(t string) uint16 {
	if d.collect {
		d.strs[t] = 0
		d.types[t] = 0
		return 0
	}
	return uint16(d.types[t])
}

func (d *dexBuilder) protoIdx(p dexProto) uint16 {
	if d.collect {
		d.strs[p.shorty()] = 0
		d.typeIdx(p.ret)
		if p.params != "" {
			for _, t := range strings.Split(p.params, ",") {
				d.typeIdx(t)
			}
		}
		d.protos[p] = 0
		return 0
	}
	return uint16(d.protos[p])
}

func (d *dexBuilder) fieldIdx(f dexField) uint16 {
	if d.collect {
		d.typeIdx(f.class)
		d.typeIdx(f.typ)
		d.stringIdx(f.name)
		d.fields[f] = 0
		return 0
	}
	return uint16(d.fields[f])
}

func (d *dexBuilder) methodIdx(m dexMethod) uint16 {
	if d.collect {
		d.typeIdx(m.class)
		d.stringIdx(m.name)
		d.protoIdx(dexProto{m.ret, m.params})
		d.methods[m] = 0
		return 0
	}
	return uint16(d.methods[m])
}

const (
	tApp     = "Lbarcarolle/App;"
	tDmmApp  = "Lcom/dmm/asdk/unity/DmmApplication;"
	tContext = "Landroid/content/Context;"
	tAppInfo = "Landroid/content/pm/ApplicationInfo;"
	tString  = "Ljava/lang/String;"
	tFile    = "Ljava/io/File;"
	tPB      = "Ljava/lang/ProcessBuilder;"
	tPM      = "Landroid/content/pm/PackageManager;"
)

// appClassCode is the class's two methods (see the comment at the top).
func appClassCode(d *dexBuilder) (initCode, onCreate dexCode) {
	a := &dexAsm{d: d}
	a.invokeDirect(dexMethod{tDmmApp, "<init>", "V", ""}, 0)
	a.returnVoid()
	initCode = dexCode{registers: 1, ins: 1, outs: 1, insns: a.code}

	const this = 8
	a = &dexAsm{d: d}
	a.invokeSuper(dexMethod{tDmmApp, "onCreate", "V", ""}, this)
	ext := len(a.code)
	a.const4(0, 0)
	a.invokeVirtual(dexMethod{tContext, "getExternalFilesDir", tFile, tString}, this, 0)
	try := len(a.code) // also where an error of the call above goes on
	a.invokeVirtual(dexMethod{tContext, "getApplicationInfo", tAppInfo, ""}, this)
	a.moveResultObject(0)
	a.igetObject(7, 0, dexField{tAppInfo, "sourceDir", tString})
	a.igetObject(0, 0, dexField{tAppInfo, "nativeLibraryDir", tString})
	a.sgetObject(1, dexField{"Landroid/os/Build;", "SUPPORTED_ABIS", "[" + tString})
	a.const4(2, 0)
	a.agetObject(1, 1, 2)
	a.constString(2, "x86_64")
	a.invokeVirtual(dexMethod{tString, "equals", "Z", "Ljava/lang/Object;"}, 2, 1)
	a.moveResult(1)
	a.constString(2, "/libbarcarolle.so")
	a.ifEqz(1, 4) // over the next const-string (2 units)
	a.constString(2, "/libbarcarolle_x86_64.so")
	a.invokeVirtual(dexMethod{tString, "concat", tString, tString}, 0, 2)
	a.moveResultObject(2)
	a.invokeVirtual(dexMethod{tContext, "getFilesDir", tFile, ""}, this)
	a.moveResultObject(3)
	a.invokeVirtual(dexMethod{tFile, "getPath", tString, ""}, 3)
	a.moveResultObject(3)
	a.sgetObject(1, dexField{"Landroid/os/Build$VERSION;", "SDK", tString}) // a String, unlike SDK_INT
	args := []any{2, "android", "-apk", 7, "-lib", 0, "-files", 3, "-sdk", 1}
	dataSlot := len(args) + 1
	for range DataPackages {
		args = append(args, "-data", "")
	}
	a.const16(4, len(args))
	a.newArray(4, 4, "["+tString)
	for i, v := range args {
		if i <= 7 {
			a.const4(5, i)
		} else {
			a.const16(5, i) // const/4 holds -8..7 only
		}
		r := 6
		switch x := v.(type) {
		case int:
			r = x
		case string:
			a.constString(6, x)
		}
		a.aputObject(r, 4, 5)
	}
	a.invokeVirtual(dexMethod{tContext, "getPackageManager", tPM, ""}, this)
	a.moveResultObject(0)
	tries := []dexTry{{start: ext, end: try, handler: try}, {start: try, end: len(a.code)}} // 2nd handler: filled in below
	for i, pkg := range DataPackages {
		s := len(a.code)
		a.constString(1, pkg)
		a.const4(2, 0)
		a.invokeVirtual(dexMethod{tPM, "getApplicationInfo", tAppInfo, tString + ",I"}, 0, 1, 2)
		a.moveResultObject(1)
		a.igetObject(1, 1, dexField{tAppInfo, "sourceDir", tString})
		a.const16(2, dataSlot+2*i)
		a.aputObject(1, 4, 2)
		tries = append(tries, dexTry{start: s, end: len(a.code), handler: len(a.code)}) // not installed: go on
	}
	s := len(a.code)
	a.newInstance(5, tPB)
	a.invokeDirect(dexMethod{tPB, "<init>", "V", "[" + tString}, 5, 4)
	a.invokeVirtual(dexMethod{tPB, "start", "Ljava/lang/Process;", ""}, 5)
	tries = append(tries, dexTry{start: s, end: len(a.code)})
	a.returnVoid()
	handler := len(a.code)
	a.returnVoid()
	tries[1].handler, tries[len(tries)-1].handler = handler, handler
	onCreate = dexCode{registers: 9, ins: 1, outs: 3, insns: a.code, tries: tries}
	return
}

type dexBuf struct{ b []byte }

func (w *dexBuf) u16(v uint16) { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *dexBuf) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *dexBuf) uleb(v uint32) {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			w.b = append(w.b, c|0x80)
			continue
		}
		w.b = append(w.b, c)
		return
	}
}
func (w *dexBuf) align4() {
	for len(w.b)%4 != 0 {
		w.b = append(w.b, 0)
	}
}

// appDex builds classes2.dex.
func appDex() []byte {
	d := &dexBuilder{collect: true, strs: map[string]int{}, types: map[string]int{}, protos: map[dexProto]int{},
		fields: map[dexField]int{}, methods: map[dexMethod]int{}}
	appInit := dexMethod{tApp, "<init>", "V", ""}
	appOnCreate := dexMethod{tApp, "onCreate", "V", ""}
	d.methodIdx(appInit)
	d.methodIdx(appOnCreate)
	d.typeIdx(tDmmApp)
	appClassCode(d)

	// Sort every table as the format requires and number it.
	strs := keys(d.strs)
	sort.Strings(strs) // all ASCII: byte order is UTF-16 order
	for i, s := range strs {
		d.strs[s] = i
	}
	types := keys(d.types)
	sort.Slice(types, func(i, j int) bool { return d.strs[types[i]] < d.strs[types[j]] })
	for i, t := range types {
		d.types[t] = i
	}
	paramIdx := func(p string) []int {
		if p == "" {
			return nil
		}
		var out []int
		for _, t := range strings.Split(p, ",") {
			out = append(out, d.types[t])
		}
		return out
	}
	lessList := func(a, b []int) bool {
		for i := 0; i < len(a) && i < len(b); i++ {
			if a[i] != b[i] {
				return a[i] < b[i]
			}
		}
		return len(a) < len(b)
	}
	protos := keys(d.protos)
	sort.Slice(protos, func(i, j int) bool {
		a, b := protos[i], protos[j]
		if d.types[a.ret] != d.types[b.ret] {
			return d.types[a.ret] < d.types[b.ret]
		}
		return lessList(paramIdx(a.params), paramIdx(b.params))
	})
	for i, p := range protos {
		d.protos[p] = i
	}
	fields := keys(d.fields)
	sort.Slice(fields, func(i, j int) bool {
		a, b := fields[i], fields[j]
		if d.types[a.class] != d.types[b.class] {
			return d.types[a.class] < d.types[b.class]
		}
		if d.strs[a.name] != d.strs[b.name] {
			return d.strs[a.name] < d.strs[b.name]
		}
		return d.types[a.typ] < d.types[b.typ]
	})
	for i, f := range fields {
		d.fields[f] = i
	}
	methods := keys(d.methods)
	sort.Slice(methods, func(i, j int) bool {
		a, b := methods[i], methods[j]
		if d.types[a.class] != d.types[b.class] {
			return d.types[a.class] < d.types[b.class]
		}
		if d.strs[a.name] != d.strs[b.name] {
			return d.strs[a.name] < d.strs[b.name]
		}
		return d.protos[dexProto{a.ret, a.params}] < d.protos[dexProto{b.ret, b.params}]
	})
	for i, m := range methods {
		d.methods[m] = i
	}
	d.collect = false
	initCode, onCreate := appClassCode(d)

	// Layout: header, id tables, then data (code, type lists, strings, class data, map).
	const hdr = 0x70
	offStr := uint32(hdr)
	offType := offStr + 4*uint32(len(strs))
	offProto := offType + 4*uint32(len(types))
	offField := offProto + 12*uint32(len(protos))
	offMethod := offField + 8*uint32(len(fields))
	offClass := offMethod + 8*uint32(len(methods))
	dataOff := offClass + 32

	w := &dexBuf{b: make([]byte, dataOff)}
	// code items
	offCode := uint32(len(w.b))
	var codeOffs []uint32
	for _, c := range []dexCode{initCode, onCreate} {
		w.align4()
		codeOffs = append(codeOffs, uint32(len(w.b)))
		w.u16(uint16(c.registers))
		w.u16(uint16(c.ins))
		w.u16(uint16(c.outs))
		w.u16(uint16(len(c.tries)))
		w.u32(0) // debug info
		w.u32(uint32(len(c.insns)))
		for _, x := range c.insns {
			w.u16(x)
		}
		if len(c.tries) > 0 {
			if len(c.insns)%2 == 1 {
				w.u16(0)
			}
			// The handler list: its size, then one entry per distinct handler address, each "no typed
			// catches" (sleb128 0) and the catch-all address. A try item points at its entry by byte offset.
			var addrs []int
			at := map[int]int{}
			for _, t := range c.tries {
				if _, ok := at[t.handler]; !ok {
					at[t.handler] = len(addrs)
					addrs = append(addrs, t.handler)
				}
			}
			list := &dexBuf{}
			list.uleb(uint32(len(addrs)))
			offs := make([]int, len(addrs))
			for i, h := range addrs {
				offs[i] = len(list.b)
				list.b = append(list.b, 0)
				list.uleb(uint32(h))
			}
			for _, t := range c.tries {
				w.u32(uint32(t.start))
				w.u16(uint16(t.end - t.start))
				w.u16(uint16(offs[at[t.handler]]))
			}
			w.b = append(w.b, list.b...)
		}
	}
	// type lists (proto parameters)
	w.align4()
	offTypeList := uint32(len(w.b))
	listOff := map[string]uint32{}
	nLists := 0
	for _, p := range protos {
		if p.params == "" || listOff[p.params] != 0 {
			continue
		}
		w.align4()
		listOff[p.params] = uint32(len(w.b))
		nLists++
		idx := paramIdx(p.params)
		w.u32(uint32(len(idx)))
		for _, t := range idx {
			w.u16(uint16(t))
		}
	}
	// string data
	offStrData := uint32(len(w.b))
	strOff := make([]uint32, len(strs))
	for i, s := range strs {
		strOff[i] = uint32(len(w.b))
		w.uleb(uint32(len(s)))
		w.b = append(w.b, s...)
		w.b = append(w.b, 0)
	}
	// class data
	offClassData := uint32(len(w.b))
	w.uleb(0) // static fields
	w.uleb(0) // instance fields
	w.uleb(1) // direct methods
	w.uleb(1) // virtual methods
	w.uleb(uint32(d.methods[appInit]))
	w.uleb(0x10001) // public constructor
	w.uleb(codeOffs[0])
	w.uleb(uint32(d.methods[appOnCreate]))
	w.uleb(0x1) // public
	w.uleb(codeOffs[1])
	// map list
	w.align4()
	offMap := uint32(len(w.b))
	type item struct {
		typ       uint16
		size, off uint32
	}
	items := []item{{0x0000, 1, 0}, {0x0001, uint32(len(strs)), offStr}, {0x0002, uint32(len(types)), offType},
		{0x0003, uint32(len(protos)), offProto}}
	if len(fields) > 0 {
		items = append(items, item{0x0004, uint32(len(fields)), offField})
	}
	items = append(items, item{0x0005, uint32(len(methods)), offMethod}, item{0x0006, 1, offClass},
		item{0x2001, 2, offCode})
	if nLists > 0 {
		items = append(items, item{0x1001, uint32(nLists), offTypeList})
	}
	items = append(items, item{0x2002, uint32(len(strs)), offStrData}, item{0x2000, 1, offClassData},
		item{0x1000, 1, offMap})
	w.u32(uint32(len(items)))
	for _, it := range items {
		w.u16(it.typ)
		w.u16(0)
		w.u32(it.size)
		w.u32(it.off)
	}
	b := w.b
	le := binary.LittleEndian

	// id tables
	for i := range strs {
		le.PutUint32(b[offStr+4*uint32(i):], strOff[i])
	}
	for i, t := range types {
		le.PutUint32(b[offType+4*uint32(i):], uint32(d.strs[t]))
	}
	for i, p := range protos {
		o := offProto + 12*uint32(i)
		le.PutUint32(b[o:], uint32(d.strs[p.shorty()]))
		le.PutUint32(b[o+4:], uint32(d.types[p.ret]))
		le.PutUint32(b[o+8:], listOff[p.params])
	}
	for i, f := range fields {
		o := offField + 8*uint32(i)
		le.PutUint16(b[o:], uint16(d.types[f.class]))
		le.PutUint16(b[o+2:], uint16(d.types[f.typ]))
		le.PutUint32(b[o+4:], uint32(d.strs[f.name]))
	}
	for i, m := range methods {
		o := offMethod + 8*uint32(i)
		le.PutUint16(b[o:], uint16(d.types[m.class]))
		le.PutUint16(b[o+2:], uint16(d.protos[dexProto{m.ret, m.params}]))
		le.PutUint32(b[o+4:], uint32(d.strs[m.name]))
	}
	c := offClass
	le.PutUint32(b[c:], uint32(d.types[tApp]))
	le.PutUint32(b[c+4:], 0x1) // public
	le.PutUint32(b[c+8:], uint32(d.types[tDmmApp]))
	le.PutUint32(b[c+12:], 0)          // interfaces
	le.PutUint32(b[c+16:], 0xffffffff) // no source file
	le.PutUint32(b[c+20:], 0)          // annotations
	le.PutUint32(b[c+24:], offClassData)
	le.PutUint32(b[c+28:], 0) // static values

	// header
	copy(b, "dex\n035\x00")
	le.PutUint32(b[32:], uint32(len(b)))
	le.PutUint32(b[36:], hdr)
	le.PutUint32(b[40:], 0x12345678)
	le.PutUint32(b[52:], offMap)
	for i, v := range []uint32{uint32(len(strs)), offStr, uint32(len(types)), offType, uint32(len(protos)), offProto,
		uint32(len(fields)), offField, uint32(len(methods)), offMethod, 1, offClass,
		uint32(len(b)) - dataOff, dataOff} {
		le.PutUint32(b[56+4*i:], v)
	}
	if len(fields) == 0 {
		le.PutUint32(b[84:], 0)
	}
	s := sha1.Sum(b[32:])
	copy(b[12:32], s[:])
	le.PutUint32(b[8:], adler32.Checksum(b[12:]))
	return b
}

func keys[K comparable, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
