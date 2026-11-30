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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
	"github.com/pkg/sftp"
)

type trainingMetrics struct {
	Rows          int             `json:"rows"`
	TrainMSE      float64         `json:"train_mse"`
	TestMSE       float64         `json:"test_mse"`
	RSquared      float64         `json:"test_r_squared"`
	Weights       []float64       `json:"weights"`
	Epochs        int             `json:"epochs"`
	Resumed       bool            `json:"resumed"`
	DatasetSHA256 string          `json:"dataset_sha256"`
	CodeSHA256    string          `json:"code_sha256"`
	NumpyVersion  string          `json:"numpy_version"`
	Runtime       json.RawMessage `json:"runtime"`
}

type trainingEvidence struct {
	RuntimeImageID     string          `json:"runtime_image_id"`
	Namespace          string          `json:"namespace"`
	Storage            string          `json:"storage"`
	FirstRunMS         float64         `json:"first_run_ms"`
	ResumeRunMS        float64         `json:"resume_run_ms"`
	R2GetBytes         float64         `json:"r2_get_bytes,omitempty"`
	CheckpointSHA256   string          `json:"checkpoint_sha256"`
	MetricsSHA256      string          `json:"metrics_sha256"`
	FreshMountVerified bool            `json:"fresh_mount_verified"`
	FirstRunID         string          `json:"first_run_id"`
	ResumeRunID        string          `json:"resume_run_id"`
	Metrics            trainingMetrics `json:"metrics"`
}

func TestCPUTrainingIntegration(t *testing.T) {
	if os.Getenv("SWARM_ML_RUNTIME") == "" {
		t.Skip("requires prepared CPU runtime and a disposable test worker")
	}
	remote := os.Getenv("SWARM_REMOTE_TEST") == "1"
	if remote {
		verifyNeonR2Storage(t)
	}
	base := os.Getenv("SWARM_ML_ROOT")
	mount := os.Getenv("SANDBOX_MOUNT_ROOT")
	if !filepath.IsAbs(base) || !strings.HasPrefix(base, mount+"/") || !strings.HasPrefix(filepath.Base(base), "swarm-ml-") {
		t.Fatal("invalid dedicated training namespace")
	}
	owner := filepath.Join(base, ".validation-owner")
	phase := os.Getenv("SWARM_ML_PHASE")
	if phase == "prepare" {
		if remote {
			if info, err := os.Stat(filepath.Join(mount, "swarm-demos")); err != nil || !info.IsDir() {
				t.Fatal("expected existing swarm-demos development directory")
			}
		}
		if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(base, 0700); err != nil {
			t.Fatal(err)
		}
		syncNewFile(t, owner, []byte(os.Getenv("SWARM_ML_RUN")))
		for _, dir := range []string{"data/code", "data/datasets", "data/experiments", "runs", "state"} {
			if err := os.MkdirAll(filepath.Join(base, dir), 0755); err != nil {
				t.Fatal(err)
			}
		}
		for source, target := range map[string]string{
			"/fixture/train.csv":         "data/datasets/train.csv",
			"/example/train.py":          "data/code/train.py",
			"/example/requirements.lock": "data/code/requirements.lock",
		} {
			data, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			syncNewFile(t, filepath.Join(base, target), data)
		}
		checksums := map[string]string{
			"dataset": fileSHA256(t, filepath.Join(base, "data/datasets/train.csv")),
			"code":    fileSHA256(t, filepath.Join(base, "data/code/train.py")),
		}
		raw, err := json.Marshal(checksums)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "inputs.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		t.Log("prepared synthetic dataset and code; no existing files replaced")
		return
	}
	data, err := os.ReadFile(owner)
	if err != nil || string(data) != os.Getenv("SWARM_ML_RUN") {
		t.Fatal("training namespace ownership mismatch")
	}
	manifest := filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "training.json")
	if phase == "verify" {
		raw, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		var evidence trainingEvidence
		if err := json.Unmarshal(raw, &evidence); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"checkpoint.npz": evidence.CheckpointSHA256, "metrics.json": evidence.MetricsSHA256} {
			if fileSHA256(t, filepath.Join(base, "data/experiments/demo", name)) != want {
				t.Fatal("fresh mount artifact mismatch")
			}
		}
		evidence.FreshMountVerified = true
		writeTrainingEvidence(t, manifest, evidence)
		t.Log("fresh worker/mount verified model checkpoint and metrics checksums")
		return
	}
	if phase != "train" {
		t.Fatal("unknown training phase")
	}
	// Use the preparation manifest to avoid warming dataset/code caches before
	// the measured training request on this fresh mount.
	inputManifest, err := os.ReadFile(filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "inputs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var checksums map[string]string
	if err := json.Unmarshal(inputManifest, &checksums); err != nil {
		t.Fatal(err)
	}
	datasetSHA, codeSHA := checksums["dataset"], checksums["code"]
	f := newGatewayFixture(t)
	p := sandbox.Policy{
		Root: filepath.Join(base, "data"), RunsRoot: filepath.Join(base, "runs"), StateRoot: filepath.Join(base, "state"), RuntimeRoot: os.Getenv("SWARM_ML_RUNTIME"),
		Identity: sandbox.Identity{UID: 1000, GID: 1000}, Limits: sandbox.Limits{MemoryBytes: 512 << 20, PIDs: 256, CPUQuota: 100000},
		Roles: map[string][]sandbox.Grant{
			"trainer":  {{Path: "code", Target: "/project/code"}, {Path: "datasets", Target: "/project/datasets"}, {Path: "experiments", Target: "/project/experiments", Writable: true}},
			"reviewer": {{Path: "experiments", Target: "/project/experiments"}},
		},
	}
	f.config.Projects = map[string]sandbox.Policy{"acme": p}
	aliceUser := f.config.Users["alice"]
	aliceUser.Projects = map[string][]string{"acme": {"trainer"}}
	f.config.Users["alice"] = aliceUser
	bobUser := f.config.Users["bob"]
	bobUser.Projects = map[string][]string{"acme": {"reviewer"}}
	f.config.Users["bob"] = bobUser
	group, err := os.MkdirTemp(os.Getenv("SANDBOX_CGROUP_PARENT"), "swarm-ml-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(group); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(group, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0); err != nil {
		t.Fatal(err)
	}
	f.config.Runner = sandbox.RunnerConfig{Type: "gvisor", Executable: "/usr/local/bin/runsc", CgroupParent: group}
	f.config.WorkerExecutable = "/usr/local/bin/anton-fs"
	f.config.Execution = &gateway.ExecutionConfig{Projects: []string{"acme"}, MaxSeconds: 60, MaxConcurrent: 1}
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "cpu-training"}
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	run := func(script string) (client.RunResult, error) {
		return alice.Run(t.Context(), client.RunRequest{Command: []string{"/bin/bash", "-c", script}, TimeoutSeconds: 60})
	}
	shell, err := run(`set -euo pipefail; test ! -e /run/storage.env; test ! -e /usr/local/bin/juicefs; test -z "${META_PASSWORD+x}"; git --version >/dev/null; printf 41 | python -c 'import sys; print(int(sys.stdin.read())+1)'`)
	if err != nil || strings.TrimSpace(shell.Stdout) != "42" {
		t.Fatalf("prepared Bash/Python/Git runtime: %v %s", err, shell.Stderr)
	}
	// Networking remains disabled even on a worker which can access Neon and R2.
	network, err := run(`python - <<'PYNET'
import socket
try:
    socket.create_connection(("1.1.1.1", 443), timeout=0.2)
except OSError:
    print("network-disabled")
else:
    raise RuntimeError("unexpected guest networking")
PYNET`)
	if err != nil || strings.TrimSpace(network.Stdout) != "network-disabled" {
		t.Fatalf("network boundary: %v %s", err, network.Stderr)
	}
	if _, err := run(`printf tamper >> /project/datasets/train.csv`); err == nil {
		t.Fatal("training data was writable")
	}
	evidence := trainingEvidence{Namespace: strings.TrimPrefix(base, mount), Storage: "local SQLite metadata / file objects"}
	if remote {
		evidence.Storage = "Neon PostgreSQL metadata / Cloudflare R2 objects"
	}
	before := float64(0)
	if remote {
		before = remoteObjectGetBytes(t)
	}
	command := "python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/demo"
	start := time.Now()
	first, err := run(command)
	evidence.FirstRunMS = float64(time.Since(start)) / float64(time.Millisecond)
	if err != nil {
		t.Fatalf("CPU training: %v %s", err, first.Stderr)
	}
	if remote {
		evidence.R2GetBytes = remoteObjectGetBytes(t) - before
		if evidence.R2GetBytes <= 0 {
			t.Fatal("cold training did not fetch dataset/code from R2")
		}
	}
	var firstMetrics trainingMetrics
	if err := json.Unmarshal([]byte(first.Stdout), &firstMetrics); err != nil {
		t.Fatal(err)
	}
	if firstMetrics.Epochs != 400 || firstMetrics.Resumed {
		t.Fatal("first training did not start fresh")
	}
	start = time.Now()
	resumed, err := run(command + " --resume --epochs 20")
	evidence.ResumeRunMS = float64(time.Since(start)) / float64(time.Millisecond)
	if err != nil {
		t.Fatalf("checkpoint resume: %v %s", err, resumed.Stderr)
	}
	if err := json.Unmarshal([]byte(resumed.Stdout), &evidence.Metrics); err != nil {
		t.Fatal(err)
	}
	m := evidence.Metrics
	if first.RunID == resumed.RunID || !m.Resumed || m.Epochs != 420 || m.Rows != 512 || m.TestMSE >= 0.02 || m.RSquared <= 0.99 || m.DatasetSHA256 != datasetSHA || m.CodeSHA256 != codeSHA || len(m.Runtime) == 0 {
		t.Fatalf("invalid training result: %+v", m)
	}
	if len(m.Weights) != 4 {
		t.Fatal("invalid model shape")
	}
	for i, want := range []float64{2, 3, -2, 0.5} {
		if math.Abs(m.Weights[i]-want) > 0.05 {
			t.Fatal("model did not learn synthetic relationship")
		}
	}
	evidence.FirstRunID, evidence.ResumeRunID = first.RunID, resumed.RunID
	image, err := os.ReadFile(filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "runtime-image.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(image, &evidence.RuntimeImageID); err != nil {
		t.Fatal(err)
	}
	syncNewFile(t, filepath.Join(base, "data/experiments/demo/runtime-image.json"), image)

	report, err := bob.ReadFile(t.Context(), "/experiments/demo/metrics.json", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var reviewed trainingMetrics
	if err := json.Unmarshal(report, &reviewed); err != nil || reviewed.Epochs != 420 {
		t.Fatal("reviewer cannot see completed work")
	}
	if err := bob.WriteFile(t.Context(), "/experiments/demo/metrics.json", []byte("tamper")); err == nil {
		t.Fatal("reviewer changed training results")
	}
	if _, err := bob.ReadFile(t.Context(), "/datasets/train.csv", 1<<20); err == nil {
		t.Fatal("reviewer read ungranted dataset")
	}
	if fileSHA256(t, filepath.Join(base, "data/datasets/train.csv")) != datasetSHA {
		t.Fatal("dataset changed during training")
	}
	posted, err := alice.Board(t.Context(), client.BoardRequest{Action: "post", Body: "CPU training completed; metrics.json and checkpoint.npz are ready for review.", RequestID: "training-complete"})
	if err != nil || posted.Message == nil {
		t.Fatal("trainer could not announce result")
	}
	messages, err := bob.Board(t.Context(), client.BoardRequest{Action: "messages", Limit: 50})
	if err != nil || len(messages.Messages) != 1 || messages.Messages[0].Author != "alice" {
		t.Fatal("reviewer did not receive authenticated result message")
	}
	// Also exercise an ordinary fresh file session; no laptop mount is involved.
	if err := bob.WithFiles(t.Context(), func(fs *sftp.Client) error { _, err := fs.Stat("/experiments/demo/checkpoint.npz"); return err }); err != nil {
		t.Fatal(err)
	}
	evidence.CheckpointSHA256 = fileSHA256(t, filepath.Join(base, "data/experiments/demo/checkpoint.npz"))
	evidence.MetricsSHA256 = fileSHA256(t, filepath.Join(base, "data/experiments/demo/metrics.json"))
	writeTrainingEvidence(t, manifest, evidence)
	t.Logf("CPU model: test MSE %.6f, R² %.6f; first %.1f ms, resume %.1f ms; files retained at %s", m.TestMSE, m.RSquared, evidence.FirstRunMS, evidence.ResumeRunMS, evidence.Namespace)
}

func syncNewFile(t *testing.T, path string, data []byte) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		t.Fatalf("prepare training fixture: %v %v %v", writeErr, syncErr, closeErr)
	}
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeTrainingEvidence(t *testing.T, path string, value trainingEvidence) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}
