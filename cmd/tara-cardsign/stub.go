//go:build !linux || !cgo

package main

import (
	"io"
	"os"
)

const linuxOnlyMessage = "tara-cardsign is only supported on Linux with cgo and PC/SC support"

func openNoFollow(path string) (*os.File, error) {
	return os.Open(path)
}

func stubMain(stdout, stderr io.Writer) int {
	if _, err := io.WriteString(stderr, linuxOnlyMessage+"\n"); err != nil {
		return 2
	}
	return 2
}

func main() {
	os.Exit(stubMain(os.Stdout, os.Stderr))
}
