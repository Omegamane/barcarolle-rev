package main

import (
	"os"
	"os/signal"
	"syscall"
)

// redirectOutput points stdout and stderr at f and ignores SIGPIPE: the process that started us
// (the game, through ProcessBuilder) never reads our output pipes.
func redirectOutput(f *os.File) {
	signal.Ignore(syscall.SIGPIPE)
	syscall.Dup3(int(f.Fd()), 1, 0)
	syscall.Dup3(int(f.Fd()), 2, 0)
}
