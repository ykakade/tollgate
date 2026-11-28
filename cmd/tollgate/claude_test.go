package main

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fakeClaudeEnv makes the test binary act as Claude Code: it writes its
// arguments and environment as JSON to stdout, and exits with the code in
// fakeClaudeExitEnv.
const (
	fakeClaudeEnv     = "TOLLGATE_TEST_FAKE_CLAUDE"
	fakeClaudeExitEnv = "TOLLGATE_TEST_FAKE_CLAUDE_EXIT"
)

// fakeClaudeOutput is what the fake Claude Code writes.
type fakeClaudeOutput struct {
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
}

func fakeClaude() int {
	out := fakeClaudeOutput{Args: os.Args[1:], Env: map[string]string{}}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		out.Env[k] = v
	}
	if err := json.MarshalWrite(os.Stdout, out); err != nil {
		return 100
	}
	code, _ := strconv.Atoi(os.Getenv(fakeClaudeExitEnv))
	return code
}

// healthyGateway returns the address of a server that answers /healthz
// with status.
func healthyGateway(t *testing.T, status int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// claudeEnviron is the environment of a shell that has an Anthropic setup
// that the claude command must replace.
func claudeEnviron(extra ...string) []string {
	return append([]string{
		fakeClaudeEnv + "=1",
		"PATH=" + os.Getenv("PATH"),
		"HOME=/home/test",
		"TOLLGATE_KEY=tg_testkey",
		"ANTHROPIC_API_KEY=sk-ant-provider-key",
		"ANTHROPIC_BASE_URL=https://api.anthropic.com",
		"ANTHROPIC_AUTH_TOKEN=other-token",
		"ANTHROPIC_CUSTOM_HEADERS=x-team: blue\nX-Tollgate-Session: old-task",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"TOLLGATE_SESSION=stale",
	}, extra...)
}

func runClaudeCmd(t *testing.T, environ []string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runClaude(t.Context(), args, strings.NewReader(""), &stdout, &stderr, environ)
	return code, stdout.String(), stderr.String()
}

func decodeFake(t *testing.T, stdout string) fakeClaudeOutput {
	t.Helper()
	var out fakeClaudeOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("Claude Code output %q: %v", stdout, err)
	}
	return out
}

func TestRunClaude(t *testing.T) {
	gw := healthyGateway(t, http.StatusOK)
	code, stdout, stderr := runClaudeCmd(t, claudeEnviron(),
		"-url", gw+"/", "-admin-url", "http://127.0.0.1:19090", "-session", "task-1", "-claude", os.Args[0], "--", "-p", "hello")
	if code != exitOK {
		t.Fatalf("exit code %d, want %d; stderr: %s", code, exitOK, stderr)
	}
	checkContains(t, "stderr", stderr, `The Tollgate session was task-1. To use the same session budget again, run "tollgate claude -session task-1".`)
	out := decodeFake(t, stdout)

	if len(out.Args) != 4 || out.Args[0] != "--settings" || !slices.Equal(out.Args[2:], []string{"-p", "hello"}) {
		t.Fatalf("args = %q, want --settings <json> -p hello", out.Args)
	}
	var settings struct {
		StatusLine struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"statusLine"`
	}
	if err := json.Unmarshal([]byte(out.Args[1]), &settings); err != nil {
		t.Fatalf("settings %q: %v", out.Args[1], err)
	}
	if settings.StatusLine.Type != "command" {
		t.Errorf("statusLine.type = %q, want command", settings.StatusLine.Type)
	}
	wantCmd := shellQuote(selfPath()) + " statusline -admin-url 'http://127.0.0.1:19090' -session 'task-1'"
	if settings.StatusLine.Command != wantCmd {
		t.Errorf("statusLine.command = %q, want %q", settings.StatusLine.Command, wantCmd)
	}

	want := map[string]string{
		"ANTHROPIC_BASE_URL":       gw,
		"ANTHROPIC_AUTH_TOKEN":     "tg_testkey",
		"ANTHROPIC_CUSTOM_HEADERS": "x-team: blue\nx-tollgate-session: task-1",
		"TOLLGATE_SESSION":         "task-1",
		"TOLLGATE_ADMIN_URL":       "http://127.0.0.1:19090",
		"HOME":                     "/home/test",
	}
	for k, v := range want {
		if got := out.Env[k]; got != v {
			t.Errorf("env %s = %q, want %q", k, got, v)
		}
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_USE_BEDROCK", "TOLLGATE_KEY"} {
		if v, ok := out.Env[k]; ok {
			t.Errorf("env has %s=%q, want it removed", k, v)
		}
	}
}

func TestRunClaudeDefaults(t *testing.T) {
	gw := healthyGateway(t, http.StatusOK)
	// The key can come from ANTHROPIC_AUTH_TOKEN if it is a Tollgate key.
	env := []string{fakeClaudeEnv + "=1", fakeClaudeExitEnv + "=3", "ANTHROPIC_AUTH_TOKEN=tg_fromauth"}
	code, stdout, stderr := runClaudeCmd(t, env, "-url", gw, "-statusline=false", "-claude", os.Args[0], "fix the bug")
	if code != 3 {
		t.Fatalf("exit code %d, want the exit code 3 of Claude Code; stderr: %s", code, stderr)
	}
	out := decodeFake(t, stdout)
	if !slices.Equal(out.Args, []string{"fix the bug"}) {
		t.Errorf("args = %q, want only the prompt and no --settings", out.Args)
	}
	if got := out.Env["ANTHROPIC_AUTH_TOKEN"]; got != "tg_fromauth" {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q, want tg_fromauth", got)
	}
	if got := out.Env["ANTHROPIC_CUSTOM_HEADERS"]; got != "x-tollgate-session: "+out.Env["TOLLGATE_SESSION"] {
		t.Errorf("ANTHROPIC_CUSTOM_HEADERS = %q, want only the session header", got)
	}
	if !regexp.MustCompile(`^claude-[0-9a-f]{12}$`).MatchString(out.Env["TOLLGATE_SESSION"]) {
		t.Errorf("TOLLGATE_SESSION = %q, want a new claude-<hex> ID", out.Env["TOLLGATE_SESSION"])
	}
}

func TestRunClaudeErrors(t *testing.T) {
	gw := healthyGateway(t, http.StatusOK)
	down := "http://" + freeAddr(t)
	tests := []struct {
		name       string
		env        []string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{name: "help", env: claudeEnviron(), args: []string{"-h"}, wantCode: exitOK, wantStderr: "Usage: tollgate claude [flags] [-- claude arguments]"},
		{name: "bad flag", env: claudeEnviron(), args: []string{"-port", "1"}, wantCode: exitUsage, wantStderr: "flag provided but not defined"},
		{name: "no key", env: []string{"ANTHROPIC_AUTH_TOKEN=sk-ant-x"}, args: []string{"-url", gw}, wantCode: exitUsage, wantStderr: "Set TOLLGATE_KEY to your Tollgate key"},
		{name: "provider key", env: []string{"TOLLGATE_KEY=sk-ant-x"}, args: []string{"-url", gw}, wantCode: exitUsage, wantStderr: `The value of TOLLGATE_KEY does not start with "tg_".`},
		{name: "bad session", env: claudeEnviron(), args: []string{"-url", gw, "-session", "my task"}, wantCode: exitUsage, wantStderr: `The session ID "my task" is not valid.`},
		{name: "bad url", env: claudeEnviron(), args: []string{"-url", "127.0.0.1:8080"}, wantCode: exitUsage, wantStderr: `The -url value "127.0.0.1:8080" is not valid.`},
		{name: "bad admin url", env: claudeEnviron(), args: []string{"-url", gw, "-admin-url", "ftp://x"}, wantCode: exitUsage, wantStderr: `The -admin-url value "ftp://x" is not valid.`},
		{name: "gateway down", env: claudeEnviron(), args: []string{"-url", down}, wantCode: exitError, wantStderr: "Tollgate does not answer at " + down},
		{name: "gateway not healthy", env: claudeEnviron(), args: []string{"-url", healthyGateway(t, http.StatusServiceUnavailable)}, wantCode: exitError, wantStderr: "status 503"},
		{name: "claude not on PATH", env: claudeEnviron(), args: []string{"-url", gw, "-claude", "tollgate-test-no-such-claude"}, wantCode: exitError, wantStderr: "Tollgate cannot find Claude Code (tollgate-test-no-such-claude)."},
		{name: "claude path missing", env: claudeEnviron(), args: []string{"-url", gw, "-claude", "/no/such/claude"}, wantCode: exitError, wantStderr: "Tollgate cannot find Claude Code (/no/such/claude)."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runClaudeCmd(t, tt.env, tt.args...)
			if code != tt.wantCode {
				t.Errorf("exit code %d, want %d; stderr: %s", code, tt.wantCode, stderr)
			}
			checkContains(t, "stderr", stderr, tt.wantStderr)
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if strings.Contains(stderr, "The Tollgate session was") {
				t.Errorf("stderr shows the session, but Claude Code did not start: %s", stderr)
			}
		})
	}
}

func TestCustomHeaders(t *testing.T) {
	tests := []struct{ old, want string }{
		{"", "x-tollgate-session: s"},
		{"x-team: blue", "x-team: blue\nx-tollgate-session: s"},
		{"X-Tollgate-Session: old\n\n  x-a: 1  \nx-tollgate-session : older", "x-a: 1\nx-tollgate-session: s"},
	}
	for _, tt := range tests {
		if got := customHeaders(tt.old, "s"); got != tt.want {
			t.Errorf("customHeaders(%q) = %q, want %q", tt.old, got, tt.want)
		}
	}
}

func TestShellQuote(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	for _, s := range []string{"plain", "/path with space/tollgate", `it's "quoted" $HOME`, "a'b'c", ""} {
		out, err := exec.CommandContext(t.Context(), sh, "-c", "printf %s "+shellQuote(s)).Output()
		if err != nil {
			t.Fatalf("sh with %q: %v", s, err)
		}
		if string(out) != s {
			t.Errorf("sh printed %q, want %q", out, s)
		}
	}
}
