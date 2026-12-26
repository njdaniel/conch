package game

import "syscall"

func threadID() int { return syscall.Gettid() }
