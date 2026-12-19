package main

// Commands a UI drawn elsewhere (the Rune view) runs:
//
//	rexs worktree ROOT BRANCH   make a branch and worktree beside ROOT, start a session in it, go there
//	rexs session NAME [DIR]     start a session (in DIR, else home), go there
//	rexs peek BLOCK [--host H]  print the last lines a pane shows
//	rexs say BLOCK TEXT [--host H]  type TEXT into a pane and press Enter
//
// worktree and session take --client C, the app to switch.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func command(name string, args []string) error {
	var pos []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--client" && i+1 < len(args):
			os.Setenv("REXS_CLIENT", args[i+1])
			i++
		case args[i] == "--host" && i+1 < len(args):
			server = args[i+1]
			i++
		default:
			pos = append(pos, args[i])
		}
	}
	need := func(n int, what string) error {
		if len(pos) < n {
			return errors.New(name + " needs " + what)
		}
		return nil
	}
	switch name {
	case "worktree":
		if err := need(2, "ROOT and BRANCH"); err != nil {
			return err
		}
		return makeWorktree(pos[0], strings.TrimSpace(pos[1]))
	case "session":
		if err := need(1, "a NAME"); err != nil {
			return err
		}
		dir, _ := os.UserHomeDir()
		if len(pos) > 1 && pos[1] != "" {
			dir = pos[1]
		}
		return startSession(strings.TrimSpace(pos[0]), dir)
	case "peek":
		if err := need(1, "a BLOCK"); err != nil {
			return err
		}
		out, err := rex("capture", "-s", pos[0], "-b", pos[0])
		if err != nil {
			return err
		}
		fmt.Print(lastLines(withoutChrome(string(out)), 14))
		return nil
	case "say":
		if err := need(2, "a BLOCK and TEXT"); err != nil {
			return err
		}
		text := strings.TrimSpace(strings.Join(pos[1:], " "))
		if text == "" {
			return errors.New("nothing to say")
		}
		_, err := rex("send", "-s", pos[0], "-b", pos[0], "--submit", text)
		return err
	}
	return nil
}

// lastLines is the last n lines that have something on them, with the
// blank lines between them kept (up to one in a row).
func lastLines(s string, n int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	var out []string
	blank := false
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		l := strings.TrimRight(lines[i], " ")
		if strings.TrimSpace(l) == "" {
			if blank {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, l)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return strings.Join(out, "\n") + "\n"
}

func makeWorktree(root, branch string) error {
	if branch == "" || !branchOK.MatchString(branch) || strings.HasPrefix(branch, "-") {
		return errors.New("a branch name can't be empty, have spaces or start with -")
	}
	name := filepath.Base(root)
	dir := filepath.Join(filepath.Dir(root), name+"-"+strings.ReplaceAll(branch, "/", "-"))
	if out, err := exec.Command("git", "-C", root, "worktree", "add", "-b", branch, dir).CombinedOutput(); err != nil {
		// The branch may exist already: check it out instead.
		if out2, err2 := exec.Command("git", "-C", root, "worktree", "add", dir, branch).CombinedOutput(); err2 != nil {
			return errors.New("git: " + lastLine(string(out)+string(out2)))
		}
	}
	forgetGit()
	return startSession(name+"/"+branch, dir)
}

func startSession(label, dir string) error {
	if label == "" {
		return errors.New("a session needs a name")
	}
	out, err := rex("new", label, "--cwd", dir)
	if err != nil {
		return err
	}
	return show(strings.TrimSpace(string(out)), "")
}

// withoutChrome drops an agent's input box and status lines from the
// bottom of its screen: everything from the first long rule (────) among
// the last 15 lines. A screen with no such rule is kept whole.
func withoutChrome(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n "), "\n")
	from := len(lines) - 15
	if from < 0 {
		from = 0
	}
	for i := from; i < len(lines); i++ {
		if strings.Count(lines[i], "─") >= 20 && strings.Trim(strings.TrimSpace(lines[i]), "─") == "" {
			return strings.Join(lines[:i], "\n")
		}
	}
	return s
}
