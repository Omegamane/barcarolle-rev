//go:build !linux

package main

import "os"

// redirectOutput is only needed on Android (the server inside the APK).
func redirectOutput(f *os.File) {}

// shareWithAdb is only needed on Android (see output_linux.go).
func shareWithAdb(dir string) {}
