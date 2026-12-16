// Package testgotenberg starts a disposable real Gotenberg for integration
// tests: the image production runs (Image), so a test proves what core sends
// is what that Gotenberg accepts.
package testgotenberg

import (
	"context"
	"fmt"
	"net/http"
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
// container is removed when the test ends.
func Start(t testing.TB) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available")
	}
	name := fmt.Sprintf("core-gotenberg-test-%d", time.Now().UnixNano())
	run := exec.Command("docker", "run", "-d", "--rm", "--name", name,
		"--memory", "1g", "-p", "127.0.0.1::3000", Image)
	if out, err := run.CombinedOutput(); err != nil {
		t.Skipf("docker run gotenberg: %v %s", err, out)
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
	for ctx.Err() == nil {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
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
