package main

import (
	"fmt"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
)

var (
	ruleRefRE    = regexp.MustCompile("`([^`]+)`")
	ruleNameRE   = regexp.MustCompile(`^[A-Za-z_]\w*(\.[A-Za-z_]\w*)*$`)
	ruleTestRE   = regexp.MustCompile(`^(Test|Fuzz|Benchmark)[A-Z]\w*$`)
	testFuncRE   = regexp.MustCompile(`(?m)^func (\w+)\(`)
	sourceNameRE = regexp.MustCompile(`\w+`)
)

// safety: a rule whose test or owner is gone still reads as guarded, so every name it cites must exist in the code.
func checkRuleNames(repoRoot string) bool {
	rules, err := os.ReadFile(filepath.Join(repoRoot, "CONTRIBUTING.md"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "doccheck/rule-names:", err)
		return false
	}
	tracked, err := procenv.ControlCommand(os.Environ(), "git", "-C", repoRoot, "ls-files", "-z").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "doccheck/rule-names: list tracked sources:", err)
		return false
	}
	code := []string{".go", ".ts", ".tsx", ".mjs", ".sh", ".py", ".sql", ".yaml", ".yml"}
	names, paths, tests := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(tracked), "\x00"), "\x00") {
		// safety: rules shorten paths, so every run of directories and the file at its end is a known path.
		for from := path; from != ""; _, from, _ = strings.Cut(from, "/") {
			for to := from; to != "."; to = pathpkg.Dir(to) {
				paths[to] = true
			}
		}
		if !slices.Contains(code, filepath.Ext(path)) {
			continue
		}
		source, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(path)))
		if err != nil {
			fmt.Fprintln(os.Stderr, "doccheck/rule-names:", err)
			return false
		}
		if strings.HasSuffix(path, "_test.go") {
			for _, test := range testFuncRE.FindAllSubmatch(source, -1) {
				tests[string(test[1])] = true
			}
		}
		for _, name := range sourceNameRE.FindAll(source, -1) {
			names[string(name)] = true
		}
	}
	ok, seen := true, map[string]int{}
	for i, line := range strings.Split(string(rules), "\n") {
		rule, guards, table := strings.Cut(strings.TrimPrefix(line, "| "), " | ")
		if !table || !strings.HasPrefix(line, "| ") || !strings.Contains(guards, "`") {
			continue
		}
		if first := seen[rule]; first > 0 {
			fmt.Printf("CONTRIBUTING.md:%d: repeats the rule on line %d\n", i+1, first)
			ok = false
		}
		seen[rule] = i + 1
		for _, match := range ruleRefRE.FindAllStringSubmatch(guards, -1) {
			if !ruleRefExists(match[1], names, paths, tests) {
				fmt.Printf("CONTRIBUTING.md:%d: names `%s`, which is not in the repository\n", i+1, match[1])
				ok = false
			}
		}
	}
	if ok {
		fmt.Printf("rule names: %d rules name code that exists\n", len(seen))
	}
	return ok
}

func ruleRefExists(ref string, names, paths, tests map[string]bool) bool {
	ref, _, _ = strings.Cut(ref, " ")
	ref = strings.TrimSuffix(ref, "/")
	if paths[ref] {
		return true
	}
	if strings.Contains(ref, "*") {
		for path := range paths {
			if matched, err := pathpkg.Match(ref, path); err == nil && matched {
				return true
			}
		}
	}
	if test, _, _ := strings.Cut(ref, "/"); ruleTestRE.MatchString(test) {
		return tests[test]
	}
	if name := strings.NewReplacer("(", "", ")", "", "*", "").Replace(ref); ruleNameRE.MatchString(name) {
		return !slices.ContainsFunc(strings.Split(name, "."), func(part string) bool { return !names[part] })
	}
	// safety: a reference is a repository path when it has an extension or starts in a top directory. Others, such
	// as the standard library's net/http or a flag, are not ours to find.
	top, _, nested := strings.Cut(ref, "/")
	return !(nested && paths[top]) && pathpkg.Ext(ref) == ""
}
