//go:build unix

package app

import "syscall"

// restrictUmask makes files created by the server (DB, WAL, SHM) private.
func restrictUmask() { syscall.Umask(0o077) }
