package main

import (
	"os/exec"
	"runtime"
)

func goOnPath() bool {
	_, err := exec.LookPath("go")
	return err == nil
}

func sparkwingOnPath() bool {
	_, err := exec.LookPath("sparkwing")
	return err == nil
}

func goInstallHint() string {
	if goOnPath() {
		return ""
	}
	return goInstallHintForce()
}

func goInstallHintForce() string {
	switch runtime.GOOS {
	case "darwin":
		return "Install Go: `brew install go` (or download from https://go.dev/dl)"
	case "linux":
		return "Install Go: `apt install golang-go` / `dnf install golang` / `pacman -S go` (or download from https://go.dev/dl)"
	default:
		return "Install Go: https://go.dev/dl"
	}
}
