package main

// Scanning: one Lua script, run with `rex do`, reads every session's tabs
// and every pane's folder, program and agent status in one round trip.
// Then the sessions are grouped by git: project → worktree → session.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const scanLua = `
local out = {}
local list = rex.call("session.list") or {sessions = {}}
for i, s in ipairs(list.sessions) do
  local attached = s.session_id ~= rex.session_id and rex.call("session.attach", {session_id = s.session_id})
  local v = rex.call("session.view", {session_id = s.session_id})
  local bl = rex.call("session.list_blocks", {session_id = s.session_id})
  local sess = {id = s.session_id, label = s.label, order = i,
    active = v and v.active_window_id, windows = {}, blocks = {}}
  for _, w in ipairs(v and v.windows or {}) do
    sess.windows[#sess.windows + 1] = {id = w.window_id, label = w.label, focused = w.focused_block_id}
  end
  for _, b in ipairs(bl and bl.blocks or {}) do
    local e = {id = b.block_id, label = b.label, window = b.window_id, placement = b.placement}
    if b.creator_name == "com.superlogical.terminal" then
      local function m(n)
        return rex.call("block.method", {session_id = s.session_id, block_id = b.block_id, method = n})
      end
      local pr = m("process")
      local fg = pr and pr.foreground
      e.cwd = fg and fg.cwd
      e.process = fg and fg.name
      local st = m("program_status")
      local rec = st and st.records and st.records[1]
      if rec then
        e.app = rec.effective_app or rec.app
        e.state = rec.state
        e.updated = rec.updated_at
        e.msg = rec.msg
        e.kind = rec.kind
      end
      local t = m("title")
      e.title = t and t.title
    end
    sess.blocks[#sess.blocks + 1] = e
  end
  if attached then rex.call("session.detach", {session_id = s.session_id}) end
  out[#out + 1] = sess
end
return out
`

type rxWindow struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Focused string `json:"focused"`
}

type rxBlock struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Window    string    `json:"window"`
	Placement string    `json:"placement"`
	Cwd       string    `json:"cwd"`
	Process   string    `json:"process"`
	App       string    `json:"app"`
	State     string    `json:"state"`
	Updated   time.Time `json:"updated"`
	Title     string    `json:"title"`
	Msg       string    `json:"msg"`
	Kind      string    `json:"kind"`
}

type rxSession struct {
	ID      string     `json:"id"`
	Label   string     `json:"label"`
	Order   int        `json:"order"`
	Active  string     `json:"active"`
	Windows []rxWindow `json:"windows"`
	Blocks  []rxBlock  `json:"blocks"`
}

// scan reads every session from Rex.
func scan() ([]rxSession, error) {
	// The scan covers every session, so it names no block: a float's own
	// block can be one rex won't look up, and REX_BLOCK would make it fail.
	cmd := exec.Command(rexBin(), "--autostart=false", "do", "-e", scanLua, "--json")
	cmd.Env = withoutEnv("REX_BLOCK")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return decodeScan(out)
}

// emptyList matches a list field that Lua, with nothing in it, sent as {}.
var emptyList = regexp.MustCompile(`"(blocks|windows)":\s*\{\s*\}`)

// decodeScan reads a scan's JSON. Lua sends an empty table as {}, which may
// stand for the whole (empty) list or a session's empty blocks or windows.
func decodeScan(out []byte) ([]rxSession, error) {
	if strings.TrimSpace(string(out)) == "{}" {
		return nil, nil
	}
	out = emptyList.ReplaceAll(out, []byte(`"$1":[]`))
	var ss []rxSession
	if err := json.Unmarshal(out, &ss); err != nil {
		return nil, err
	}
	return ss, nil
}

func rexBin() string {
	if b := os.Getenv("REXS_REX"); b != "" {
		return b
	}
	if b, err := exec.LookPath("rex"); err == nil {
		return b
	}
	// Rex runs actions with a short PATH: look where rex is installed.
	if home, err := os.UserHomeDir(); err == nil {
		for _, p := range []string{
			filepath.Join(home, ".local/bin/rex"),
			filepath.Join(home, "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"),
			"/opt/homebrew/bin/rex",
			"/usr/local/bin/rex",
		} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return "rex"
}

// The tree.

type project struct {
	Name      string // the repo's folder name, or "Other"
	Root      string // the main worktree, "" for Other
	Worktrees []*worktree
}

type worktree struct {
	Path     string
	Branch   string
	Dirty    bool
	Main     bool
	Sessions []*session
}

type session struct {
	rxSession
	Dir   string // the folder most of its panes are in
	Tabs  []tab
	State string // the most urgent agent state in it
}

type tab struct {
	ID, Name string
	State    string
	Active   bool
}

// stateRank orders agent states: what needs you first.
var stateRank = map[string]int{"blocked": 0, "error": 1, "working": 2, "done": 3, "": 9}

func urgent(a, b string) string {
	if stateRank[b] < stateRank[a] {
		return b
	}
	return a
}

// shownState is a pane's agent state worth showing: done fades after a
// while, and idle isn't shown.
func shownState(b rxBlock) string {
	switch b.State {
	case "working", "blocked", "error":
		return b.State
	case "done":
		if time.Since(b.Updated) < 2*time.Hour {
			return "done"
		}
	}
	return ""
}

// build groups sessions into projects and worktrees.
func build(ss []rxSession) []*project {
	git := newGitCache()
	projects := map[string]*project{}
	var order []string
	add := func(key string, p *project) *project {
		if q, ok := projects[key]; ok {
			return q
		}
		projects[key] = p
		order = append(order, key)
		return p
	}
	for _, rs := range ss {
		s := &session{rxSession: rs}
		s.Dir = mainDir(rs)
		for _, w := range rs.Windows {
			t := tab{ID: w.ID, Name: tabName(w, rs.Blocks), Active: w.ID == rs.Active}
			for _, b := range rs.Blocks {
				if b.Window == w.ID {
					t.State = urgent(t.State, shownState(b))
				}
			}
			s.State = urgent(s.State, t.State)
			s.Tabs = append(s.Tabs, t)
		}
		info := git.info(s.Dir)
		if info.root == "" {
			p := add("~other", &project{Name: "Other"})
			wt := p.find(s.Dir, func() *worktree { return &worktree{Path: s.Dir} })
			wt.Sessions = append(wt.Sessions, s)
			continue
		}
		p := add(info.common, &project{Name: filepath.Base(info.mainRoot), Root: info.mainRoot})
		wt := p.find(info.root, func() *worktree {
			return &worktree{Path: info.root, Branch: info.branch, Dirty: info.dirty, Main: info.root == info.mainRoot}
		})
		wt.Sessions = append(wt.Sessions, s)
	}
	// Worktrees git knows about but no session is in yet.
	for _, key := range order {
		p := projects[key]
		if p.Root == "" {
			continue
		}
		for _, w := range git.worktrees(p.Root) {
			p.find(w.path, func() *worktree { return &worktree{Path: w.path, Branch: w.branch, Main: w.path == p.Root} })
		}
		sort.SliceStable(p.Worktrees, func(i, j int) bool {
			if p.Worktrees[i].Main != p.Worktrees[j].Main {
				return p.Worktrees[i].Main
			}
			return p.Worktrees[i].Branch < p.Worktrees[j].Branch
		})
	}
	var out []*project
	for _, key := range order {
		out = append(out, projects[key])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[j].Root == "" && out[i].Root != "" })
	return out
}

func (p *project) find(path string, make func() *worktree) *worktree {
	for _, w := range p.Worktrees {
		if w.Path == path {
			return w
		}
	}
	w := make()
	p.Worktrees = append(p.Worktrees, w)
	return w
}

// mainDir is the folder most of a session's panes are in.
func mainDir(s rxSession) string {
	count := map[string]int{}
	best := ""
	for _, b := range s.Blocks {
		if b.Cwd == "" {
			continue
		}
		count[b.Cwd]++
		if count[b.Cwd] > count[best] {
			best = b.Cwd
		}
	}
	return best
}

// tabName is what a tab is called: its label if someone set one, else its
// focused pane's title or program.
func tabName(w rxWindow, blocks []rxBlock) string {
	if w.Label != "" && !strings.HasPrefix(w.Label, "Window ") {
		return w.Label
	}
	for _, b := range blocks {
		if b.ID != w.Focused {
			continue
		}
		t := strings.TrimSpace(strings.TrimLeft(b.Title, "✳✶✻✽✢·*⠀⠁⠂⠄⡀⢀⠠⠐⠈ "))
		switch {
		case b.App == "claude-code":
			if t != "" && !strings.EqualFold(t, "claude code") {
				return "claude · " + t
			}
			return "claude"
		case b.App != "":
			return b.App
		case t != "":
			return t
		case b.Process != "":
			return b.Process
		case b.Label != "":
			return b.Label
		}
	}
	return "tab"
}

// git: what a folder belongs to, cached for a few seconds.

type gitInfo struct {
	root, mainRoot, common, branch string
	dirty                          bool
}

type wtInfo struct{ path, branch string }

type gitCache struct{}

var (
	gitMu    sync.Mutex
	gitInfos = map[string]gitInfo{}
	gitAt    = map[string]time.Time{}
	gitWTs   = map[string][]wtInfo{}
)

func newGitCache() *gitCache { return &gitCache{} }

func (g *gitCache) info(dir string) gitInfo {
	if dir == "" {
		return gitInfo{}
	}
	gitMu.Lock()
	if i, ok := gitInfos[dir]; ok && time.Since(gitAt[dir]) < 10*time.Second {
		gitMu.Unlock()
		return i
	}
	gitMu.Unlock()
	var i gitInfo
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel", "--git-common-dir", "--abbrev-ref", "HEAD").Output()
	if err == nil {
		f := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(f) == 3 {
			i.root, i.branch = f[0], f[2]
			common := f[1]
			if !filepath.IsAbs(common) {
				common = filepath.Join(dir, common)
			}
			i.common = filepath.Clean(common)
			i.mainRoot = filepath.Dir(i.common)
			if filepath.Base(i.common) != ".git" { // a bare repo
				i.mainRoot = i.common
			}
			st, _ := exec.Command("git", "-C", i.root, "status", "--porcelain", "-uno").Output()
			i.dirty = len(strings.TrimSpace(string(st))) > 0
		}
	}
	gitMu.Lock()
	gitInfos[dir], gitAt[dir] = i, time.Now()
	gitMu.Unlock()
	return i
}

func (g *gitCache) worktrees(root string) []wtInfo {
	gitMu.Lock()
	if w, ok := gitWTs[root]; ok && time.Since(gitAt["wt:"+root]) < 10*time.Second {
		gitMu.Unlock()
		return w
	}
	gitMu.Unlock()
	out, err := exec.Command("git", "-C", root, "worktree", "list", "--porcelain").Output()
	var ws []wtInfo
	if err == nil {
		var cur wtInfo
		for _, line := range strings.Split(string(out), "\n") {
			switch {
			case strings.HasPrefix(line, "worktree "):
				cur = wtInfo{path: strings.TrimPrefix(line, "worktree ")}
			case strings.HasPrefix(line, "branch "):
				cur.branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
			case line == "" && cur.path != "":
				ws = append(ws, cur)
				cur = wtInfo{}
			}
		}
	}
	gitMu.Lock()
	gitWTs[root], gitAt["wt:"+root] = ws, time.Now()
	gitMu.Unlock()
	return ws
}

// forgetGit drops cached git answers, after a worktree is added.
func forgetGit() {
	gitMu.Lock()
	gitInfos, gitAt, gitWTs = map[string]gitInfo{}, map[string]time.Time{}, map[string][]wtInfo{}
	gitMu.Unlock()
}

// An agent is a pane whose program reports its status: Claude Code, Codex
// and the like.
type agent struct {
	rxBlock
	Session *rxSession
	TabName string
	Shown   string // the state to show; "" is idle
}

// agents lists every agent, the ones that need you first, then the most
// recently active.
func agents(ss []rxSession) []agent {
	var out []agent
	for i := range ss {
		s := &ss[i]
		for _, b := range s.Blocks {
			if b.App == "" {
				continue
			}
			a := agent{rxBlock: b, Session: s, Shown: shownState(b)}
			for _, w := range s.Windows {
				if w.ID == b.Window {
					a.TabName = tabName(w, s.Blocks)
				}
			}
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := stateRank[out[i].Shown], stateRank[out[j].Shown]
		if ri != rj {
			return ri < rj
		}
		return out[i].Updated.After(out[j].Updated)
	})
	return out
}

// name is what an agent is working on: the title it set, else its app.
func (a agent) name() string {
	t := strings.TrimSpace(strings.TrimLeft(a.Title, "✳✶✻✽✢·*⠀⠁⠂⠄⡀⢀⠠⠐⠈ "))
	switch strings.ToLower(t) {
	case "", "claude", "claude code", "codex", "shell":
		return a.Session.Label
	}
	return t
}

func (a agent) short() string {
	switch a.App {
	case "claude-code":
		return "claude"
	}
	return a.App
}

// ago is how long since t, briefly: now, 5m, 2h, 3d.
func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}
