//go:build !linux

package main

import "os"

// redirectOutput is only needed on Android (the server inside the APK).
func redirectOutput(f *os.File) {}
