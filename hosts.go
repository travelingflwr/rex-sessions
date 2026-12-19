package main

// Other machines: the hosts in `rex hosts`, scanned in parallel with a
// short timeout. A host that doesn't answer is counted as disconnected and
// left alone for five minutes (a cache file says when it last failed), so
// one sleeping laptop doesn't slow every refresh.
//
// Never scanned: superlogical.jobs (a host that isn't ours to poke), and
// web-address hosts (the globe icon), which Rex's sidebar leaves out too.
// REXS_SKIP_HOSTS adds more labels, comma-separated.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type hostInfo struct {
	Label string `json:"label"`
	Icon  string `json:"icon"`
}

// server is the host rex() and call() talk to: "" is this machine.
var server string

func remoteHosts() []hostInfo {
	out, err := exec.Command(rexBin(), "--autostart=false", "hosts", "--json").Output()
	if err != nil {
		return nil
	}
	var res struct {
		Hosts []struct {
			Host hostInfo `json:"host"`
		} `json:"hosts"`
	}
	if json.Unmarshal(out, &res) != nil {
		return nil
	}
	skip := map[string]bool{"superlogical.jobs": true}
	for _, l := range strings.Split(os.Getenv("REXS_SKIP_HOSTS"), ",") {
		if l = strings.TrimSpace(l); l != "" {
			skip[strings.ToLower(l)] = true
		}
	}
	var hs []hostInfo
	for _, h := range res.Hosts {
		if skip[strings.ToLower(h.Host.Label)] || h.Host.Icon == "globe" || h.Host.Label == "" {
			continue
		}
		hs = append(hs, h.Host)
	}
	return hs
}

type hostScan struct {
	Host     hostInfo
	Sessions []rxSession
	Up       bool
}

// scanHosts scans every remote host at once, each for at most 2.5s.
func scanHosts() []hostScan {
	hs := remoteHosts()
	down := loadDown()
	res := make([]hostScan, len(hs))
	var wg sync.WaitGroup
	for i, h := range hs {
		res[i].Host = h
		if t, ok := down[h.Label]; ok && time.Since(t) < 5*time.Minute {
			continue
		}
		wg.Add(1)
		go func(i int, h hostInfo) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cancel()
			cmd := exec.CommandContext(ctx, rexBin(), "-S", h.Label, "--autostart=false", "do", "-e", scanLua, "--json")
			cmd.Env = withoutEnv("REX_BLOCK")
			out, err := cmd.Output()
			if err != nil {
				return
			}
			ss, err := decodeScan(out)
			if err != nil {
				return
			}
			res[i].Sessions, res[i].Up = ss, true
		}(i, h)
	}
	wg.Wait()
	changed := false
	for _, r := range res {
		t, was := down[r.Host.Label]
		switch {
		case r.Up && was:
			delete(down, r.Host.Label)
			changed = true
		case !r.Up && (!was || time.Since(t) >= 5*time.Minute):
			// Down (again): skip it for another five minutes.
			down[r.Host.Label] = time.Now()
			changed = true
		}
	}
	if changed {
		saveDown(down)
	}
	return res
}

func downFile() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "rexs", "down.json")
}

func loadDown() map[string]time.Time {
	m := map[string]time.Time{}
	if b, err := os.ReadFile(downFile()); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func saveDown(m map[string]time.Time) {
	f := downFile()
	if f == "" || os.MkdirAll(filepath.Dir(f), 0o755) != nil {
		return
	}
	b, _ := json.Marshal(m)
	tmp := f + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, f)
	}
}

// sessionState is the most urgent agent state in a session, "" for none.
func sessionState(s rxSession) string {
	st := ""
	for _, b := range s.Blocks {
		if b.App != "" {
			st = urgent(st, shownState(b))
		}
	}
	return st
}

// appClientOn finds, on the server `server` talks to, the app client with
// the same label as the local app client `local` (the Rex app connects to
// every host as itself).
func appClientOn(local string) string {
	saved := server
	server = ""
	label := ""
	for _, c := range clients() {
		if c.ID == local {
			label = c.Info.Label
		}
	}
	server = saved
	for _, c := range clients() {
		if c.Info.Kind == "app" && (label == "" || c.Info.Label == label) {
			return c.ID
		}
	}
	return ""
}
