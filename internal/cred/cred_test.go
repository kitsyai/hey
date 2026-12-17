package cred

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stub(t *testing.T) {
	t.Helper()
	oldGet, oldHidden, oldStdin := keeperGet, readHidden, stdin
	t.Cleanup(func() { keeperGet, readHidden, stdin = oldGet, oldHidden, oldStdin })
	keeperGet = func(name string) (string, error) { return "", errors.New("keeper must not be consulted for " + name) }
	readHidden = func(string) (string, error) { return "", errors.New("prompt must not be shown") }
	stdin = strings.NewReader("")
}

func TestResolveSources(t *testing.T) {
	stub(t)
	t.Setenv("HEY_TEST_TOKEN", "  tok_env\n")
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("tok_file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keeperGet = func(name string) (string, error) {
		if name != "gh-acme" {
			t.Fatalf("keeper asked for %q", name)
		}
		return "tok_keeper", nil
	}
	readHidden = func(string) (string, error) { return "tok_prompt\r\n", nil }
	stdin = strings.NewReader("tok_stdin\nsecond line is ignored\n")

	for spec, want := range map[string]string{
		"":                   "",
		"env:HEY_TEST_TOKEN": "tok_env",
		"file:" + file:       "tok_file",
		"gh-acme":            "tok_keeper",
		Prompt:               "tok_prompt",
		Stdin:                "tok_stdin",
	} {
		got, err := Resolve(spec)
		if err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", spec, got, err, want)
		}
	}
}

func TestResolveRefusals(t *testing.T) {
	stub(t)
	t.Setenv("HEY_TEST_EMPTY", "   ")
	t.Setenv("HEY_TEST_SPACED", "two words")
	t.Setenv("HEY_TEST_HEADER", "tok\r\nX-Injected: 1")
	for _, spec := range []string{
		"env:HEY_TEST_UNSET_VARIABLE", // unset
		"env:HEY_TEST_EMPTY",          // blank
		"env:HEY_TEST_SPACED",         // not a single token
		"env:HEY_TEST_HEADER",         // header injection
		"env:",                        // no name
		"env:1BAD",                    // not a variable name
		"evn:GH_TOKEN",                // typo must not become a keeper lookup
		"file:",                       // no path
		"file:" + filepath.Join(t.TempDir(), "absent"),
		"--channel", // a flag swallowed as the value
		Stdin,       // empty stdin
		Prompt,      // no terminal (stubbed to fail)
	} {
		if got, err := Resolve(spec); err == nil {
			t.Errorf("Resolve(%q) = %q, want refusal", spec, got)
		}
	}
}

func TestKeeperValueIsCleaned(t *testing.T) {
	stub(t)
	keeperGet = func(string) (string, error) { return "tok_keeper\n", nil }
	if got, err := Resolve("gh-acme"); err != nil || got != "tok_keeper" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
	keeperGet = func(string) (string, error) { return "tok\r\nX-Injected: 1", nil }
	if got, err := Resolve("gh-acme"); err == nil {
		t.Fatalf("Resolve = %q, want refusal", got)
	}
}

func TestErrorsNeverContainTheSecret(t *testing.T) {
	stub(t)
	t.Setenv("HEY_TEST_SPACED", "ghp_SECRET value")
	_, err := Resolve("env:HEY_TEST_SPACED")
	if err == nil || strings.Contains(err.Error(), "ghp_SECRET") {
		t.Fatalf("error leaked or missing: %v", err)
	}
}

func TestPersistedNeverKeepsAOneShotPipe(t *testing.T) {
	for spec, want := range map[string]string{"": "", "gh-acme": "gh-acme", "env:GH_TOKEN": "env:GH_TOKEN", Prompt: Prompt, Stdin: Prompt} {
		if got := Persisted(spec); got != want {
			t.Errorf("Persisted(%q) = %q, want %q", spec, got, want)
		}
	}
	if got := Persisted("file:pat"); !filepath.IsAbs(strings.TrimPrefix(got, "file:")) {
		t.Errorf("Persisted(file:pat) = %q, want an absolute path", got)
	}
}
