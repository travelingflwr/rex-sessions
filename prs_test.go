package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestVerdict(t *testing.T) {
	cases := []struct{ json, want string }{
		{`{"state":"MERGED"}`, "merged"},
		{`{"state":"CLOSED"}`, "closed"},
		{`{"state":"OPEN","mergeable":"CONFLICTING"}`, "conflict"},
		{`{"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"FAILURE"}]}`, "failing"},
		{`{"state":"OPEN","statusCheckRollup":[{"state":"ERROR"}]}`, "failing"},
		{`{"state":"OPEN","reviewDecision":"CHANGES_REQUESTED"}`, "changes"},
		{`{"state":"OPEN","isDraft":true,"statusCheckRollup":[{"status":"IN_PROGRESS"}]}`, "draft"},
		{`{"state":"OPEN","reviewDecision":"APPROVED","mergeStateStatus":"CLEAN"}`, "ready"},
		{`{"state":"OPEN","reviewDecision":"APPROVED","statusCheckRollup":[{"status":"QUEUED"}]}`, "approved"},
		{`{"state":"OPEN","reviewDecision":"APPROVED","mergeStateStatus":"BLOCKED"}`, "approved"},
		{`{"state":"OPEN","statusCheckRollup":[{"state":"PENDING"}]}`, "running"},
		{`{"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"}]}`, "review"},
		{`{"state":"OPEN","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SKIPPED"}]}`, "review"},
	}
	for _, c := range cases {
		var r ghPR
		if err := json.Unmarshal([]byte(c.json), &r); err != nil {
			t.Fatal(err)
		}
		if got := r.verdict(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.json, got, c.want)
		}
	}
}

// REXS_TEST_PR_DIR=REPO REXS_TEST_PR_BRANCH=BRANCH go test -run TestAskGH asks GitHub for real.
func TestAskGH(t *testing.T) {
	dir, branch := os.Getenv("REXS_TEST_PR_DIR"), os.Getenv("REXS_TEST_PR_BRANCH")
	if dir == "" || ghBin() == "" {
		t.Skip("set REXS_TEST_PR_DIR and REXS_TEST_PR_BRANCH")
	}
	pr, ok := askGH(ghBin(), dir, branch)
	if !ok {
		t.Fatal("gh didn't answer")
	}
	if pr == nil {
		t.Fatalf("no pull request for %s", branch)
	}
	t.Logf("#%d %s %s", pr.Number, pr.State, pr.Title)
	if _, ok := askGH(ghBin(), dir, "rexs-no-such-branch-xyz"); !ok {
		t.Error("a branch with no pull request should be an answer, not a failure")
	}
}
