package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ykakade/tollgate/internal/auth"
	"github.com/ykakade/tollgate/internal/budget"
)

// The claude command starts Claude Code with its requests sent through
// Tollgate, one session ID for the session budget, and a status line that
// shows the money left in the budgets. The statusline command makes that
// line.

// Default addresses of a local Tollgate, as in examples/claude-code.
const (
	defaultGatewayURL = "http://127.0.0.1:8080"
	defaultAdminURL   = "http://127.0.0.1:9090"
)

// gatewayCheckTimeout is the longest time to wait for /healthz before
// Claude Code starts.
const gatewayCheckTimeout = 3 * time.Second

// sessionHeader is the request header that gives the session ID.
const sessionHeader = "x-tollgate-session"

// Environment variables of the claude and statusline commands.
const (
	// envKey has the Tollgate key. The key is not a flag, so that it is
	// not in the process list.
	envKey = "TOLLGATE_KEY"
	// envAdminToken has the bearer token of the admin port, if it has
	// one.
	envAdminToken = "TOLLGATE_ADMIN_TOKEN" //nolint:gosec // The name of a variable, not a secret.
	// envSession and envAdminURL give the session and the admin address
	// to the status line.
	envSession  = "TOLLGATE_SESSION"
	envAdminURL = "TOLLGATE_ADMIN_URL"
	// envAuthToken and envCustomHeaders are the Claude Code variables for
	// the bearer token and the extra request headers.
	envAuthToken     = "ANTHROPIC_AUTH_TOKEN" //nolint:gosec // The name of a variable, not a secret.
	envCustomHeaders = "ANTHROPIC_CUSTOM_HEADERS"
)

// claudeEnvRemoved are the variables that the claude command removes from
// the environment of Claude Code. Each one can send the requests to a
// different address, or with a key that is not the Tollgate key.
var claudeEnvRemoved = []string{
	"ANTHROPIC_API_KEY",
	envAuthToken,
	"ANTHROPIC_BASE_URL",
	envCustomHeaders,
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_USE_FOUNDRY",
	envKey,
	envSession,
	envAdminURL,
}

func runClaude(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, environ []string) int {
	fs := newFlags("claude", "claude [flags] [-- claude arguments]", stderr)
	gatewayFlag := fs.String("url", defaultGatewayURL, "Address of the Tollgate gateway.")
	adminFlag := fs.String("admin-url", defaultAdminURL, "Address of the Tollgate admin API, for the status line.")
	sessionFlag := fs.String("session", "", "Session `ID` for the session budget. By default, Tollgate makes a new ID.")
	claudePath := fs.String("claude", "claude", "Name or path of the Claude Code `program`.")
	statusLine := fs.Bool("statusline", true, "Show the budget status line in Claude Code.")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}

	gatewayURL, ok := baseURL(*gatewayFlag)
	if !ok {
		fmt.Fprintf(stderr, "The -url value %q is not valid. Use an http or https address, for example %s.\n", *gatewayFlag, defaultGatewayURL)
		return exitUsage
	}
	adminURL, ok := baseURL(*adminFlag)
	if !ok {
		fmt.Fprintf(stderr, "The -admin-url value %q is not valid. Use an http or https address, for example %s.\n", *adminFlag, defaultAdminURL)
		return exitUsage
	}
	session := *sessionFlag
	if session == "" {
		var err error
		if session, err = newSessionID(); err != nil {
			fmt.Fprintf(stderr, "Tollgate cannot make a session ID: %v\n", err)
			return exitError
		}
	} else if !budget.ValidSession(session) {
		fmt.Fprintf(stderr, "The session ID %q is not valid. Use 1 to 128 visible ASCII characters, with no spaces.\n", session)
		return exitUsage
	}
	key, msg := claudeKey(environ)
	if msg != "" {
		fmt.Fprintln(stderr, msg)
		return exitUsage
	}
	if err := checkGateway(ctx, gatewayURL); err != nil {
		fmt.Fprintf(stderr, "Tollgate does not answer at %s: %v. Start Tollgate with \"tollgate serve\", or give its address with -url.\n", gatewayURL, err)
		return exitError
	}

	claudeArgs := fs.Args()
	if *statusLine {
		settings, err := statusLineSettings(statusLineCommand(selfPath(), adminURL, session))
		if err != nil {
			fmt.Fprintf(stderr, "Tollgate cannot make the status line settings: %v\n", err)
			return exitError
		}
		claudeArgs = append([]string{"--settings", settings}, claudeArgs...)
	}
	code, started := startClaude(ctx, *claudePath, claudeArgs, claudeEnv(environ, key, gatewayURL, adminURL, session), stdin, stdout, stderr)
	if started {
		fmt.Fprintf(stderr, "The Tollgate session was %s. To use the same session budget again, run \"tollgate claude -session %s\".\n", session, session)
	}
	return code
}

// startClaude runs Claude Code and returns its exit code. The bool is false
// if Claude Code did not start. Claude Code gets
// Ctrl-C from the terminal, so the wrapper ignores SIGINT and sends SIGTERM
// and SIGHUP to Claude Code.
func startClaude(ctx context.Context, path string, args, env []string, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // The user gives the Claude Code program and its arguments.
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = stdin, stdout, stderr, env

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(stderr, "Tollgate cannot find Claude Code (%s). Install Claude Code, or give its path with -claude.\n", path)
		} else {
			fmt.Fprintf(stderr, "Tollgate cannot start Claude Code (%s): %v\n", path, err)
		}
		return exitError, false
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case sig := <-signals:
				if sig != os.Interrupt {
					_ = cmd.Process.Signal(sig)
				}
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	if err == nil {
		return exitOK, true
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() >= 0 {
		return ee.ExitCode(), true
	}
	fmt.Fprintf(stderr, "Claude Code stopped with an error: %v\n", err)
	return exitError, true
}

// baseURL returns s without a trailing slash. The bool is false if s is not
// an http or https address.
func baseURL(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return strings.TrimRight(s, "/"), true
}

// newSessionID returns a new random session ID, such as
// "claude-3f9a0c41b2d7".
func newSessionID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return "claude-" + hex.EncodeToString(b), nil
}

// claudeKey returns the Tollgate key from TOLLGATE_KEY, or from
// ANTHROPIC_AUTH_TOKEN if that is a Tollgate key. If there is no key, it
// returns a message for the user.
func claudeKey(environ []string) (key, msg string) {
	if k := lookupEnv(environ, envKey); k != "" {
		if !strings.HasPrefix(k, auth.Prefix) {
			return "", fmt.Sprintf("The value of %s does not start with %q. Use a Tollgate key, not an Anthropic API key.", envKey, auth.Prefix)
		}
		return k, ""
	}
	if k := lookupEnv(environ, envAuthToken); strings.HasPrefix(k, auth.Prefix) {
		return k, ""
	}
	return "", fmt.Sprintf("Set %s to your Tollgate key, and try again. The key starts with %q. To make a key, run \"tollgate keys create -id <name>\".", envKey, auth.Prefix)
}

// lookupEnv returns the value of the variable name in environ, or "".
func lookupEnv(environ []string, name string) string {
	v := ""
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == name {
			v = val
		}
	}
	return v
}

// checkGateway makes sure that the gateway answers /healthz.
func checkGateway(ctx context.Context, gatewayURL string) error {
	ctx, cancel := context.WithTimeout(ctx, gatewayCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gatewayURL+"/healthz", http.NoBody)
	if err != nil {
		return fmt.Errorf("make request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("get /healthz: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("get /healthz: status %d", resp.StatusCode)
	}
	return nil
}

// claudeEnv returns the environment of Claude Code: environ without the
// variables in claudeEnvRemoved, and with the Tollgate address, key and
// session. The other custom headers of the user stay.
func claudeEnv(environ []string, key, gatewayURL, adminURL, session string) []string {
	out := make([]string, 0, len(environ)+6)
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(claudeEnvRemoved, k) {
			out = append(out, kv)
		}
	}
	return append(out,
		"ANTHROPIC_BASE_URL="+gatewayURL,
		envAuthToken+"="+key,
		envCustomHeaders+"="+customHeaders(lookupEnv(environ, envCustomHeaders), session),
		envSession+"="+session,
		envAdminURL+"="+adminURL,
	)
}

// customHeaders returns the ANTHROPIC_CUSTOM_HEADERS value old, with one
// "Name: Value" line on each line, and with the session header of session
// in place of a session header in old.
func customHeaders(old, session string) string {
	var lines []string
	for line := range strings.SplitSeq(old, "\n") {
		line = strings.TrimSpace(line)
		name, _, _ := strings.Cut(line, ":")
		if line == "" || strings.EqualFold(strings.TrimSpace(name), sessionHeader) {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(append(lines, sessionHeader+": "+session), "\n")
}

// selfPath returns the path of this binary, or "tollgate" if it is not
// known.
func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return "tollgate"
	}
	return p
}

// statusLineCommand returns the shell command that Claude Code runs to get
// the status line.
func statusLineCommand(self, adminURL, session string) string {
	return shellQuote(self) + " statusline -admin-url " + shellQuote(adminURL) + " -session " + shellQuote(session)
}

// statusLineSettings returns the Claude Code settings, as a JSON string for
// --settings, that run command for the status line.
func statusLineSettings(command string) (string, error) {
	type statusLine struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	b, err := json.Marshal(struct {
		StatusLine statusLine `json:"statusLine"`
	}{statusLine{Type: "command", Command: command}})
	if err != nil {
		return "", fmt.Errorf("encode settings: %w", err)
	}
	return string(b), nil
}

// shellQuote returns s in single quotes for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
