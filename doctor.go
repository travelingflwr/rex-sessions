package main

// rexs doctor: checks that Rex Sessions is set up, and says how to fix what
// isn't. Exits 1 when something it needs is missing.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func doctor() error {
	failed := false
	st, _ := os.Stdout.Stat()
	tty := st != nil && st.Mode()&os.ModeCharDevice != 0
	say := func(mark, what, detail string) {
		color := map[string]string{"ok": "32", "warn": "33", "fail": "31"}[mark]
		glyph := map[string]string{"ok": "✓", "warn": "!", "fail": "✗"}[mark]
		if mark == "fail" {
			failed = true
		}
		line := glyph + " " + what
		if tty {
			line = fmt.Sprintf("\x1b[%sm%s\x1b[0m %s", color, glyph, what)
		}
		if detail != "" {
			line += "\n    " + strings.ReplaceAll(detail, "\n", "\n    ")
		}
		fmt.Println(line)
	}
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()

	fmt.Printf("rexs %s, %s/%s\n\n", version, runtime.GOOS, runtime.GOARCH)

	// Rex itself.
	rx := rexBin()
	if out, err := quick(rx, "version"); err != nil {
		say("fail", "rex not found", "Install Rex, or set REXS_REX to its rex command.")
	} else {
		say("ok", firstLine(out), rx)
		if _, err := scan(); err != nil {
			say("fail", "can't read sessions from the Rex server", err.Error())
		} else {
			say("ok", "reads sessions from the Rex server", "")
		}
	}

	// The view.
	if ui := uiBin(exe); ui != "" {
		if out, err := quick(ui, "--version"); err != nil {
			say("fail", "rexs-ui won't run", ui+": "+err.Error())
		} else if textView() {
			say("ok", firstLine(out)+" installed, but ~/.config/rexs/ui picks the text view", ui)
		} else {
			say("ok", firstLine(out)+": the switcher is drawn with Rune", ui)
		}
	} else if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		say("warn", "rexs-ui not found: the switcher uses the text view", "Put rexs-ui beside rexs, or on PATH.")
	} else {
		say("ok", "the switcher uses the text view (rexs-ui is for Apple Silicon Macs)", "")
	}
	if font := rexDefault("Workspace.terminalFontName"); font != "" {
		say("ok", "draws in your terminal font, "+font, "")
	}

	// Rex's config: the action and its key.
	cfg := filepath.Join(home, ".config", "rex")
	lua := filepath.Join(cfg, "rexs.lua")
	shipped := shippedLua(exe)
	if b, err := os.ReadFile(lua); err != nil {
		fix := "Copy rexs.lua into " + cfg + "/"
		if shipped != "" {
			fix = "cp " + shipped + " " + cfg + "/"
		}
		say("fail", "rexs.lua isn't in Rex's config folder", fix)
	} else if s, err := os.ReadFile(shipped); shipped != "" && err == nil && !bytes.Equal(b, s) {
		say("warn", "rexs.lua is an older copy than this release's", "cp "+shipped+" "+cfg+"/\nthen: rex config reload")
	} else {
		say("ok", "rexs.lua is in "+cfg, "")
	}
	init, _ := os.ReadFile(filepath.Join(cfg, "init.lua"))
	if !strings.Contains(string(init), `require("rexs")`) && !strings.Contains(string(init), `require "rexs"`) {
		say("fail", "init.lua doesn't load it", `Add to `+filepath.Join(cfg, "init.lua")+`:
pcall(function() require("rexs").setup{ key = "ctrl+a>z" } end)
then: rex config reload`)
	} else if out, err := quick(rx, "actions"); err == nil && !strings.Contains(out, "rexs_open") {
		say("warn", "init.lua loads it, but Rex doesn't offer Switch Session… yet", "rex config reload")
	} else {
		say("ok", "Switch Session… is in the command palette", "")
	}

	// Optional: pull requests.
	if gh := ghBin(); gh == "" {
		say("warn", "gh not found: no pull request status on sessions", "Install the GitHub CLI (brew install gh) and run: gh auth login")
	} else if _, err := quick(gh, "auth", "status"); err != nil {
		say("warn", "gh isn't logged in: no pull request status on sessions", "gh auth login")
	} else if os.Getenv("REXS_PRS") == "0" {
		say("ok", "pull request status is off (REXS_PRS=0)", "")
	} else {
		say("ok", "shows pull request status through gh", "")
	}

	// Other hosts.
	if hosts := remoteHosts(); len(hosts) > 0 {
		var up, down []string
		for _, h := range scanHosts() {
			if h.Up {
				up = append(up, h.Host.Label)
			} else {
				down = append(down, h.Host.Label)
			}
		}
		if len(up) > 0 {
			say("ok", "other hosts: "+strings.Join(up, ", "), "")
		}
		if len(down) > 0 {
			say("warn", "not answering: "+strings.Join(down, ", "), "Shown as disconnected; asked again every few minutes.")
		}
	}

	fmt.Println()
	if failed {
		return fmt.Errorf("fix the ✗ lines above")
	}
	fmt.Println("All set: Ctrl-A Z, or Switch Session… in the command palette.")
	return nil
}

// textView: the person asked for the text view even where rexs-ui is installed.
func textView() bool {
	ui := os.Getenv("REXS_UI")
	if ui == "" {
		home, _ := os.UserHomeDir()
		if b, err := os.ReadFile(filepath.Join(home, ".config", "rexs", "ui")); err == nil {
			ui = strings.TrimSpace(string(b))
		}
	}
	return ui == "text"
}

// shippedLua is the rexs.lua that came with this rexs, or "": Homebrew puts
// it in share/rex-sessions beside bin, a release archive beside rexs.
func shippedLua(exe string) string {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	dir := filepath.Dir(exe)
	for _, p := range []string{
		filepath.Join(dir, "..", "share", "rex-sessions", "rexs.lua"),
		filepath.Join(dir, "rexs.lua"),
		filepath.Join(dir, "rex", "rexs.lua"), // a build in the repo
	} {
		if fileExists(p) {
			return filepath.Clean(p)
		}
	}
	return ""
}

// quick runs a command for a few seconds at most.
func quick(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
