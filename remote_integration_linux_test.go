/*
 * JuiceFS, Copyright 2026 Juicedata, Inc.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This test never formats or changes storage configuration. The manual remote
// harness creates its own namespace and remounts the existing volume between
// write/read phases, keeping only a public checksum manifest across containers.
func TestNeonR2PersistenceIntegration(t *testing.T) {
	if os.Getenv("SWARM_REMOTE_TEST") != "1" {
		t.Skip("manual Neon/R2 dev-volume test")
	}
	verifyNeonR2Storage(t)
	const size = 8 << 20
	var evidence struct {
		Bytes            int     `json:"bytes"`
		SHA256           string  `json:"sha256"`
		WriteSyncCloseMS float64 `json:"write_sync_close_ms"`
		FreshMountReadMS float64 `json:"fresh_mount_read_ms,omitempty"`
		R2GetBytes       float64 `json:"r2_get_bytes,omitempty"`
		WarmReadMS       float64 `json:"warm_read_ms,omitempty"`
		WarmR2GetBytes   float64 `json:"warm_r2_get_bytes"`
	}
	dataFile := filepath.Join(os.Getenv("SANDBOX_DATA_PARENT"), "persistence-probe.bin")
	manifest := filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "persistence.json")
	save := func() {
		t.Helper()
		raw, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifest, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	switch os.Getenv("SWARM_REMOTE_PHASE") {
	case "write":
		data := make([]byte, size)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		evidence.Bytes = size
		evidence.SHA256 = hex.EncodeToString(sum[:])
		start := time.Now()
		f, err := os.OpenFile(dataFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.Write(data)
		syncErr := f.Sync()
		closeErr := f.Close()
		if writeErr != nil || syncErr != nil || closeErr != nil {
			t.Fatalf("write/sync/close: %v %v %v", writeErr, syncErr, closeErr)
		}
		evidence.WriteSyncCloseMS = float64(time.Since(start)) / float64(time.Millisecond)
		save()
		t.Logf("8 MiB write/sync/close %.3f ms; SHA256 %s", evidence.WriteSyncCloseMS, evidence.SHA256)
	case "read":
		raw, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &evidence); err != nil {
			t.Fatal(err)
		}
		if evidence.Bytes != size || len(evidence.SHA256) != 64 {
			t.Fatal("invalid persistence manifest")
		}
		read := func() float64 {
			t.Helper()
			start := time.Now()
			f, err := os.Open(dataFile)
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.New()
			n, readErr := io.Copy(h, f)
			closeErr := f.Close()
			if readErr != nil || closeErr != nil || n != size || hex.EncodeToString(h.Sum(nil)) != evidence.SHA256 {
				t.Fatalf("fresh data checksum/size/read/close failed: %v %v", readErr, closeErr)
			}
			return float64(time.Since(start)) / float64(time.Millisecond)
		}
		before := remoteObjectGetBytes(t)
		evidence.FreshMountReadMS = read()
		after := remoteObjectGetBytes(t)
		evidence.R2GetBytes = after - before
		if evidence.R2GetBytes < size {
			t.Fatal("fresh-container read did not fetch the full payload from R2")
		}
		evidence.WarmReadMS = read()
		evidence.WarmR2GetBytes = remoteObjectGetBytes(t) - after
		if evidence.WarmR2GetBytes != 0 {
			t.Fatal("immediate warm read fetched object data unexpectedly")
		}
		save()
		t.Logf("fresh-container 8 MiB read %.3f ms, R2 GET bytes %.0f; warm read %.3f ms, R2 GET bytes %.0f; checksum verified", evidence.FreshMountReadMS, evidence.R2GetBytes, evidence.WarmReadMS, evidence.WarmR2GetBytes)
	default:
		t.Fatal("SWARM_REMOTE_PHASE must be write or read")
	}
}

func remoteObjectGetBytes(t *testing.T) float64 {
	t.Helper()
	client := http.Client{Timeout: 3 * time.Second}
	response, err := client.Get("http://127.0.0.1:9567/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		t.Fatalf("metrics status %d", response.StatusCode)
	}
	var bytes float64
	scan := bufio.NewScanner(response.Body)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 2 || !strings.Contains(fields[0], "object_request_data_bytes") || !strings.Contains(fields[0], `method="GET"`) {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatal(err)
		}
		bytes += value
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return bytes
}

func verifyNeonR2Storage(t *testing.T) {
	t.Helper()
	meta, err := url.Parse(os.Getenv("META_URL"))
	if err != nil || meta.Scheme != "postgres" || !strings.HasSuffix(meta.Hostname(), ".neon.tech") {
		t.Fatal("expected Neon PostgreSQL metadata; connection details withheld")
	}
	raw, err := os.ReadFile(filepath.Join(os.Getenv("SANDBOX_MOUNT_ROOT"), ".config"))
	if err != nil {
		t.Fatal("cannot inspect trusted JuiceFS mount configuration")
	}
	var config struct {
		NoInternal bool
		Format     struct{ Storage, Bucket string }
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal("invalid trusted JuiceFS configuration")
	}
	expected := strings.TrimRight(os.Getenv("R2_ENDPOINT"), "/") + "/" + os.Getenv("R2_BUCKET")
	if !config.NoInternal || config.Format.Storage != "s3" || strings.TrimRight(config.Format.Bucket, "/") != expected {
		t.Fatal("expected --no-internal mount backed by the configured R2 bucket; values withheld")
	}
	t.Log("verified Neon PostgreSQL metadata and configured R2 S3 storage; internal controls disabled")
}
