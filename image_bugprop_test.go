package tollgate

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestImageRelativeUsagePath runs against a locally built release image.
// Set TOLLGATE_TEST_IMAGE to that image's name. Before 2b5a6cd the
// starter configuration could not open its usage file as the image user.
func TestImageRelativeUsagePath(t *testing.T) {
	image := os.Getenv("TOLLGATE_TEST_IMAGE")
	if image == "" {
		t.Skip("set TOLLGATE_TEST_IMAGE to a locally built release image")
	}
	docker := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	starter := docker("run", "--pull=never", "--rm", "--network=none", image, "init")
	original := []byte("./data/usage.jsonl")
	if !bytes.Contains(starter, original) {
		t.Fatal("starter configuration is missing its relative usage path")
	}

	for _, path := range []string{"./data/usage.jsonl", "data/team-a.log", "./data/sessions/team-b/usage.jsonl"} {
		t.Run(path, func(t *testing.T) {
			dir := t.TempDir()
			config := filepath.Join(dir, "tollgate.yaml")
			if err := os.WriteFile(config, bytes.Replace(starter, original, []byte(path), 1), 0o644); err != nil {
				t.Fatal(err)
			}
			id := strings.TrimSpace(string(docker("create", "--pull=never", "--network=none",
				"--env", "ANTHROPIC_API_KEY=fake", "--volume", config+":/etc/tollgate/tollgate.yaml:ro", image)))
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if out, err := exec.CommandContext(ctx, "docker", "rm", "-f", id).CombinedOutput(); err != nil {
					t.Errorf("remove test container: %v\n%s", err, out)
				}
			})
			docker("start", id)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for {
				out, err := exec.CommandContext(ctx, "docker", "exec", id, "tollgate", "healthcheck").CombinedOutput()
				if err == nil {
					break
				}
				if ctx.Err() != nil || strings.Contains(string(out), "is not running") {
					t.Fatalf("gateway did not start with usage path %s: %v\n%s\n%s", path, err, out, docker("logs", id))
				}
				time.Sleep(100 * time.Millisecond)
			}
			// Successful startup alone could write to the wrong directory.
			// The usage file must be in the documented data volume.
			docker("cp", id+":/var/lib/tollgate/"+filepath.Clean(path), filepath.Join(dir, "usage.jsonl"))
		})
	}
}
