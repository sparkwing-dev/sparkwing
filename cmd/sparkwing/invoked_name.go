package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const defaultCLIName = "sparkwing"

var safeCLIName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func invokedName() string {
	if len(os.Args) == 0 {
		return defaultCLIName
	}
	name := filepath.Base(os.Args[0])
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(name), ".exe") {
		name = name[:len(name)-len(".exe")]
	}
	if !safeCLIName.MatchString(name) {
		return defaultCLIName
	}
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".test") || strings.HasSuffix(lower, ".test.exe") {
		return defaultCLIName
	}
	return name
}

func followUpCommand(format string, args ...any) string {
	return invokedName() + " " + fmt.Sprintf(format, args...)
}
