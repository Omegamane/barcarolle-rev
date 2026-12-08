package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

// redirectOutput points stdout and stderr at f and ignores SIGPIPE: the process that started us
// (the game, through ProcessBuilder) never reads our output pipes.
func redirectOutput(f *os.File) {
	signal.Ignore(syscall.SIGPIPE)
	syscall.Dup3(int(f.Fd()), 1, 0)
	syscall.Dup3(int(f.Fd()), 2, 0)
}

// shareWithAdb makes dir (the server's folder in Android/data/<package>/files) readable and writable by adb's
// shell, which is in that folder's group (ext_data_rw): Android makes files/ setgid, so folders made in it get
// that group and pass it on, as long as the server never chmods a folder (the game's user isn't in the group,
// so the kernel drops setgid on any chmod) and its umask leaves the group bits (Android's is 077). A tree that
// lost it (builds before 2026-12-08 chmodded it) is repaired: each folder made again, each file rewritten.
// cache/ (made by adb) is left alone. On a PC this changes nothing that matters.
func shareWithAdb(dir string) {
	syscall.Umask(0o007)
	var st syscall.Stat_t
	if syscall.Stat(filepath.Dir(dir), &st) != nil || st.Mode&syscall.S_ISGID == 0 {
		return // not Android's setgid files/ folder
	}
	fixGroup(dir, st.Gid)
}

func fixGroup(path string, gid uint32) {
	var st syscall.Stat_t
	if syscall.Lstat(path, &st) != nil {
		return
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		if st.Gid != gid || st.Mode&syscall.S_ISGID == 0 || st.Mode&0o070 != 0o070 {
			old := path + ".regroup"
			if os.Rename(path, old) != nil || os.Mkdir(path, 0o770) != nil {
				return
			}
			entries, _ := os.ReadDir(old)
			for _, e := range entries {
				os.Rename(filepath.Join(old, e.Name()), filepath.Join(path, e.Name()))
			}
			os.Remove(old)
		}
		entries, _ := os.ReadDir(path)
		for _, e := range entries {
			if e.Name() != "cache" || filepath.Base(path) != "barcarolle" {
				fixGroup(filepath.Join(path, e.Name()), gid)
			}
		}
	case syscall.S_IFREG:
		if st.Gid != gid {
			if b, err := os.ReadFile(path); err == nil {
				tmp := path + ".regroup"
				if os.WriteFile(tmp, b, 0o660) == nil {
					os.Rename(tmp, path)
				}
			}
		} else if st.Mode&0o060 != 0o060 {
			os.Chmod(path, 0o660)
		}
	}
}
