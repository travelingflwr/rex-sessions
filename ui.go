package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/term"
)

// A row in the list: a project, a worktree, a session or a tab.
type row struct {
	kind    string // "project", "worktree", "session", "tab"
	project *project
	wt      *worktree
	sess    *session
	tab     *tab
}

type ui struct {
	projects []*project
	rows     []row
	agents   []agent
	cur      int             // over rows, then agents
	top      int             // first session row shown
	atop     int             // first agent shown
	hits     []int           // screen row → item under it, -1 for none
	folded   map[string]bool // project name → folded
	here     string          // this pane's session
	w, h     int
	toast    string
	toastAt  time.Time
	prompt   string // the branch name being typed for a new worktree
	typing   bool
	quit     bool
	frame    int // the spinner's frame
	out      *bufio.Writer
	scanned  time.Time
	err      error
}

func run() error {
	fd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, old)
	u := &ui{folded: map[string]bool{}, out: bufio.NewWriter(os.Stdout)}
	u.here = hereSession()
	// Alternate screen, no cursor, mouse clicks (SGR).
	u.out.WriteString("\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h")
	defer func() {
		u.out.WriteString("\x1b[?1000l\x1b[?1006l\x1b[?25h\x1b[?1049l")
		u.out.Flush()
	}()

	keys := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(keys)
				return
			}
			keys <- append([]byte(nil), buf[:n]...)
		}
	}()
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	spin := time.NewTicker(150 * time.Millisecond)
	defer spin.Stop()

	icons.load()
	u.refresh(true)
	u.draw()
	for !u.quit {
		select {
		case b, ok := <-keys:
			if !ok {
				return nil
			}
			u.input(b)
		case <-resize:
		case <-tick.C:
			u.refresh(false)
		case <-spin.C:
			if !u.anyWorking() {
				continue
			}
			u.frame++
		}
		if !u.quit {
			u.draw()
		}
	}
	return nil
}

func hereSession() string {
	if s := os.Getenv("REXS_HERE"); s != "" {
		return s
	}
	b := os.Getenv("REX_BLOCK")
	if b == "" {
		return ""
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	out, err := rex("api", "call", "-s", b, "session.view", "{}")
	if err == nil {
		json.Unmarshal(out, &res)
	}
	return res.SessionID
}

// refresh scans Rex again and rebuilds the rows, keeping the cursor on the
// same thing.
func (u *ui) refresh(first bool) {
	ss, err := scan()
	u.err = err
	if err != nil {
		return
	}
	keep := u.curKey()
	u.projects = build(ss)
	u.agents = agents(ss)
	u.flatten()
	if first {
		// Start on the session this pane is in.
		for i, r := range u.rows {
			if r.kind == "space" && r.sess.ID == u.here {
				u.cur = i
			}
		}
		return
	}
	for i := 0; i < u.total(); i++ {
		if u.keyAt(i) == keep {
			u.cur = i
			return
		}
	}
	u.cur = max(min(u.cur, u.total()-1), 0)
}

func (u *ui) total() int { return len(u.rows) + len(u.agents) }

func (u *ui) keyAt(i int) string {
	if i < len(u.rows) {
		return u.rows[i].key()
	}
	if j := i - len(u.rows); j < len(u.agents) {
		return "a:" + u.agents[j].ID
	}
	return ""
}

func (u *ui) curKey() string { return u.keyAt(u.cur) }

// curAgent is the agent under the cursor, if it's in the bottom half.
func (u *ui) curAgent() *agent {
	if j := u.cur - len(u.rows); j >= 0 && j < len(u.agents) {
		return &u.agents[j]
	}
	return nil
}

func (r row) key() string {
	switch r.kind {
	case "host":
		return "h"
	case "worktree":
		return "w:" + r.wt.Path
	case "space":
		return "s:" + r.sess.ID
	}
	return ""
}

// flatten lays out the top half: a host header, then a row per session
// (a "space"), then worktrees no session is in yet.
func (u *ui) flatten() {
	u.rows = u.rows[:0]
	u.rows = append(u.rows, row{kind: "host"})
	var empty []row
	for _, p := range u.projects {
		for _, w := range p.Worktrees {
			for _, s := range w.Sessions {
				u.rows = append(u.rows, row{kind: "space", project: p, wt: w, sess: s})
			}
			if len(w.Sessions) == 0 && p.Root != "" {
				empty = append(empty, row{kind: "worktree", project: p, wt: w})
			}
		}
	}
	u.rows = append(u.rows, empty...)
}

// spaceName is what a session's row is called: its project, or its own
// label when it isn't in a git project or shares a worktree with others.
func spaceName(r row) string {
	if r.project.Root == "" || len(r.wt.Sessions) > 1 {
		return r.sess.Label
	}
	return r.project.Name
}

func (u *ui) say(s string) { u.toast, u.toastAt = s, time.Now() }

var mouseRe = regexp.MustCompile(`^\x1b\[<(\d+);(\d+);(\d+)([Mm])`)

func (u *ui) input(b []byte) {
	for len(b) > 0 {
		if m := mouseRe.FindSubmatch(b); m != nil {
			btn, _ := strconv.Atoi(string(m[1]))
			y, _ := strconv.Atoi(string(m[3]))
			if m[4][0] == 'M' && btn == 0 {
				u.click(y)
			} else if btn == 64 {
				u.move(-1)
			} else if btn == 65 {
				u.move(1)
			}
			b = b[len(m[0]):]
			continue
		}
		k, n := readKey(b)
		b = b[n:]
		if u.typing {
			u.typeKey(k)
			continue
		}
		u.key(k)
	}
}

func readKey(b []byte) (string, int) {
	switch {
	case len(b) >= 3 && b[0] == 0x1b && b[1] == '[':
		switch b[2] {
		case 'A':
			return "up", 3
		case 'B':
			return "down", 3
		case 'C':
			return "right", 3
		case 'D':
			return "left", 3
		}
		return "", 3
	case b[0] == 0x1b:
		return "esc", 1
	case b[0] == '\r' || b[0] == '\n':
		return "enter", 1
	case b[0] == 0x7f || b[0] == 0x08:
		return "backspace", 1
	case b[0] == 0x03:
		return "ctrl-c", 1
	}
	r := []rune(string(b))
	if len(r) == 0 {
		return "", len(b)
	}
	return string(r[0]), len(string(r[0]))
}

func (u *ui) key(k string) {
	switch k {
	case "q", "esc", "ctrl-c":
		u.quit = true
	case "j", "down":
		u.move(1)
	case "k", "up":
		u.move(-1)
	case "enter", "l":
		u.activate()
	case "n":
		if p := u.curProject(); p == nil || p.Root == "" {
			u.say("Pick a project to add a worktree to")
		} else {
			u.typing, u.prompt = true, ""
		}
	case "r":
		forgetGit()
		u.refresh(false)
	case "\t", "a":
		// Hop between the halves.
		if u.curAgent() != nil || len(u.agents) == 0 {
			u.cur = 0
			for i, r := range u.rows {
				if r.kind == "space" && r.sess.ID == u.here {
					u.cur = i
				}
			}
		} else {
			u.cur = len(u.rows)
		}
	}
}

func (u *ui) move(d int) {
	u.cur = max(0, min(u.total()-1, u.cur+d))
}

func (u *ui) click(y int) {
	if y-1 < 0 || y-1 >= len(u.hits) {
		return
	}
	i := u.hits[y-1]
	if i < 0 {
		return
	}
	u.cur = i
	u.activate()
}

func (u *ui) curProject() *project {
	if u.cur >= 0 && u.cur < len(u.rows) && u.rows[u.cur].project != nil {
		return u.rows[u.cur].project
	}
	// On the host row or an agent: the first project there is.
	for _, p := range u.projects {
		if p.Root != "" {
			return p
		}
	}
	return nil
}

// activate goes to what's under the cursor.
func (u *ui) activate() {
	if a := u.curAgent(); a != nil {
		u.jumpAgent(a)
		return
	}
	if u.cur < 0 || u.cur >= len(u.rows) {
		return
	}
	r := u.rows[u.cur]
	switch r.kind {
	case "worktree":
		u.newSession(r.project, r.wt.Path, r.wt.Branch)
	case "space":
		u.jump(r.sess, r.sess.Active)
	}
}

// jumpAgent goes to an agent's pane: its session, its tab, the pane focused.
func (u *ui) jumpAgent(a *agent) {
	if os.Getenv("REXS_DRY_RUN") == "" {
		call("session.focus_block", map[string]string{"session_id": a.Session.ID, "block_id": a.ID}, nil)
	}
	if err := show(a.Session.ID, a.Window); err != nil {
		u.say("Couldn't switch: " + err.Error())
		return
	}
	u.quit = true
}

func (u *ui) jump(s *session, window string) {
	if err := show(s.ID, window); err != nil {
		u.say("Couldn't switch: " + err.Error())
		return
	}
	u.quit = true
}

// newSession starts a session in a folder and goes to it.
func (u *ui) newSession(p *project, dir, branch string) {
	label := p.Name
	if branch != "" && dir != p.Root {
		label = p.Name + "/" + branch
	}
	out, err := rex("new", label, "--cwd", dir)
	if err != nil {
		u.say("Couldn't start a session: " + err.Error())
		return
	}
	id := strings.TrimSpace(string(out))
	if err := show(id, ""); err != nil {
		u.say("Started " + label + "; switch to it in Rex")
		u.refresh(false)
		return
	}
	u.quit = true
}

func (u *ui) typeKey(k string) {
	switch k {
	case "esc", "ctrl-c":
		u.typing = false
	case "enter":
		u.typing = false
		u.addWorktree(strings.TrimSpace(u.prompt))
	case "backspace":
		if r := []rune(u.prompt); len(r) > 0 {
			u.prompt = string(r[:len(r)-1])
		}
	default:
		if len([]rune(k)) == 1 && k >= " " {
			u.prompt += k
		}
	}
}

var branchOK = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// addWorktree makes a branch and a worktree beside the project's folder,
// then a session in it.
func (u *ui) addWorktree(branch string) {
	p := u.curProject()
	if branch == "" || p == nil || p.Root == "" {
		return
	}
	if !branchOK.MatchString(branch) || strings.HasPrefix(branch, "-") {
		u.say("A branch name can't have spaces or start with -")
		return
	}
	dir := filepath.Join(filepath.Dir(p.Root), p.Name+"-"+strings.ReplaceAll(branch, "/", "-"))
	cmd := exec.Command("git", "-C", p.Root, "worktree", "add", "-b", branch, dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		// The branch may exist already: check it out instead.
		cmd = exec.Command("git", "-C", p.Root, "worktree", "add", dir, branch)
		if out2, err2 := cmd.CombinedOutput(); err2 != nil {
			u.say("git: " + lastLine(string(out)+string(out2)))
			return
		}
	}
	forgetGit()
	u.newSession(p, dir, branch)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimPrefix(lines[len(lines)-1], "fatal: ")
}

// Drawing.

const headerRows = 0

// The marks for agent states, as Herdr shows them: a pill when an agent
// needs you, a spinner while it works, a dot when it's done.
var spinner = []string{"◜", "◠", "◝", "◞", "◡", "◟"}

func (u *ui) stateMark(state string) (string, int) {
	switch state {
	case "blocked":
		return "\x1b[38;5;214;48;5;58m Needs you \x1b[0m", 11
	case "error":
		return "\x1b[38;5;203;48;5;52m Error \x1b[0m", 7
	case "working":
		return "\x1b[38;5;111m" + spinner[u.frame%len(spinner)] + "\x1b[0m", 1
	case "done":
		return "\x1b[38;5;114m●\x1b[0m", 1
	case "idle":
		return "\x1b[90m○\x1b[0m", 1
	}
	return "", 0
}

func stateMark(s string) string {
	return map[string]string{"blocked": "▲", "error": "✖", "working": "●", "done": "✔"}[s]
}

func branchLabel(w *worktree) string {
	b := w.Branch
	if b == "" {
		b = filepath.Base(w.Path)
	}
	if w.Dirty {
		b += " •"
	}
	return "⎇ " + b
}

// badgeColors are the letter badges' colors, picked by the project's name.
var badgeColors = []int{36, 166, 68, 71, 98, 131, 30, 136}

func badge(name string) string {
	h := 0
	for _, c := range name {
		h = h*31 + int(c)
	}
	letter := "?"
	for _, c := range name {
		if c != '.' && c != '-' && c != '_' {
			letter = strings.ToUpper(string(c))
			break
		}
	}
	return fmt.Sprintf("\x1b[1;97;48;5;%dm %s \x1b[0m", badgeColors[(h%len(badgeColors)+len(badgeColors))%len(badgeColors)], letter)
}

// line is one row of the screen: left text, right text, and whether the
// cursor is on it.
func (u *ui) line(left, right string, rightW int, sel bool, item int) {
	w := u.w
	room := w - 2 - rightW
	if rightW > 0 {
		room--
	}
	l := clip(left, room)
	pad := w - 1 - visible(l) - rightW
	text := l + strings.Repeat(" ", max(pad, 0)) + right + " "
	if sel {
		bg := "\x1b[48;5;236m"
		text = bg + strings.ReplaceAll(text, "\x1b[0m", "\x1b[0m"+bg) + "\x1b[0m"
	}
	u.out.WriteString("\x1b[2K" + text + "\r\n")
	u.hits = append(u.hits, item)
}

func (u *ui) blank() { u.line("", "", 0, false, -1) }

func (u *ui) draw() {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w < 10 {
		w, h = 30, 24
	}
	u.w, u.h = w, h
	o := u.out
	o.WriteString("\x1b[?2026h\x1b[H")
	u.hits = u.hits[:0]

	// Spaces take what they need, up to half; agents get the rest.
	body := h - 1
	topH := min(len(u.rows)+2, max(body/2, 6))
	botH := body - topH
	u.blank()
	u.line(" \x1b[90mRex Sessions\x1b[0m", "\x1b[90m+\x1b[0m", 1, false, -1)
	rowsH := topH - 2
	if u.cur < len(u.rows) {
		if u.cur < u.top {
			u.top = u.cur
		}
		if u.cur >= u.top+rowsH {
			u.top = u.cur - rowsH + 1
		}
	}
	u.top = max(min(u.top, len(u.rows)-rowsH), 0)
	for i := 0; i < rowsH; i++ {
		j := u.top + i
		if j >= len(u.rows) {
			u.blank()
			continue
		}
		u.rowLine(u.rows[j], j == u.cur, j)
	}

	// Agents, under the name of the space they're in.
	o.WriteString("\x1b[2K \x1b[38;5;238m" + strings.Repeat("─", max(w-2, 1)) + "\x1b[0m\r\n")
	u.hits = append(u.hits, -1)
	u.blank()
	u.line(" \x1b[90mAgents\x1b[0m", "", 0, false, -1)
	used := 3
	type item struct {
		head string
		k    int
	}
	var items []item
	last := ""
	for k, a := range u.agents {
		g := a.Session.Label
		if sp := u.spaceOf(a.Session.ID); sp != "" {
			g = sp
		}
		if g != last {
			items = append(items, item{head: g, k: -1})
			last = g
		}
		items = append(items, item{k: k})
	}
	// Scroll so the cursor's agent shows.
	start := 0
	room := botH - used - 1
	if a := u.curAgent(); a != nil {
		k := u.cur - len(u.rows)
		for i, it := range items {
			if it.k == k && i >= room {
				start = i - room + 1
			}
		}
	}
	if len(u.agents) == 0 {
		u.line("   \x1b[90mNo agents running\x1b[0m", "", 0, false, -1)
		used++
	}
	for i := start; i < len(items) && used < botH-1; i++ {
		it := items[i]
		if it.head != "" {
			if i > start {
				u.blank()
				used++
				if used >= botH-1 {
					break
				}
			}
			u.line("   \x1b[90m"+it.head+"\x1b[0m", "", 0, false, -1)
		} else {
			u.agentLine(u.agents[it.k], len(u.rows)+it.k == u.cur, len(u.rows)+it.k)
		}
		used++
	}
	for ; used < botH-1; used++ {
		u.blank()
	}
	o.WriteString("\x1b[2K")
	switch {
	case u.typing:
		o.WriteString(" New branch: " + u.prompt + "\x1b[7m \x1b[0m")
	case u.err != nil:
		o.WriteString(" \x1b[31m" + clip(u.err.Error(), w-2) + "\x1b[0m")
	case u.toast != "" && time.Since(u.toastAt) < 4*time.Second:
		o.WriteString(" \x1b[33m" + clip(u.toast, w-2) + "\x1b[0m")
	default:
		o.WriteString(" \x1b[90m" + clip("↵ go · tab agents · n worktree · q close", w-2) + "\x1b[0m")
	}
	o.WriteString(icons.flush())
	o.WriteString("\x1b[?2026l")
	o.Flush()
}

// spaceOf is the name of the space a session's row shows.
func (u *ui) spaceOf(id string) string {
	for _, r := range u.rows {
		if r.kind == "space" && r.sess.ID == id {
			return spaceName(r)
		}
	}
	return ""
}

func (u *ui) rowLine(r row, sel bool, item int) {
	switch r.kind {
	case "host":
		u.line(" \x1b[90m▭ This Mac\x1b[0m", "\x1b[38;5;114m●\x1b[0m", 1, false, -1)
	case "space":
		name := spaceName(r)
		if r.sess.ID == u.here {
			name += " \x1b[90m◂\x1b[0m"
		}
		left := "   " + badge(spaceName(r)) + " " + "\x1b[97m" + name + "\x1b[0m"
		var right []string
		rw := 0
		if r.project.Root != "" {
			b := r.wt.Branch
			right = append(right, "\x1b[90m"+b+"\x1b[0m")
			rw += len([]rune(b))
			if r.wt.Dirty {
				right = append(right, "\x1b[38;5;180m●\x1b[0m")
				rw += 2
			}
		}
		if m, mw := u.stateMark(r.sess.State); mw > 0 {
			right = append(right, m)
			rw += mw + 1
		}
		u.line(left, strings.Join(right, " "), rw, sel, item)
	case "worktree":
		left := "   \x1b[90m+ " + r.project.Name + "\x1b[0m"
		u.line(left, "\x1b[90m"+r.wt.Branch+"\x1b[0m", len([]rune(r.wt.Branch)), sel, item)
	}
}

// appIcon marks which agent it is: Claude's orange spark, Codex's cloud.
func appIcon(app string) string {
	switch app {
	case "claude-code":
		return "\x1b[38;5;173m✳\x1b[0m"
	case "codex":
		return "\x1b[38;5;111m◎\x1b[0m"
	}
	return "\x1b[90m◆\x1b[0m"
}

func (u *ui) agentLine(a agent, sel bool, item int) {
	state := a.Shown
	if state == "" {
		state = "idle"
	}
	nameColor := "\x1b[97m"
	if state == "idle" {
		nameColor = "\x1b[37m"
	}
	icon := icons.cell(iconFor(a.App, a.Process))
	if icon == "" {
		icon = appIcon(a.App) + " "
	}
	left := "   " + icon + " " + nameColor + a.name() + "\x1b[0m"
	age := ago(a.Updated)
	if age == "now" {
		age = "<1m"
	}
	m, mw := u.stateMark(state)
	right := "\x1b[90m" + age + "\x1b[0m  " + m
	u.line(left, right, len(age)+2+mw, sel, item)
}

var escRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// visible is how many columns s takes: escapes and combining marks (which
// kitty's image placeholders carry) take none.
func visible(s string) int {
	n := 0
	for _, r := range escRe.ReplaceAllString(s, "") {
		if !unicode.Is(unicode.Mn, r) {
			n++
		}
	}
	return n
}

// clip cuts s to n visible columns, keeping its escapes.
func clip(s string, n int) string {
	if visible(s) <= n {
		return s
	}
	var b strings.Builder
	w := 0
	for i := 0; i < len(s); {
		if loc := escRe.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
			b.WriteString(s[i : i+loc[1]])
			i += loc[1]
			continue
		}
		r := []rune(s[i:])[0]
		if unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
			i += len(string(r))
			continue
		}
		if w >= n-1 {
			break
		}
		b.WriteRune(r)
		w++
		i += len(string(r))
	}
	return b.String() + "…\x1b[0m"
}

func (u *ui) anyWorking() bool {
	for _, a := range u.agents {
		if a.Shown == "working" {
			return true
		}
	}
	return false
}
