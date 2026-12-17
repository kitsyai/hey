package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kitsyai/hey/internal/cred"
	"github.com/kitsyai/hey/internal/gh"
	"github.com/kitsyai/hey/internal/home"
	"github.com/kitsyai/hey/internal/source"
)

// privateRepo serves a synthetic private repo: every request must carry the
// expected bearer token, exactly as GitHub answers 404 for a private repo.
func privateRepo(t *testing.T, token string) {
	t.Helper()
	payload := []byte("#!fake-tool-binary\n")
	manifest := fmt.Sprintf(`{"hey_manifest":"hey.source.v1","id":"tool","version":"1.0.0",
	  "prebuilt":{%q:{"path":"bin/tool","sha256":%q}}}`, source.Platform(), fmt.Sprintf("%x", sha256.Sum256(payload)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/contents/hey.json"):
			fmt.Fprint(w, manifest)
		case strings.HasSuffix(r.URL.Path, "/contents/bin/tool"):
			w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := gh.APIBase
	gh.APIBase = srv.URL
	t.Cleanup(func() { gh.APIBase = old })
	t.Setenv("HEY_HOME", t.TempDir())
}

// TestBuddyInstallCredFromEnv: a token held only in an environment variable
// authenticates a private source install, and what is recorded for later
// updates is the variable's name — never its value.
func TestBuddyInstallCredFromEnv(t *testing.T) {
	const token = "ghp_ENVsecretVALUE"
	privateRepo(t, token)
	t.Setenv("HEY_TEST_PAT", token)

	if err := buddyInstall([]string{"acme/tool", "--cred", "env:HEY_TEST_PAT"}); err != nil {
		t.Fatalf("install: %v", err)
	}
	m, ok, err := readMeta("tool")
	if err != nil || !ok || m.Cred != "env:HEY_TEST_PAT" {
		t.Fatalf("meta = %+v ok=%v err=%v", m, ok, err)
	}
	root, err := home.Dir()
	if err != nil {
		t.Fatal(err)
	}
	filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(path); strings.Contains(string(b), token) {
				t.Errorf("token written to disk at %s", path)
			}
		}
		return nil
	})

	// The recorded source keeps working for updates while the variable is set…
	if err := buddyUpdate([]string{"tool"}); err != nil {
		t.Fatalf("update with variable set: %v", err)
	}
	// …and fails closed, naming the variable, once it is gone.
	t.Setenv("HEY_TEST_PAT", "")
	if err := buddyUpdate([]string{"tool"}); err == nil || !strings.Contains(err.Error(), "HEY_TEST_PAT") {
		t.Fatalf("update without variable = %v, want a refusal naming it", err)
	}
}

func TestBuddyInstallRefusesBadCredBeforeAnyRequest(t *testing.T) {
	privateRepo(t, "unused")
	for _, args := range [][]string{
		{"acme/tool", "--cred", "evn:GH_TOKEN"},
		{"acme/tool", "--cred", "env:HEY_TEST_NOT_SET_ANYWHERE"},
		{"acme/tool", "--cred"},
		{"acme/tool", "--cred", "--channel", "stable"},
		{"acme/tool", "--save-cred", "gh-acme"},
		{"acme/tool", "--cred", "env:HOME", "--save-cred", "env:X"},
	} {
		if err := buddyInstall(args); err == nil {
			t.Errorf("buddyInstall(%v) succeeded, want refusal", args)
		}
	}
	if _, ok, _ := readMeta("tool"); ok {
		t.Fatal("a refused install recorded a bundle")
	}
}

func TestCredValPromptSpellings(t *testing.T) {
	for _, args := range [][]string{{"--cred", "prompt"}, {"--cred", "--prompt"}} {
		got, i := credVal(args, 0)
		if got != cred.Prompt || i != 1 {
			t.Errorf("credVal(%v) = %q, %d", args, got, i)
		}
	}
}

// TestBuddyCloneTokenReachesGitOnlyThroughEnvironment runs a real git against a
// local server and checks the header arrives while git's argument list — which
// any user on the machine can read — never contains the token.
func TestBuddyCloneTokenReachesGitOnlyThroughEnvironment(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	const token = "ghp_CLONEsecretVALUE"
	var mu sync.Mutex
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Get("Authorization")
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := exec.Command(git, "clone", srv.URL+"/acme/tool.git", filepath.Join(t.TempDir(), "dest"))
	c.Env = gitAuthEnv(append(os.Environ(), "GIT_CONFIG_COUNT=9", "GIT_TERMINAL_PROMPT=0"), token)
	_ = c.Run() // the synthetic server has no repository; only the request matters
	for _, a := range c.Args {
		if strings.Contains(a, token) {
			t.Fatalf("token on git command line: %v", c.Args)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if seen != "Bearer "+token {
		t.Fatalf("git sent Authorization %q", seen)
	}
	if env := gitAuthEnv([]string{"A=b"}, ""); len(env) != 1 {
		t.Fatalf("no token must leave the environment untouched: %v", env)
	}
}
