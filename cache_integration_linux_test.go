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
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// scripts/test-linux.sh runs cold and warm phases in different containers,
// retaining only this test's fresh data/cache volumes between them.
func TestJuiceFSReadCacheIntegration(t *testing.T) {
	phase := os.Getenv("ANTONFS_CACHE_TEST_PHASE")
	if phase == "" {
		t.Skip("requires the disposable Linux cache test volumes")
	}
	if phase != "cold" && phase != "warm" {
		t.Fatal("invalid cache test phase")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	const dataRoot = "/cache-test-data"
	const cacheRoot = "/cache-test-blocks"
	mountpoint := filepath.Join(t.TempDir(), "mount")
	if err := os.Mkdir(mountpoint, 0700); err != nil {
		t.Fatal(err)
	}
	meta := "sqlite3://" + dataRoot + "/meta.db"
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, "juicefs", args...).CombinedOutput(); err != nil {
			t.Fatalf("juicefs %s failed: %v: %s", args[0], err, output)
		}
	}
	mounted := false
	unmount := func() {
		t.Helper()
		if !mounted {
			return
		}
		stop, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if output, err := exec.CommandContext(stop, "juicefs", "umount", mountpoint).CombinedOutput(); err != nil {
			t.Fatalf("unmount failed: %v: %s", err, output)
		}
		mounted = false
	}
	t.Cleanup(func() {
		if mounted {
			stop, done := context.WithTimeout(context.Background(), 10*time.Second)
			defer done()
			if err := exec.CommandContext(stop, "juicefs", "umount", mountpoint).Run(); err != nil {
				t.Error(err)
			}
		}
	})
	var address string
	client := &http.Client{Timeout: 2 * time.Second}
	metrics := func() map[string]float64 {
		t.Helper()
		response, err := client.Get("http://" + address + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != 200 {
			t.Fatalf("metrics status %d", response.StatusCode)
		}
		result := map[string]float64{}
		scan := bufio.NewScanner(response.Body)
		for scan.Scan() {
			line := scan.Text()
			if strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			name := strings.Split(fields[0], "{")[0]
			if strings.Contains(name, "object_request_data_bytes") && !strings.Contains(fields[0], `method="GET"`) {
				continue
			}
			value, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			result[name] += value
		}
		if err := scan.Err(); err != nil {
			t.Fatal(err)
		}
		return result
	}
	getBytes := func() float64 {
		m := metrics()
		return m["juicefs_object_request_data_bytes"] + m["juicefs_object_request_data_bytes_total"]
	}
	mount := func(cache, size, ratio string) {
		t.Helper()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address = listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		run("mount", "-d", "--no-internal", "--backup-meta", "0", "--cache-dir", cache, "--cache-size", size, "--buffer-size", "16M", "--max-readahead", "0M", "--prefetch", "0", "--free-space-ratio", ratio, "--writeback=false", "--open-cache=0", "--metrics", address, "--log", filepath.Join(dataRoot, "mount-"+phase+".log"), meta, mountpoint)
		mounted = true
	}
	read := func() string {
		t.Helper()
		file, err := os.Open(filepath.Join(mountpoint, "dataset.bin"))
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.New()
		_, readErr := io.Copy(h, file)
		closeErr := file.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	var evidence struct {
		SHA256       string
		ColdGetBytes float64
	}
	evidenceFile := filepath.Join(dataRoot, "evidence.json")
	if phase == "cold" {
		if _, err := os.Stat(filepath.Join(dataRoot, "meta.db")); !os.IsNotExist(err) {
			t.Fatal("refusing to format a non-fresh cache fixture")
		}
		run("format", "--storage", "file", "--bucket", filepath.Join(dataRoot, "objects"), meta, "swarm-cache-test")
		mount(filepath.Join(dataRoot, "seed-cache"), "64M", "0.2")
		data := make([]byte, 8<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(mountpoint, "dataset.bin"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(data)
		evidence.SHA256 = hex.EncodeToString(hash[:])
		unmount()
		mount(cacheRoot, "64M", "0.2")
		if got := read(); got != evidence.SHA256 {
			t.Fatal("cold data differs")
		}
		evidence.ColdGetBytes = getBytes()
		if evidence.ColdGetBytes < 8<<20 {
			t.Fatalf("cold read did not fetch object data: %f", evidence.ColdGetBytes)
		}
		// Cache admission is asynchronous; wait for both complete 4 MiB blocks.
		deadline := time.Now().Add(5 * time.Second)
		for {
			var bytes int64
			err := filepath.WalkDir(cacheRoot, func(_ string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Type().IsRegular() {
					info, err := d.Info()
					if err != nil {
						return err
					}
					bytes += info.Size()
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if bytes >= 8<<20 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("read blocks were not cached")
			}
			time.Sleep(25 * time.Millisecond)
		}
		unmount()
		encoded, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(evidenceFile, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("cold object GET bytes: %.0f", evidence.ColdGetBytes)
		return
	}
	encoded, err := os.ReadFile(evidenceFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &evidence); err != nil {
		t.Fatal(err)
	}
	mount(cacheRoot, "64M", "0.2")
	if got := read(); got != evidence.SHA256 {
		t.Fatal("warm data differs after container recreation")
	}
	warm := getBytes()
	if warm != 0 {
		t.Fatalf("persistent warm read fetched object data: %.0f", warm)
	}
	m := metrics()
	hits := m["juicefs_blockcache_hits"] + m["juicefs_blockcache_hits_total"]
	if hits == 0 {
		t.Fatal("warm read did not hit the worker cache")
	}
	t.Logf("after container recreation: object GET bytes %.0f, cache hits %.0f", warm, hits)
	unmount()
	for _, scenario := range []struct{ name, size, ratio string }{{"lost-cache", "64M", "0.2"}, {"disk-pressure", "1M", "0.999999"}} {
		t.Run(scenario.name, func(t *testing.T) {
			mount(filepath.Join(dataRoot, scenario.name), scenario.size, scenario.ratio)
			if got := read(); got != evidence.SHA256 {
				t.Fatal("cache miss changed file data")
			}
			fetched := getBytes()
			if fetched < 8<<20 {
				t.Fatalf("cache recovery did not fetch object data: %f", fetched)
			}
			t.Logf("%s object GET bytes: %.0f", scenario.name, fetched)
			unmount()
		})
	}
	t.Logf("read cache survived recreation and cache-loss/space-pressure recovery; SHA256 %s", evidence.SHA256)
}
