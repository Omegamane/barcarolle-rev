package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestExternalFiles(t *testing.T) {
	for in, want := range map[string]string{
		"/data/user/0/jp.example/files":  "/storage/emulated/0/Android/data/jp.example/files",
		"/data/user/10/jp.example/files": "/storage/emulated/10/Android/data/jp.example/files",
		"/data/data/jp.example/files":    "/storage/emulated/0/Android/data/jp.example/files",
		"/tmp/files":                     "",
	} {
		if got := externalFiles(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestImportCache(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "cache"), filepath.Join(t.TempDir(), "Shared")
	put := func(root, rel, data string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(src, "__info", "root")
	put(src, "ui/quest/common.assetbundle/aa/__data", "new")
	put(src, "ui/quest/common.assetbundle/aa/__info", "-1\n1676811712\n1\n__data\n")
	put(src, "global.assetbundle/bb/__data", "pushed")
	put(dst, "global.assetbundle/bb/__data", "game's")
	importCache(src, dst)
	for rel, want := range map[string]string{
		"ui/quest/common.assetbundle/aa/__data": "new",
		"global.assetbundle/bb/__data":          "game's",
	} {
		if b, err := os.ReadFile(filepath.Join(dst, rel)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v; want %q", rel, b, err, want)
		}
	}
	if tm, ok := infoTime(filepath.Join(dst, "ui/quest/common.assetbundle/aa/__info")); !ok || time.Since(tm) > time.Minute {
		t.Errorf("imported bundle's last use %v, %v: want now (else Unity deletes it)", tm, ok)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("import folder left behind: %v", err)
	}
}

func TestCheckUnityCacheRefresh(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1796653070, 0)
	info := func(sec int64) string { return "-1\n" + strconv.FormatInt(sec, 10) + "\n1\n__data\n" }
	files := map[string]string{
		"__info":                   "1688937917\n1\n1796653070", // the cache's own, left alone
		"old.assetbundle/a/__info": info(1676811712),
		"new.assetbundle/b/__info": info(now.Unix() - 3600),
	}
	for rel, data := range files {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checkUnityCache(dir, now, false, false)
	want := map[string]string{"__info": files["__info"], "old.assetbundle/a/__info": info(now.Unix()),
		"new.assetbundle/b/__info": files["new.assetbundle/b/__info"]}
	for rel, w := range want {
		if b, _ := os.ReadFile(filepath.Join(dir, rel)); string(b) != w {
			t.Errorf("%s: %q, want %q", rel, b, w)
		}
	}
}

func TestAdminKeyFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), adminKeyFile)
	k1, err := adminKey(p)
	if err != nil || len(k1) != 32 {
		t.Fatalf("first key %q, %v", k1, err)
	}
	if st, _ := os.Stat(p); st.Mode().Perm()&0o007 != 0 {
		t.Errorf("key file mode %v: others can read it", st.Mode())
	}
	if k2, err := adminKey(p); err != nil || k2 != k1 {
		t.Errorf("second start: %q, %v; want the same key", k2, err)
	}
}

func TestLANHint(t *testing.T) {
	for _, c := range []struct {
		addr, root string
		wsl, hint  bool
	}{
		{"127.0.0.1:8080", "http://10.0.2.2:8080", false, false},
		{"127.0.0.1:8080", "http://10.0.2.2:8080", true, true}, // WSL: the Windows emulator can't reach loopback
		{"127.0.0.1:8080", "http://127.0.0.1:8080", false, false},
		{"127.0.0.1:8080", "http://192.168.1.20:8080", false, true},
		{"0.0.0.0:8080", "http://192.168.1.20:8080", true, false},
	} {
		if got := lanHint(c.addr, c.root, c.wsl) != ""; got != c.hint {
			t.Errorf("%s for %s (wsl %v): hint %v, want %v", c.addr, c.root, c.wsl, got, c.hint)
		}
	}
}

func TestBytesToCopy(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(src, "a"), make([]byte, 100), 0o644)
	os.MkdirAll(filepath.Join(src, "d"), 0o755)
	os.WriteFile(filepath.Join(src, "d", "b"), make([]byte, 50), 0o644)
	os.WriteFile(filepath.Join(dst, "a"), make([]byte, 100), 0o644) // already copied
	if n := bytesToCopy(src, dst); n != 50 {
		t.Errorf("folder: %d bytes, want 50", n)
	}
	if n := bytesToCopy(filepath.Join(src, "d", "b"), filepath.Join(dst, "b")); n != 50 {
		t.Errorf("single file: %d bytes, want 50", n)
	}
	if free := freeBytes(dst); free <= 0 {
		t.Errorf("freeBytes: %d", free)
	}
}

func TestListAndLinkBundles(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "staging")
	for _, rel := range []string{"ui/quest/common.assetbundle/aa", "global.assetbundle/bb"} {
		d := filepath.Join(src, filepath.FromSlash(rel))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "__data"), []byte("data"), 0o644)
		os.WriteFile(filepath.Join(d, "__info"), []byte("-1\n1\n1\n__data\n"), 0o644)
	}
	os.WriteFile(filepath.Join(src, "__info"), []byte("root"), 0o644)
	got, err := listBundles(src)
	if err != nil || len(got) != 2 {
		t.Fatalf("listBundles: %v, %v", got, err)
	}
	if err := linkBundles(src, dst, []cachedBundle{{rel: "ui/quest/common.assetbundle/aa"}}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "ui/quest/common.assetbundle/aa/__info")); err != nil || len(b) == 0 {
		t.Errorf("linked __info: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "global.assetbundle")); !os.IsNotExist(err) {
		t.Errorf("a bundle that wasn't asked for was linked: %v", err)
	}
}
