// Package testgotenberg starts a disposable real Gotenberg for integration
// tests: the image production runs (Image), so a test proves what core sends
// is what that Gotenberg accepts.
package testgotenberg

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Image is the Gotenberg core runs with, pinned by its multi-platform index
// digest; deploy/compose.yaml and examples/docker-compose.yml pin the same
// (TestComposeFilesPinTheImage).
const Image = "gotenberg/gotenberg:9.14.0@sha256:8edd96f0388e01c5f6b1ea84fe53d5f98abcd68a444030260004551f84433cf9"

// Start runs Image and returns its base URL, once /health answers. The
// container is removed when the test ends. Without Docker, or when the image
// cannot be run, the test is skipped on a developer's machine but fails in
// CI (CI set): there these tests are the proof that core works with the
// Gotenberg production runs, and a skip would hide that they did not run.
func Start(t testing.TB) string {
	t.Helper()
	unavailable := t.Skipf
	if os.Getenv("CI") != "" {
		unavailable = t.Fatalf
	}
	if _, err := exec.LookPath("docker"); err != nil {
		unavailable("docker not available: %v", err)
	}
	name := fmt.Sprintf("core-gotenberg-test-%d", time.Now().UnixNano())
	run := exec.Command("docker", "run", "-d", "--rm", "--name", name,
		"--memory", "1g", "-p", "127.0.0.1::3000", Image)
	if out, err := run.CombinedOutput(); err != nil {
		unavailable("docker run gotenberg: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var address string
	for ctx.Err() == nil && address == "" {
		if out, err := exec.Command("docker", "port", name, "3000/tcp").CombinedOutput(); err == nil {
			address = publishedAddress(out)
		}
		if address == "" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if address == "" {
		t.Fatal("gotenberg port was not published before timeout")
	}
	base := "http://" + address
	client := &http.Client{Timeout: 5 * time.Second}
	for ctx.Err() == nil {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return base
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	logs, _ := exec.Command("docker", "logs", name).CombinedOutput()
	t.Fatalf("gotenberg never became ready: %s", logs)
	return ""
}

func publishedAddress(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		address := strings.TrimSpace(line)
		if address == "" {
			continue
		}
		if i := strings.LastIndex(address, "://"); i >= 0 {
			address = address[i+3:]
		}
		return address
	}
	return ""
}
