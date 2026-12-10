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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/internal/publishstore"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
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
	RuntimeImageID     string              `json:"runtime_image_id"`
	Namespace          string              `json:"namespace"`
	Storage            string              `json:"storage"`
	FirstRunMS         float64             `json:"first_run_ms"`
	ResumeRunMS        float64             `json:"resume_run_ms"`
	R2GetBytes         float64             `json:"r2_get_bytes,omitempty"`
	CheckpointSHA256   string              `json:"checkpoint_sha256"`
	MetricsSHA256      string              `json:"metrics_sha256"`
	RunManifestSHA256  string              `json:"run_manifest_sha256"`
	FreshMountVerified bool                `json:"fresh_mount_verified"`
	FirstRunID         string              `json:"first_run_id"`
	ResumeRunID        string              `json:"resume_run_id"`
	InterruptedEpoch   int                 `json:"interrupted_epoch"`
	PublishedVersions  []checkpointPointer `json:"published_versions"`
	Metrics            trainingMetrics     `json:"metrics"`
}

const bestCheckpoint = "/experiments/best-checkpoint.json"

type checkpointPointer struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Epochs int    `json:"epochs"`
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
		if err := os.Mkdir(filepath.Join(base, "published"), 0700); err != nil {
			t.Fatal(err)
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
		for name, want := range map[string]string{
			"checkpoint.npz": evidence.CheckpointSHA256, "metrics.json": evidence.MetricsSHA256,
			"run.json": evidence.RunManifestSHA256,
		} {
			if fileSHA256(t, filepath.Join(base, "data/experiments/demo", name)) != want {
				t.Fatal("fresh mount artifact mismatch")
			}
		}
		verifyPersistedCheckpointVersions(t, base, evidence.PublishedVersions)
		verifyTracePersistence(t, filepath.Join(base, "traces/acme/alice/trace-native"))
		evidence.FreshMountVerified = true
		writeTrainingEvidence(t, manifest, evidence)
		t.Log("fresh mount verified manifest, checkpoint, metrics, and both published checkpoint pointers")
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
	f.config.Publish = &gateway.PublishConfig{Directory: filepath.Join(base, "published"), Projects: []string{"acme"}}
	configureFixtureTrace(t, f, filepath.Join(base, "traces"))
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	if os.Getenv("SWARM_TELEMETRY_SAMPLES") != "" {
		benchmarkTelemetry(t, alice, remote)
		return
	}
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
	runManifestHash := testTrainingManifest(t, f, bob, datasetSHA, codeSHA)
	evidence := trainingEvidence{Namespace: strings.TrimPrefix(base, mount), Storage: "local SQLite metadata / file objects"}
	evidence.RunManifestSHA256 = runManifestHash
	if remote {
		evidence.Storage = "Neon PostgreSQL metadata / Cloudflare R2 objects"
	}
	before := float64(0)
	if remote {
		before = remoteObjectGetBytes(t)
	}
	command := "python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/demo"
	start := time.Now()
	const snapshot = " && ln /project/experiments/demo/checkpoint.npz /project/experiments/demo/checkpoint-%d.npz"
	first, err := run(command + fmt.Sprintf(snapshot, 400))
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
	testStageTrainingInputs(t, f, bob, datasetSHA, codeSHA)
	testTrainingRunDiff(t, f, runManifestHash)
	testJuiceFSTrace(t, alice, filepath.Join(base, "traces"))
	var firstMetrics trainingMetrics
	if err := json.Unmarshal([]byte(first.Stdout), &firstMetrics); err != nil {
		t.Fatal(err)
	}
	if firstMetrics.Epochs != 400 || firstMetrics.Resumed {
		t.Fatal("first training did not start fresh")
	}
	firstPointer := publishTrainingCheckpoint(t, alice, base, first.RunID, 400, 0)
	evidence.InterruptedEpoch = interruptTraining(t, alice, base, group, command)
	start = time.Now()
	resumed, err := run(command + " --resume --epochs 19" + fmt.Sprintf(snapshot, 420))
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
	lastPointer := publishTrainingCheckpoint(t, alice, base, resumed.RunID, 420, 1)
	evidence.PublishedVersions = []checkpointPointer{firstPointer, lastPointer}
	verifyReviewedCheckpointVersions(t, alice, bob, evidence.PublishedVersions)
	testPortableCheckpoints(t, f, alice, bob, base)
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
	postBody := "CPU training completed; /experiments/best-checkpoint.json version 2 and metrics.json are ready for review."
	posted, err := alice.Board(t.Context(), client.BoardRequest{Action: "post", Body: postBody, RequestID: "training-complete"})
	if err != nil || posted.Message == nil {
		t.Fatal("trainer could not announce result")
	}
	messages, err := bob.Board(t.Context(), client.BoardRequest{Action: "messages", Limit: 50})
	if err != nil || len(messages.Messages) != 1 || messages.Messages[0].Author != "alice" || messages.Messages[0].Body != postBody {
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

func testTrainingManifest(t *testing.T, f *gatewayFixture, reviewer *client.Client, datasetSHA, codeSHA string) string {
	t.Helper()
	profile := trainingExperimentProfile(t, f)
	inputs := filepath.Join(t.TempDir(), "inputs.json")
	data, err := json.Marshal([]experimentInput{{
		Name: "code/train.py", experimentFile: experimentFile{Path: "/code/train.py", SHA256: codeSHA},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputs, data, 0600); err != nil {
		t.Fatal(err)
	}
	const dir = "/experiments/demo"
	args := []string{"experiment", "init", "--profile", profile, "--code-revision", codeSHA,
		"--dataset", "/datasets/train.csv", "--dataset-sha256", datasetSHA,
		"--inputs", inputs, "--lock", "/code/requirements.lock", "--seed", "42", "--checkpoint", "checkpoint.npz", "acme", dir}
	command := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), args...)
	output, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Log(string(exit.Stderr))
		}
		t.Fatal(err)
	}
	var manifest experimentManifest
	if err := json.Unmarshal(output, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.SchemaVersion != 1 || manifest.RunDirectory != dir || manifest.Checkpoint != dir+"/checkpoint.npz" ||
		manifest.CodeRevision != codeSHA || manifest.Seed == nil || *manifest.Seed != 42 ||
		manifest.Dataset == nil || manifest.Dataset.SHA256 != datasetSHA || manifest.Dataset.Verified ||
		manifest.DependencyLock == nil || !manifest.DependencyLock.Verified ||
		manifest.DependencyLock.SHA256 != fileSHA256(t, "/example/requirements.lock") ||
		len(manifest.Inputs) != 1 || manifest.Inputs[0].SHA256 != codeSHA {
		t.Fatalf("incorrect experiment manifest: %s", output)
	}
	if duplicate, err := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), args...).CombinedOutput(); err == nil ||
		!bytes.Contains(duplicate, []byte("create new run directory")) {
		t.Fatalf("invalid duplicate experiment result: %s %v", duplicate, err)
	}
	stored, err := reviewer.ReadFile(t.Context(), dir+"/run.json", 64<<10)
	if err != nil || !bytes.Equal(output, stored) {
		t.Fatalf("reviewer saw an incorrect manifest: %s %v", stored, err)
	}
	if err := reviewer.WriteFile(t.Context(), dir+"/run.json", []byte("tamper")); err == nil {
		t.Fatal("reviewer changed the experiment manifest")
	}
	if _, err := initializeExperiment(t.Context(), reviewer, experimentManifest{RunDirectory: "/experiments/forbidden"}); err == nil {
		t.Fatal("reviewer created an experiment")
	}
	sum := sha256.Sum256(output)
	return hex.EncodeToString(sum[:])
}

func testStageTrainingInputs(t *testing.T, f *gatewayFixture, reviewer *client.Client, datasetSHA, codeSHA string) {
	t.Helper()
	const dir = "/experiments/demo"
	profile := trainingExperimentProfile(t, f)
	data, err := reviewer.ReadFile(t.Context(), dir+"/run.json", experimentManifestLimit)
	if err != nil {
		t.Fatal(err)
	}
	var manifest experimentManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	worker := t.TempDir()
	for range 2 {
		args := []string{"experiment", "stage", "--to", worker, "--profile", profile, "acme", dir}
		if out, err := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), args...).CombinedOutput(); err != nil {
			t.Fatalf("stage training inputs: %s %v", out, err)
		}
	}
	if fileSHA256(t, filepath.Join(worker, "train.csv")) != datasetSHA ||
		fileSHA256(t, filepath.Join(worker, "code/train.py")) != codeSHA ||
		fileSHA256(t, filepath.Join(worker, "requirements.lock")) != manifest.DependencyLock.SHA256 {
		t.Fatal("worker did not receive the pinned training inputs")
	}
	if err := stageExperiment(t.Context(), reviewer, manifest, worker); err == nil {
		t.Fatal("reviewer staged a cached file without an input grant")
	}
	t.Log("Fresh worker staged verified inputs and denied a cache hit without an input grant")
}

func trainingExperimentProfile(t *testing.T, f *gatewayFixture) string {
	t.Helper()
	return writeTrainingProfile(t, f, "alice", f.aliceKeyFile)
}

func testJuiceFSTrace(t *testing.T, remote *client.Client, directory string) {
	t.Helper()
	const run = "trace-native"
	opened, err := remote.Trace(t.Context(), protocol.TraceRequest{
		Action: "start", Run: run, CaptureContent: true, Event: &protocol.TraceEvent{ID: "start"},
	})
	if err != nil {
		t.Fatal(err)
	}
	session := fixtureMCPWithOptions(t, remote, mcpserver.Options{
		Groups: mcpserver.Groups{Bash: true}, Trace: remote, TraceRun: run, TraceContent: true, TraceRevision: opened.ViewRevision,
	})
	command := mcpserver.BashInput{Command: "printf traced-native"}
	unlock := holdTraceJournal(t, directory, run)
	if result, failed := mcpCall[client.RunResult](t, session, "bash", command); failed || result.Result.Stdout != "traced-native" {
		t.Fatalf("traced Bash failed: %+v", result)
	}
	unlock()
	show := protocol.TraceRequest{Action: "show", Run: run, Content: true}
	timeline := waitTraceRecords(t, remote, show, 5)
	checkCorrelatedTrace(t, timeline, "")
	strict := client.RunRequest{
		Command: []string{"/bin/bash", "-c", command.Command},
		Trace:   &protocol.TraceLink{Run: run, Attempt: "idempotent", Idempotent: true},
	}
	if result, err := remote.Run(t.Context(), strict); err != nil || result.Stdout != "traced-native" {
		t.Fatalf("idempotent execution failed: %+v %v", result, err)
	}
	_, err = remote.Run(t.Context(), strict)
	var runErr *client.RunError
	if !errors.As(err, &runErr) || runErr.Code != "trace_duplicate_execution" {
		t.Fatalf("duplicate execution was not refused: %v", err)
	}
	traceFixtureUpdate(t, remote, run, "seal", protocol.TraceEvent{ID: "seal"})
	if completed := waitTraceRecords(t, remote, show, 8); completed.Header == nil || completed.Header.State != "complete" {
		t.Fatalf("seal did not wait for native telemetry: %+v", completed)
	}
	t.Log("JuiceFS trace correlated MCP and real gVisor outcomes and refused duplicate dispatch")
}

func verifyTracePersistence(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "episode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Header  protocol.TraceHeader
		Entries []struct {
			Record protocol.TraceRecord
			Body   string
			Inline json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &index); err != nil || index.Header.State != "complete" {
		t.Fatalf("fresh mount lost the sealed trace: %v", err)
	}
	for _, item := range index.Entries {
		if item.Record.Origin == "harness" && item.Record.Event.Kind == "tool_result" {
			payload := []byte(item.Inline)
			var err error
			if len(payload) == 0 {
				payload, err = os.ReadFile(filepath.Join(dir, item.Body))
			}
			digest := sha256.Sum256(payload)
			if err != nil || !bytes.Contains(payload, []byte("traced-native")) || hex.EncodeToString(digest[:]) != item.Body {
				t.Fatalf("fresh mount lost the captured tool result: %v", err)
			}
			t.Log("fresh mount verified the sealed trace and captured tool result digest")
			return
		}
	}
	t.Fatal("persisted trace is missing the harness tool result")
}

func writeTrainingProfile(t *testing.T, f *gatewayFixture, user, key string) string {
	t.Helper()
	profile := filepath.Join(t.TempDir(), "experiment-profile.json")
	data, err := json.Marshal(mountclient.Profile{
		Server: f.address, User: user, HostKey: string(ssh.MarshalAuthorizedKey(f.host.PublicKey())),
		IdentityFile: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	return profile
}

func testTrainingRunDiff(t *testing.T, f *gatewayFixture, manifestSHA string) {
	t.Helper()
	const from, to = "/experiments/demo", "/experiments/diff"
	writer := trainingExperimentProfile(t, f)
	reviewer := writeTrainingProfile(t, f, "bob", filepath.Join(f.dir, "bob_key"))
	cli := func(args ...string) *exec.Cmd {
		return exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), args...)
	}
	inputs := filepath.Join(t.TempDir(), "inputs.json")
	input := []experimentInput{{
		Name: "code/train.py", experimentFile: experimentFile{Path: from + "/run.json", SHA256: manifestSHA},
	}}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputs, data, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := cli("experiment", "init", "--profile", writer, "--inputs", inputs, "acme", to).CombinedOutput(); err != nil {
		t.Fatalf("create comparison run: %s %v", out, err)
	}
	out, err := cli("diff", "--profile", writer, "acme", from, to, "--name-status", "--", "code/").CombinedOutput()
	if err != nil || string(out) != "M\tinput \"code/train.py\"\n" {
		t.Fatalf("name-status diff: %s %v", out, err)
	}
	out, err = cli("diff", "--json", "--profile", writer, "acme", from, to, "--", "code").CombinedOutput()
	var changes []runDiffChange
	if err != nil || json.Unmarshal(out, &changes) != nil || len(changes) != 1 ||
		changes[0].Before == nil || changes[0].Before.Path != "/code/train.py" ||
		changes[0].After == nil || changes[0].After.SHA256 != manifestSHA {
		t.Fatalf("JSON diff: %s %v", out, err)
	}
	out, err = cli("diff", "--profile", reviewer, "--json", "acme", to, to).CombinedOutput()
	if err != nil || string(out) != "[]\n" {
		t.Fatalf("identical accessible runs: %s %v", out, err)
	}
	for _, runs := range [][2]string{{from, to}, {to, from}} {
		var stderr bytes.Buffer
		command := cli("diff", "--profile", reviewer, "--json", "acme", runs[0], runs[1], "--", "code")
		command.Stderr = &stderr
		if out, err := command.Output(); err == nil || len(out) != 0 ||
			!strings.Contains(stderr.String(), "a changed input source is unavailable") {
			t.Fatalf("diff exposed a source outside the reviewer's grants: %s %s %v", out, stderr.String(), err)
		}
	}
	t.Log("Run diff compared both digests and denied a changed input source on either side")
}

func testPortableCheckpoints(t *testing.T, f *gatewayFixture, writer, reader *client.Client, base string) {
	t.Helper()
	profile := trainingExperimentProfile(t, f)
	const run = "/experiments/demo"
	cli := func(args ...string) ([]byte, error) {
		full := append([]string{"experiment"}, args...)
		full = append(full, "--profile", profile, "acme", run)
		return exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), full...).CombinedOutput()
	}
	first := filepath.Join(base, "data/experiments/demo/checkpoint-400.npz")
	next := filepath.Join(base, "data/experiments/demo/checkpoint-420.npz")
	for range 2 {
		if out, err := cli("save", "--file", first, "--expect", "0", "--request-id", "portable-400"); err != nil {
			t.Fatalf("save or replay checkpoint: %s %v", out, err)
		}
	}
	if out, err := cli("save", "--file", next, "--expect", "0", "--request-id", "stale"); err == nil ||
		!bytes.Contains(out, []byte("conflict")) {
		t.Fatalf("stale checkpoint save: %s %v", out, err)
	}
	working := filepath.Join(t.TempDir(), "checkpoint.npz")
	if out, err := cli("restore", "--to", working); err != nil || fileSHA256(t, working) != fileSHA256(t, first) {
		t.Fatalf("stale save changed the recoverable checkpoint: %s %v", out, err)
	}
	if out, err := cli("save", "--file", next, "--expect", "1", "--request-id", "portable-420"); err != nil {
		t.Fatalf("save next checkpoint: %s %v", out, err)
	}
	manifest := experimentManifest{RunDirectory: run, Checkpoint: run + "/checkpoint.npz"}
	worker := t.TempDir()
	restored := filepath.Join(worker, "checkpoint.npz")
	if err := restoreExperiment(t.Context(), reader, manifest, restored, 0, io.Discard); err != nil ||
		fileSHA256(t, restored) != fileSHA256(t, next) {
		t.Fatalf("fresh reader did not restore the latest checkpoint: %v", err)
	}
	if out, err := cli("restore", "--to", working, "--version", "1"); err != nil || fileSHA256(t, working) != fileSHA256(t, first) {
		t.Fatalf("restore prior checkpoint: %s %v", out, err)
	}
	if out, err := cli("stage", "--to", worker); err != nil {
		t.Fatalf("stage replacement worker inputs: %s %v", out, err)
	}
	testTrainFromPortableCheckpoint(t, writer, worker)
	t.Log("Portable checkpoint saves replay safely and reject stale writers; a fresh worker resumed from a verified restore")
}

func testTrainFromPortableCheckpoint(t *testing.T, writer *client.Client, local string) {
	t.Helper()
	const input = "/experiments/demo/portable-worker/"
	if err := writer.MkdirAll(t.Context(), input+"code"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"code/train.py", "train.csv", "checkpoint.npz"} {
		// The code and dataset have already been verified by the stage command.
		data, err := os.ReadFile(filepath.Join(local, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteFile(t.Context(), input+name, data); err != nil {
			t.Fatal(err)
		}
	}
	result, err := writer.Run(t.Context(), client.RunRequest{
		Command: []string{"/usr/local/bin/python", "/project" + input + "code/train.py", "--data",
			"/project" + input + "train.csv", "--output", "/project" + input, "--resume", "--epochs", "1"},
		TimeoutSeconds: 60,
	})
	var metrics trainingMetrics
	if err != nil || json.Unmarshal([]byte(result.Stdout), &metrics) != nil || !metrics.Resumed || metrics.Epochs != 421 {
		t.Fatalf("replacement worker did not resume from the restored checkpoint: %v %s %s", err, result.Stdout, result.Stderr)
	}
}

func interruptTraining(t *testing.T, writer *client.Client, base, cgroup, command string) int {
	t.Helper()
	const output = "/project/experiments/demo/"
	// The first command commits epoch 401. Cancellation must prevent the
	// attached execution from reaching the next checkpoint.
	script := command + " --resume --epochs 1 && printf ready > " + output + ".interrupt-ready" +
		" && sleep 40 && " + command + " --resume --epochs 1"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := writer.Run(ctx, client.RunRequest{Command: []string{"/bin/bash", "-c", script}, TimeoutSeconds: 60})
		done <- err
	}()
	resultDir := filepath.Join(base, "data/experiments/demo")
	deadline := time.Now().Add(20 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(resultDir, ".interrupt-ready"))
		if err == nil && string(data) == "ready" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("training stopped before the checkpoint was ready: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("interrupted run did not reach its checkpoint")
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("attached training did not return cancellation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attached training did not stop after cancellation")
	}
	deadline = time.Now().Add(8 * time.Second)
	for {
		entries, err := os.ReadDir(cgroup)
		if err != nil {
			t.Fatal(err)
		}
		active := false
		for _, entry := range entries {
			active = active || entry.IsDir()
		}
		if !active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("interrupted training retained a task cgroup")
		}
		time.Sleep(100 * time.Millisecond)
	}
	data, err := os.ReadFile(filepath.Join(resultDir, "metrics.json"))
	var saved trainingMetrics
	if err != nil || json.Unmarshal(data, &saved) != nil || !saved.Resumed || saved.Epochs != 401 {
		t.Fatalf("interrupted checkpoint did not persist at epoch 401: %v %s", err, data)
	}
	t.Log("interrupted attached training after epoch 401 and verified cgroup cleanup")
	return saved.Epochs
}

func publishTrainingCheckpoint(t *testing.T, writer *client.Client, base, runID string, epochs int, expected uint64) checkpointPointer {
	t.Helper()
	pointer := checkpointPointer{Path: fmt.Sprintf("/experiments/demo/checkpoint-%d.npz", epochs), Epochs: epochs}
	pointer.SHA256 = fileSHA256(t, filepath.Join(base, "data", strings.TrimPrefix(pointer.Path, "/")))
	data, err := json.Marshal(pointer)
	if err != nil {
		t.Fatal(err)
	}
	request := protocol.PublishRequest{Action: "put", Path: bestCheckpoint, Expected: &expected,
		ID: fmt.Sprintf("checkpoint-%d", epochs), Run: runID, Data: data}
	response, err := writer.Publish(t.Context(), request)
	if err != nil || response.Event == nil || response.Event.Before != expected ||
		response.Event.Version != expected+1 || response.Event.Run != runID || response.Event.Actor != "alice" {
		t.Fatalf("publish checkpoint at epoch %d: %+v %v", epochs, response, err)
	}
	return pointer
}

func verifyReviewedCheckpointVersions(t *testing.T, writer, reviewer *client.Client, versions []checkpointPointer) {
	t.Helper()
	stale, err := json.Marshal(versions[0])
	if err != nil {
		t.Fatal(err)
	}
	request := protocol.PublishRequest{Action: "put", Path: bestCheckpoint, Expected: new(uint64(1)), ID: "stale-checkpoint", Data: stale}
	conflict, err := writer.Publish(t.Context(), request)
	if err == nil || conflict.Error != "conflict" || conflict.Current == nil || *conflict.Current != 2 {
		t.Fatalf("stale checkpoint update was not rejected: %+v %v", conflict, err)
	}
	request.ID, request.Expected = "reviewer-checkpoint", new(uint64(2))
	denied, err := reviewer.Publish(t.Context(), request)
	if err == nil || denied.Error != "denied" {
		t.Fatalf("reviewer could update the checkpoint pointer: %+v %v", denied, err)
	}
	for i, want := range versions {
		version := uint64(i + 1)
		request := protocol.PublishRequest{Action: "get", Path: bestCheckpoint, Version: version}
		if i == len(versions)-1 {
			request.Version = 0 // Ensure both failed updates left the latest version at 2.
		}
		response, err := reviewer.Publish(t.Context(), request)
		checkTrainingPointer(t, response, err, want, version)
		data, err := reviewer.ReadFile(t.Context(), want.Path, 1<<20)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != want.SHA256 {
			t.Fatalf("reviewer did not recover checkpoint version %d: %v", version, err)
		}
	}
	t.Log("reviewer verified both published checkpoints; stale and read-only updates were rejected")
}

func verifyPersistedCheckpointVersions(t *testing.T, base string, versions []checkpointPointer) {
	t.Helper()
	if len(versions) != 2 || versions[0].Epochs != 400 || versions[1].Epochs != 420 {
		t.Fatalf("expected two published checkpoint versions, got %+v", versions)
	}
	root, err := os.OpenRoot(filepath.Join(base, "published"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for i, want := range versions {
		version := uint64(i + 1)
		request := protocol.PublishRequest{Action: "get", Path: bestCheckpoint, Version: version}
		response, err := publishstore.Apply(t.Context(), root, "acme", "verifier", request, nil)
		checkTrainingPointer(t, response, err, want, version)
		if fileSHA256(t, filepath.Join(base, "data", strings.TrimPrefix(want.Path, "/"))) != want.SHA256 {
			t.Fatalf("fresh mount checkpoint version %d hash mismatch", version)
		}
	}
}

func checkTrainingPointer(t *testing.T, response protocol.PublishResponse, err error, want checkpointPointer, version uint64) {
	t.Helper()
	var pointer checkpointPointer
	if err != nil || response.Event == nil || response.Event.Version != version ||
		json.Unmarshal(response.Data, &pointer) != nil || pointer != want {
		t.Fatalf("checkpoint pointer version %d: %+v %v", version, response, err)
	}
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
