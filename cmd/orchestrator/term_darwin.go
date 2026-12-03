//go:build darwin

package main

import "syscall"

// The ioctls that read and set a terminal's settings.
const ioctlGetTermios, ioctlSetTermios = syscall.TIOCGETA, syscall.TIOCSETA
