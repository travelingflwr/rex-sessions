// rexs: a session switcher for Rex. It lists every session grouped by
// project and git worktree, with each tab and what its agents are doing,
// and jumps to the one you pick. Run `rexs open` (from a key binding) to
// float it over the left of the window; it closes when you pick something.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// version is set by the release build (-X main.version=vX.Y.Z).
var version = "dev"

const usage = `rexs: Rex Sessions, a switcher for every Rex session and agent

  rexs open       open the switcher beside this pane (a tab on iPhone and iPad)
                    --block B, --client C: from a Rex action's ctx
  rexs            run the text view in this pane
  rexs list       print the sessions as a tree (--json: everything, for a UI)
  rexs go SESSION [WINDOW [BLOCK]] [--host H] [--client C]
                  switch the app to a session, tab or pane
  rexs worktree ROOT BRANCH       new branch and worktree beside ROOT, with a session
  rexs session NAME [DIR]         new session (in DIR, else home)
  rexs peek BLOCK [--host H]      the last lines a pane shows
  rexs say BLOCK TEXT [--host H]  type TEXT into a pane and press Enter
  rexs doctor     check the setup, and say how to fix what isn't right
  rexs --version`

func main() {
	var err error
	switch arg(1) {
	case "open":
		err = openFloat()
	case "list":
		if arg(2) == "--json" {
			err = printJSON()
		} else {
			err = printTree()
		}
	case "go":
		err = goTo(os.Args[2:])
	case "worktree", "session", "peek", "say":
		err = command(arg(1), os.Args[2:])
	case "", "run":
		if arg(2) == "--client" && arg(3) != "" {
			os.Setenv("REXS_CLIENT", arg(3)) // the app that opened the switcher
		}
		err = run()
	case "doctor":
		err = doctor()
	case "-V", "--version", "version":
		fmt.Println("rexs", version)
	case "-h", "--help", "help":
		fmt.Println(usage)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", arg(1), usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rexs:", err)
		os.Exit(1)
	}
}

func arg(i int) string {
	if len(os.Args) > i {
		return os.Args[i]
	}
	return ""
}

func rex(args ...string) ([]byte, error) {
	if server != "" {
		args = append([]string{"-S", server}, args...)
	}
	out, err := exec.Command(rexBin(), args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return out, errors.New(msg)
	}
	return out, nil
}

func call(method string, args any, res any) error {
	body, _ := json.Marshal(args)
	out, err := rex("api", "call", method, string(body))
	if err != nil || res == nil {
		return err
	}
	return json.Unmarshal(out, res)
}

// openFloat floats the switcher over the left of the window this pane is
// in: a skinny column on a Mac or iPad, the whole window on a phone.
func openFloat() error {
	self, client := os.Getenv("REX_BLOCK"), ""
	for i := 2; i+1 < len(os.Args); i += 2 {
		switch os.Args[i] {
		case "--block":
			self = os.Args[i+1]
		case "--client":
			client = os.Args[i+1]
		}
	}
	if self == "" {
		return errors.New("run it from a Rex pane (REX_BLOCK isn't set)")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if client == "" {
		client = owner(self)
	}
	here := sessionOf(self)
	block := map[string]any{"block": map[string]any{
		"flavor": "com.superlogical.terminal.shell", "label": "sessions",
		"options": map[string]any{"command": floatCommand(exe, client, here)},
	}}
	// iPhone and iPad show a float as a tab of its own, and don't go to it: open a real tab
	// there, and ask the app to select it.
	if client != "" && clientPlatform(client) == "ios" && here != "" {
		body, _ := json.Marshal(map[string]any{"session_id": here, "focus": true, "window_label": "Rex Sessions", "layout": block})
		out, err := rex("api", "call", "session.new_window", string(body))
		if err != nil {
			return err
		}
		var res struct {
			WindowID string `json:"window_id"`
		}
		json.Unmarshal(out, &res)
		if res.WindowID == "" {
			return nil
		}
		return call("client.perform", map[string]any{"client_id": client, "action": "session.select",
			"args": map[string]string{"session_id": here, "window_id": res.WindowID}}, nil)
	}
	body, _ := json.Marshal(map[string]any{"bounds": []float64{0, 0, 0.21, 1}, "focus": true, "layout": block})
	_, err = rex("api", "call", "-s", self, "session.new_layer", string(body))
	return err
}

// owner is the client that owns a block: the app the person is using.
func owner(block string) string {
	var res struct {
		Block struct {
			Owner string `json:"owner"`
		} `json:"block"`
	}
	out, err := rex("api", "call", "-s", block, "session.describe_block", mustJSON(map[string]string{"block_id": block}))
	if err != nil || json.Unmarshal(out, &res) != nil {
		return ""
	}
	return res.Block.Owner
}

type client struct {
	ID   string `json:"client_id"`
	Info struct {
		Kind     string `json:"kind"`
		Platform string `json:"platform"`
		Label    string `json:"label"`
	} `json:"info"`
}

func clients() []client {
	var res struct {
		Clients []client `json:"clients"`
	}
	call("client.list", map[string]any{}, &res)
	return res.Clients
}

func clientPlatform(id string) string {
	for _, c := range clients() {
		if c.ID == id {
			return c.Info.Platform
		}
	}
	return ""
}

// show asks the app to show a session's tab: the app that owns this pane,
// or every app connected when that isn't known.
func show(sessionID, windowID string) error {
	if f := os.Getenv("REXS_DRY_RUN"); f != "" { // for tests: note the switch, don't make it
		return os.WriteFile(f, []byte(sessionID+" "+windowID+"\n"), 0o644)
	}
	var targets []string
	if server != "" { // another host: the same app, as that host knows it
		if c := appClientOn(os.Getenv("REXS_CLIENT")); c != "" {
			targets = []string{c}
		}
	} else if c := os.Getenv("REXS_CLIENT"); c != "" { // the app that opened the switcher
		targets = []string{c}
	} else if c := owner(os.Getenv("REX_BLOCK")); c != "" {
		targets = []string{c}
	} else {
		for _, c := range clients() {
			if c.Info.Kind == "app" {
				targets = append(targets, c.ID)
			}
		}
	}
	args := map[string]string{"session_id": sessionID}
	if windowID != "" {
		args["window_id"] = windowID
	}
	var last error = errors.New("no Rex app is connected")
	for _, c := range targets {
		last = call("client.perform", map[string]any{"client_id": c, "action": "session.select", "args": args}, nil)
		if last == nil {
			return nil
		}
	}
	return last
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func printTree() error {
	ss, err := scan()
	if err != nil {
		return err
	}
	for _, p := range build(ss) {
		fmt.Println(p.Name)
		for _, w := range p.Worktrees {
			fmt.Printf("  %s %s\n", branchLabel(w), w.Path)
			for _, s := range w.Sessions {
				fmt.Printf("    %s %s\n", s.Label, stateMark(s.State))
				for _, t := range s.Tabs {
					fmt.Printf("      %s %s\n", t.Name, stateMark(t.State))
				}
			}
		}
	}
	return nil
}

// The JSON a UI draws from: the spaces (a row per session), worktrees with
// no session yet, and the agents, the ones that need you first.
type jsonSpace struct {
	Session string  `json:"session"`
	Window  string  `json:"window"`
	Name    string  `json:"name"`
	Project string  `json:"project"`
	Root    string  `json:"root"`
	Branch  string  `json:"branch"`
	Dirty   bool    `json:"dirty"`
	State   string  `json:"state"`
	Here    bool    `json:"here"`
	PR      *prInfo `json:"pr,omitempty"`
	path    string  // the worktree, to look up its pull request
}

type jsonWorktree struct {
	Project string `json:"project"`
	Path    string `json:"path"`
	Branch  string `json:"branch"`
}

type jsonAgent struct {
	Block   string `json:"block"`
	Session string `json:"session"`
	Window  string `json:"window"`
	Group   string `json:"group"`
	Name    string `json:"name"`
	App     string `json:"app"`
	Icon    string `json:"icon"`
	IconPNG string `json:"icon_png,omitempty"`
	Tile    string `json:"icon_tile"`
	State   string `json:"state"`
	Msg     string `json:"msg,omitempty"`
	Age     string `json:"age"`
	Host    string `json:"host,omitempty"`
}

type jsonRemote struct {
	Label  string      `json:"label"`
	Icon   string      `json:"icon"`
	Spaces []jsonSpace `json:"spaces"`
}

func printJSON() error {
	remote := make(chan []hostScan, 1)
	go func() { remote <- scanHosts() }()
	ss, err := scan()
	if err != nil {
		return err
	}
	here := hereSession()
	var out struct {
		Host      string         `json:"host"`
		Spaces    []jsonSpace    `json:"spaces"`
		Worktrees []jsonWorktree `json:"worktrees"`
		Agents    []jsonAgent    `json:"agents"`
		Remotes   []jsonRemote   `json:"remotes"`
		Down      []string       `json:"down"`
	}
	out.Host = "This Mac"
	u := &ui{projects: build(ss)}
	u.flatten()
	names := map[string]string{}
	for _, r := range u.rows {
		switch r.kind {
		case "space":
			sp := jsonSpace{Session: r.sess.ID, Window: r.sess.Active, Name: spaceName(r), Project: r.project.Name,
				Root: r.project.Root, State: r.sess.State, Here: r.sess.ID == here}
			if r.project.Root != "" {
				sp.Branch, sp.Dirty, sp.path = r.wt.Branch, r.wt.Dirty, r.wt.Path
			}
			names[r.sess.ID] = sp.Name
			out.Spaces = append(out.Spaces, sp)
		case "worktree":
			out.Worktrees = append(out.Worktrees, jsonWorktree{Project: r.project.Name, Path: r.wt.Path, Branch: r.wt.Branch})
		}
	}
	// Pull requests for the branches here, asked while the other hosts answer.
	want := map[string]string{}
	for _, sp := range out.Spaces {
		if sp.path != "" {
			want[sp.path] = sp.Branch
		}
	}
	prs := make(chan map[string]*prInfo, 1)
	go func() { prs <- pullRequests(want) }()
	icons := map[string]string{}
	for _, a := range agents(ss) {
		group := names[a.Session.ID]
		if group == "" {
			group = a.Session.Label
		}
		out.Agents = append(out.Agents, agentJSON(a, group, "", icons))
	}
	for _, h := range <-remote {
		if !h.Up {
			out.Down = append(out.Down, h.Host.Label)
			continue
		}
		r := jsonRemote{Label: h.Host.Label, Icon: h.Host.Icon}
		label := map[string]string{}
		for _, s := range h.Sessions {
			r.Spaces = append(r.Spaces, jsonSpace{Session: s.ID, Window: s.Active, Name: s.Label, State: sessionState(s)})
			label[s.ID] = s.Label
		}
		for _, a := range agents(h.Sessions) {
			out.Agents = append(out.Agents, agentJSON(a, h.Host.Label+" · "+label[a.Session.ID], h.Host.Label, icons))
		}
		out.Remotes = append(out.Remotes, r)
	}
	found := <-prs
	for i := range out.Spaces {
		out.Spaces[i].PR = found[out.Spaces[i].path]
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	saveLast(b)
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

// goTo switches an app to a session, and to a tab and pane in it.
func goTo(args []string) error {
	var pos []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--client" && i+1 < len(args) {
			os.Setenv("REXS_CLIENT", args[i+1])
			i++
			continue
		}
		if args[i] == "--host" && i+1 < len(args) {
			server = args[i+1]
			i++
			continue
		}
		pos = append(pos, args[i])
	}
	if len(pos) == 0 {
		return errors.New("go needs a session")
	}
	window, block := "", ""
	if len(pos) > 1 {
		window = pos[1]
	}
	if len(pos) > 2 {
		block = pos[2]
	}
	if block != "" && os.Getenv("REXS_DRY_RUN") == "" {
		call("session.focus_block", map[string]string{"session_id": pos[0], "block_id": block}, nil)
	}
	return show(pos[0], window)
}

// floatCommand is what the switcher runs: the Rune view (rexs-ui) where
// it's installed, else rexs's own text view. REXS_UI=text, or a file
// ~/.config/rexs/ui saying "text", picks the text view anyway.
func floatCommand(exe, client, here string) []string {
	env := []string{"/usr/bin/env", "REXS_HERE=" + here, "REXS_CLIENT=" + client}
	ui := os.Getenv("REXS_UI")
	if ui == "" {
		home, _ := os.UserHomeDir()
		if b, err := os.ReadFile(filepath.Join(home, ".config", "rexs", "ui")); err == nil {
			ui = strings.TrimSpace(string(b))
		}
	}
	if pane := uiBin(exe); ui != "text" && pane != "" {
		// The view scales with the terminal's text: 18.05 points of cell height is 100%.
		env = append(env, "REXS_BIN="+exe, "REXS_ZOOM_CELL=18.05")
		if font := rexDefault("Workspace.terminalFontName"); font != "" {
			env = append(env, "REXS_FONT="+font)
		}
		return append(env, pane)
	}
	return append(env, exe, "run", "--client", client)
}

// uiBin finds the Rune view: $REXS_UI_BIN, rexs-ui beside this program,
// or on PATH. "" when it isn't installed.
func uiBin(exe string) string {
	if b := os.Getenv("REXS_UI_BIN"); b != "" {
		return b
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if b := filepath.Join(filepath.Dir(exe), "rexs-ui"); fileExists(b) {
		return b
	}
	if b, err := exec.LookPath("rexs-ui"); err == nil {
		return b
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// sessionOf is the session a block is in, or "".
func sessionOf(block string) string {
	var res struct {
		SessionID string `json:"session_id"`
	}
	if out, err := rex("api", "call", "-s", block, "session.view", "{}"); err == nil {
		json.Unmarshal(out, &res)
	}
	return res.SessionID
}

// rexDefault reads one of the Mac app's preferences, or "".
func rexDefault(key string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.Command("/usr/bin/defaults", "read", "com.superlogical.rex", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// withoutEnv is this process's environment without the named variables.
func withoutEnv(names ...string) []string {
	var env []string
outer:
	for _, kv := range os.Environ() {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue outer
			}
		}
		env = append(env, kv)
	}
	return env
}

// agentJSON is one agent for a UI; icons caches icon paths by name.
func agentJSON(a agent, group, host string, icons map[string]string) jsonAgent {
	icon := iconFor(a.App, a.Process)
	if _, ok := icons[icon]; !ok {
		icons[icon] = squareIcon(icon)
	}
	age := ago(a.Updated)
	if age == "now" {
		age = "<1m"
	}
	state := a.Shown
	if state == "" {
		state = "idle"
	}
	tile, _ := tileFor(icon)
	return jsonAgent{Block: a.ID, Session: a.Session.ID, Window: a.Window, Group: group, Name: a.name(),
		App: a.App, Icon: icon, IconPNG: icons[icon], Tile: tile, State: state, Msg: a.Msg, Age: age, Host: host}
}

// saveLast keeps the latest list --json in the cache, so a UI can paint it
// the moment it opens, before its own first scan answers.
func saveLast(b []byte) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return
	}
	f := filepath.Join(dir, "rexs", "last.json")
	if os.MkdirAll(filepath.Dir(f), 0o755) != nil {
		return
	}
	tmp := fmt.Sprintf("%s.%d", f, os.Getpid())
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, f)
	}
}
