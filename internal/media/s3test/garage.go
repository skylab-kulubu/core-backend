package s3test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// GarageImage is the S3 server the erasure harness runs in R2's place
// (test/erasure-harness/compose.yaml).
const GarageImage = "dxflrs/garage:v2.4.1@sha256:9c96caa2612d3411acc5b0e6701fb238dbfba33e533a6d7d3d811a4b12d0d020"

// garageConfig is the harness's garage.toml: region "auto", as R2's.
const garageConfig = `metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"

[s3_api]
s3_region = "auto"
api_bind_addr = "[::]:3900"
`

// Garage is a real S3 server with one empty bucket. Unlike Server it checks
// signatures and answers with XML core did not write.
type Garage struct {
	Endpoint, AccessKey, SecretKey, Bucket string

	client *s3.Client
}

// StartGarage runs a disposable Garage, its data in memory, and removes it
// when the test ends. The test is skipped when Docker or the image cannot be
// used.
func StartGarage(t testing.TB) *Garage {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available")
	}
	config := filepath.Join(t.TempDir(), "garage.toml")
	if err := os.WriteFile(config, []byte(garageConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &Garage{AccessKey: "GK" + randomHex(12), SecretKey: randomHex(32), Bucket: "media"}
	name := fmt.Sprintf("core-garage-test-%d", time.Now().UnixNano())
	run := exec.Command("docker", "run", "-d", "--name", name, "--tmpfs", "/var/lib/garage",
		"-v", config+":/etc/garage.toml:ro", "-p", "127.0.0.1::3900",
		"-e", "GARAGE_RPC_SECRET="+randomHex(32), "-e", "GARAGE_DEFAULT_ACCESS_KEY="+g.AccessKey,
		"-e", "GARAGE_DEFAULT_SECRET_KEY="+g.SecretKey, "-e", "GARAGE_DEFAULT_BUCKET="+g.Bucket,
		GarageImage, "/garage", "server", "--single-node", "--default-bucket")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	if out, err := run.CombinedOutput(); err != nil {
		t.Skipf("docker run garage: %v %s", err, out)
	}

	deadline := time.Now().Add(time.Minute)
	for {
		out, err := exec.Command("docker", "port", name, "3900/tcp").CombinedOutput()
		if address, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n"); err == nil && address != "" {
			g.Endpoint = "http://" + address
			g.client = s3.New(s3.Options{
				BaseEndpoint: aws.String(g.Endpoint), Region: "auto", UsePathStyle: true,
				Credentials: credentials.NewStaticCredentialsProvider(g.AccessKey, g.SecretKey, ""),
			})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err = g.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(g.Bucket)})
			cancel()
			if err == nil {
				return g
			}
		}
		if time.Now().After(deadline) {
			logs, _ := exec.Command("docker", "logs", "--tail", "20", name).CombinedOutput()
			t.Fatalf("garage never answered: %v\n%s", err, logs)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// OpenUploads are the keys with a multipart upload open.
func (g *Garage) OpenUploads(t testing.TB) []string {
	t.Helper()
	out, err := g.client.ListMultipartUploads(context.Background(), &s3.ListMultipartUploadsInput{Bucket: aws.String(g.Bucket)})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, u := range out.Uploads {
		keys = append(keys, aws.ToString(u.Key))
	}
	return keys
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
