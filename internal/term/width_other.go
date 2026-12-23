//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package term

import "io"

func terminalWidth(_ io.Writer) (int, bool) {
	return 0, false
}
