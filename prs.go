package main

// Pull request status for the branches your sessions are on, from GitHub
// through gh. Answers are kept in the cache folder for a while, so a scan
// asks GitHub about a branch every couple of minutes at most, and a branch
// with no pull request (or a repo gh can't read) is asked about even less.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	prFresh = 2 * time.Minute  // a pull request's status
	prNone  = 10 * time.Minute // a branch with none, or a repo gh can't read
	prWait  = 4 * time.Second  // one gh call, at most
)

// prInfo is what a UI shows for a pull request. State is one verdict, the
// most pressing: conflict, failing, changes, ready, approved, running,
// review, draft, merged or closed.
type prInfo struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
}

type prEntry struct {
	At time.Time `json:"at"`
	PR *prInfo   `json:"pr,omitempty"`
}

// noPRBranch: branches a pull request comes into, not from.
var noPRBranch = map[string]bool{"main": true, "master": true, "trunk": true, "develop": true, "": true}

// pullRequests finds the pull request for each worktree (path → branch),
// asking GitHub only about the ones whose answer is old.
func pullRequests(want map[string]string) map[string]*prInfo {
	out := map[string]*prInfo{}
	if os.Getenv("REXS_PRS") == "0" {
		return out
	}
	gh := ghBin()
	cache := loadPRs()
	var mu sync.Mutex
	var wg sync.WaitGroup
	changed := false
	for path, branch := range want {
		if noPRBranch[branch] {
			continue
		}
		key := path + "\x00" + branch
		if e, ok := cache[key]; ok {
			ttl := prNone
			if e.PR != nil {
				ttl = prFresh
			}
			if time.Since(e.At) < ttl {
				out[path] = e.PR
				continue
			}
		}
		if gh == "" {
			continue
		}
		wg.Add(1)
		go func(path, branch, key string) {
			defer wg.Done()
			pr, ok := askGH(gh, path, branch)
			mu.Lock()
			defer mu.Unlock()
			if !ok { // timed out or gh failed: keep the last answer, ask again next time
				if e, had := cache[key]; had {
					out[path] = e.PR
				}
				return
			}
			cache[key] = prEntry{At: time.Now(), PR: pr}
			out[path] = pr
			changed = true
		}(path, branch, key)
	}
	wg.Wait()
	if changed {
		savePRs(cache)
	}
	return out
}

// askGH asks gh for a branch's pull request. ok is false when gh couldn't
// answer (offline, slow); a branch with no pull request is (nil, true).
func askGH(gh, dir, branch string) (*prInfo, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), prWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, gh, "pr", "view", branch, "--json",
		"number,title,url,state,isDraft,reviewDecision,mergeable,mergeStateStatus,statusCheckRollup")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, false
	}
	if err != nil {
		// No pull request for the branch, or not a GitHub repo: both mean nothing to show.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return nil, true
		}
		return nil, false
	}
	var r ghPR
	if json.Unmarshal(out, &r) != nil || r.Number == 0 {
		return nil, true
	}
	return &prInfo{Number: r.Number, State: r.verdict(), URL: r.URL, Title: r.Title}, true
}

type ghPR struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	URL            string `json:"url"`
	State          string `json:"state"`
	IsDraft        bool   `json:"isDraft"`
	ReviewDecision string `json:"reviewDecision"`
	Mergeable      string `json:"mergeable"`
	MergeState     string `json:"mergeStateStatus"`
	Checks         []struct {
		Status     string `json:"status"`     // check runs
		Conclusion string `json:"conclusion"` // check runs
		State      string `json:"state"`      // commit statuses
	} `json:"statusCheckRollup"`
}

// verdict is the one thing to say about a pull request, the most pressing first.
func (r ghPR) verdict() string {
	switch r.State {
	case "MERGED":
		return "merged"
	case "CLOSED":
		return "closed"
	}
	failing, running := false, false
	for _, c := range r.Checks {
		switch {
		case c.State == "FAILURE" || c.State == "ERROR":
			failing = true
		case c.State == "PENDING" || c.State == "EXPECTED":
			running = true
		case c.Status != "" && c.Status != "COMPLETED":
			running = true
		}
		switch c.Conclusion {
		case "FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE":
			failing = true
		}
	}
	switch {
	case r.Mergeable == "CONFLICTING" || strings.EqualFold(r.MergeState, "dirty"):
		return "conflict"
	case failing:
		return "failing"
	case r.ReviewDecision == "CHANGES_REQUESTED":
		return "changes"
	case r.IsDraft:
		return "draft"
	case r.ReviewDecision == "APPROVED" && running:
		return "approved"
	case r.ReviewDecision == "APPROVED":
		switch strings.ToLower(r.MergeState) {
		case "clean", "unstable", "has_hooks":
			return "ready"
		}
		return "approved"
	case running:
		return "running"
	}
	return "review"
}

// ghBin finds gh: Rex's own PATH may not have Homebrew's folder.
func ghBin() string {
	if b := os.Getenv("REXS_GH"); b != "" {
		return b
	}
	if b, err := exec.LookPath("gh"); err == nil {
		return b
	}
	for _, b := range []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh", "/usr/bin/gh", "/home/linuxbrew/.linuxbrew/bin/gh"} {
		if fileExists(b) {
			return b
		}
	}
	return ""
}

func prFile() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "rexs", "prs.json")
}

func loadPRs() map[string]prEntry {
	m := map[string]prEntry{}
	if f := prFile(); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			json.Unmarshal(b, &m)
		}
	}
	return m
}

// savePRs keeps the answers, dropping ones too old to use.
func savePRs(m map[string]prEntry) {
	f := prFile()
	if f == "" {
		return
	}
	for k, e := range m {
		if time.Since(e.At) > 24*time.Hour {
			delete(m, k)
		}
	}
	b, err := json.Marshal(m)
	if err != nil || os.MkdirAll(filepath.Dir(f), 0o755) != nil {
		return
	}
	tmp := f + "." + strconv.Itoa(os.Getpid())
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, f)
	}
}
