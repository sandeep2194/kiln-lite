// Package guard flags shell commands that destroy data or history so that a
// human can confirm them first.
//
// It is a heuristic for catching honest mistakes, not a security boundary: a
// determined or obfuscated command (variables, encoded payloads, scripts that
// do the damage internally) can get past it. Pair it with the working-directory
// confinement and a user who reads what they approve.
package guard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Finding is one reason a command needs confirmation.
type Finding struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// maxDepth bounds recursion into `sh -c '...'` and `eval`.
const maxDepth = 4

var sqlRules = []struct {
	rule string
	re   *regexp.Regexp
}{
	{"sql-drop", regexp.MustCompile(`(?i)\bdrop\s+(table|database|schema|index|view)\b`)},
	{"sql-truncate", regexp.MustCompile(`(?i)\btruncate\s+(table\s+)?[\w."]+`)},
	{"sql-alter-drop", regexp.MustCompile(`(?i)\balter\s+table\s+[\w."]+\s+drop\b`)},
	{"nosql-flush", regexp.MustCompile(`(?i)\b(flushall|flushdb|dropdatabase)\b`)},
	{"fork-bomb", regexp.MustCompile(`:\(\)\s*\{`)},
	{"raw-device-write", regexp.MustCompile(`>\s*/dev/(sd|hd|nvme|vd|disk|mmcblk)`)},
}

var (
	deleteFrom = regexp.MustCompile(`(?is)\bdelete\s+from\s+[^;]*`)
	hasWhere   = regexp.MustCompile(`(?i)\bwhere\b`)
)

// Check returns every reason the command needs confirmation; none means it
// looks routine.
func Check(command string) []Finding {
	var out []Finding
	seen := map[string]bool{}
	add := func(f Finding) {
		if !seen[f.Rule+f.Detail] {
			seen[f.Rule+f.Detail] = true
			out = append(out, f)
		}
	}
	check(command, 0, add)
	return out
}

func check(command string, depth int, add func(Finding)) {
	for _, r := range sqlRules {
		if m := r.re.FindString(command); m != "" {
			add(Finding{r.rule, strings.TrimSpace(m)})
		}
	}
	for _, m := range deleteFrom.FindAllString(command, -1) {
		if !hasWhere.MatchString(m) {
			add(Finding{"sql-delete-all", "DELETE FROM without WHERE"})
		}
	}
	segs := split(command)
	for i, s := range segs {
		words := stripWrappers(s.words)
		if len(words) == 0 {
			continue
		}
		checkSegment(words, depth, add)
		if s.pipesToNext && i+1 < len(segs) {
			if next := stripWrappers(segs[i+1].words); len(next) > 0 {
				checkPipe(words, next, add)
			}
		}
	}
}

func checkSegment(words []string, depth int, add func(Finding)) {
	name := filepath.Base(words[0])
	args := words[1:]
	switch {
	case name == "rm":
		if hasFlag(args, "r", "R", "recursive") {
			add(Finding{"rm-recursive", "recursive delete: " + join(words)})
		}
	case name == "git":
		checkGit(args, add)
	case name == "find":
		if slices.Contains(args, "-delete") || execsRm(args) {
			add(Finding{"find-delete", "find deleting matches: " + join(words)})
		}
	case name == "dd":
		if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "of=") }) {
			add(Finding{"dd-write", "dd writing to a target: " + join(words)})
		}
	case name == "shred", name == "wipefs", name == "fdisk", name == "parted", strings.HasPrefix(name, "mkfs"):
		add(Finding{"disk-destroy", name + " rewrites storage"})
	case name == "chmod" || name == "chown" || name == "chgrp":
		if hasFlag(args, "R", "recursive") {
			add(Finding{"recursive-permissions", "recursive " + name})
		}
	case name == "docker" || name == "podman":
		checkContainer(args, add)
	case name == "kubectl":
		if len(args) > 0 && args[0] == "delete" {
			add(Finding{"kubectl-delete", "kubectl delete"})
		}
	case slices.Contains([]string{"shutdown", "reboot", "halt", "poweroff"}, name):
		add(Finding{"power", name + " stops the machine"})
	case slices.Contains([]string{"sh", "bash", "zsh", "dash", "ksh"}, name):
		if depth < maxDepth {
			if i := slices.Index(args, "-c"); i >= 0 && i+1 < len(args) {
				check(args[i+1], depth+1, add)
			}
		}
	case name == "eval":
		if depth < maxDepth {
			check(strings.Join(args, " "), depth+1, add)
		}
	}
}

func checkGit(args []string, add func(Finding)) {
	// Skip global options such as -C <dir> and -c k=v.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-C" || args[0] == "-c" {
			args = args[min(2, len(args)):]
		} else {
			args = args[1:]
		}
	}
	if len(args) == 0 {
		return
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "push":
		forced := hasFlag(rest, "f", "force", "force-with-lease", "force-if-includes", "delete", "d", "mirror")
		for _, a := range rest {
			if strings.HasPrefix(a, "+") || strings.HasPrefix(a, ":") && len(a) > 1 {
				forced = true
			}
		}
		if forced {
			add(Finding{"git-force-push", "push that rewrites or deletes remote history: git " + join(args)})
		}
	case "reset":
		if slices.Contains(rest, "--hard") {
			add(Finding{"git-reset-hard", "git reset --hard discards local changes"})
		}
	case "clean":
		if hasFlag(rest, "f", "force") {
			add(Finding{"git-clean", "git clean removes untracked files"})
		}
	case "branch":
		if hasFlag(rest, "D") {
			add(Finding{"git-branch-delete", "git branch -D drops a branch regardless of merge state"})
		}
	case "checkout", "restore":
		if slices.Contains(rest, ".") {
			add(Finding{"git-discard", "git " + sub + " . discards working-tree changes"})
		}
	case "stash":
		if len(rest) > 0 && (rest[0] == "drop" || rest[0] == "clear") {
			add(Finding{"git-stash-drop", "dropping stashed work"})
		}
	}
}

func checkContainer(args []string, add func(Finding)) {
	if len(args) >= 2 && args[1] == "prune" || len(args) >= 2 && args[0] == "volume" && args[1] == "rm" {
		add(Finding{"container-prune", "removes containers, images or volumes"})
	}
}

func checkPipe(from, to []string, add func(Finding)) {
	src, dst := filepath.Base(from[0]), filepath.Base(to[0])
	if (src == "curl" || src == "wget") && slices.Contains([]string{"sh", "bash", "zsh", "dash", "sudo"}, dst) {
		add(Finding{"pipe-to-shell", "downloads and runs a script unseen"})
	}
}

// hasFlag reports whether args hold any of the flags: short names match inside
// combined groups (-rf), long names match as --name or --name=value.
func hasFlag(args []string, names ...string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		switch {
		case strings.HasPrefix(a, "--"):
			long := strings.SplitN(strings.TrimPrefix(a, "--"), "=", 2)[0]
			if slices.Contains(names, long) {
				return true
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for _, c := range a[1:] {
				if slices.Contains(names, string(c)) {
					return true
				}
			}
		}
	}
	return false
}

func execsRm(args []string) bool {
	for i, a := range args {
		if (a == "-exec" || a == "-execdir") && i+1 < len(args) && filepath.Base(args[i+1]) == "rm" {
			return true
		}
	}
	return false
}

// wrappers run another command; the guard looks through them.
var wrappers = []string{"sudo", "doas", "env", "command", "nohup", "time", "nice", "ionice", "exec", "xargs", "builtin", "setsid", "timeout"}

func stripWrappers(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		switch {
		case strings.Contains(w, "=") && !strings.HasPrefix(w, "-") && !strings.Contains(w, "/"):
			words = words[1:] // VAR=value prefix
		case slices.Contains(wrappers, filepath.Base(w)):
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

func join(words []string) string {
	s := strings.Join(words, " ")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}
