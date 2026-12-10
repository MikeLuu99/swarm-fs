/*
 * Swarm-FS, Copyright 2026, The Swarm-FS Authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     https://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/telemetry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type telemetryModeBenchmark struct {
	Mode             string    `json:"mode"`
	SamplesMS        []float64 `json:"samples_ms"`
	P50MS            float64   `json:"p50_ms"`
	P95MS            float64   `json:"p95_ms"`
	VisibleSamplesMS []float64 `json:"visible_samples_ms"`
	VisibleP50MS     float64   `json:"visible_p50_ms"`
}

func telemetryPercentile(samples []float64, fraction float64) float64 {
	ordered := slices.Clone(samples)
	slices.Sort(ordered)
	return ordered[int(math.Ceil(fraction*float64(len(ordered))))-1]
}

func benchmarkTelemetry(t *testing.T, remote *client.Client, remoteStorage bool) {
	t.Helper()
	count, err := strconv.Atoi(os.Getenv("SWARM_TELEMETRY_SAMPLES"))
	if err != nil || count < 3 || count > 32 {
		t.Fatal("the telemetry benchmark needs 3 to 32 samples per mode")
	}
	var modes []telemetryModeBenchmark
	var sessions []*mcp.ClientSession
	for _, mode := range []string{"off", "metadata", "full"} {
		options := mcpserver.Options{Groups: mcpserver.Groups{Bash: true}}
		if mode != "off" {
			run := "benchmark-" + mode
			opened, err := remote.Trace(t.Context(), protocol.TraceRequest{
				Action: "start", Run: run, CaptureContent: mode == "full", Event: &protocol.TraceEvent{ID: "start"},
			})
			if err != nil {
				t.Fatal(err)
			}
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			queue, err := telemetry.OpenQueue(filepath.Join(base, "spool"), remote.TraceScope())
			if err != nil {
				t.Fatal(err)
			}
			options.Trace = remote
			options.TraceRun = run
			options.TraceContent = mode == "full"
			options.TraceQueue = queue
			options.TraceRevision = opened.ViewRevision
		}
		modes = append(modes, telemetryModeBenchmark{Mode: mode})
		sessions = append(sessions, fixtureMCPWithOptions(t, remote, options))
	}
	input := mcpserver.BashInput{Command: "printf telemetry-benchmark", TimeoutSeconds: 45}
	for round := range count + 1 {
		for position := range modes {
			i := (round + position) % len(modes)
			begin := time.Now()
			response, failed := mcpCall[client.RunResult](t, sessions[i], "bash", input)
			elapsed := float64(time.Since(begin)) / float64(time.Millisecond)
			if failed || response.Result.Stdout != "telemetry-benchmark" || response.Result.ExitCode != 0 {
				t.Fatalf("%s benchmark tool failed: %+v", modes[i].Mode, response)
			}
			visible := elapsed
			if modes[i].Mode != "off" {
				view := protocol.TraceRequest{Action: "show", Run: "benchmark-" + modes[i].Mode, Content: modes[i].Mode == "full"}
				timeline := waitTraceRecords(t, remote, view, 1+4*(round+1))
				if view.Content {
					for _, record := range timeline.Records[len(timeline.Records)-4:] {
						if record.Origin == "harness" && len(record.Event.Data) == 0 {
							t.Fatal("full capture benchmark omitted tool data")
						}
					}
				}
				visible = float64(time.Since(begin)) / float64(time.Millisecond)
			}
			if round > 0 {
				modes[i].SamplesMS = append(modes[i].SamplesMS, elapsed)
				modes[i].VisibleSamplesMS = append(modes[i].VisibleSamplesMS, visible)
			}
		}
	}
	for i := range modes {
		mode := &modes[i]
		if mode.Mode != "off" {
			traceFixtureUpdate(t, remote, "benchmark-"+mode.Mode, "seal", protocol.TraceEvent{ID: "seal"})
		}
		mode.P50MS = telemetryPercentile(mode.SamplesMS, 0.50)
		mode.P95MS = telemetryPercentile(mode.SamplesMS, 0.95)
		mode.VisibleP50MS = telemetryPercentile(mode.VisibleSamplesMS, 0.50)
		t.Logf("telemetry %s: %d samples, response p50 %.1f ms, p95 %.1f ms, remote visibility p50 %.1f ms",
			mode.Mode, count, mode.P50MS, mode.P95MS, mode.VisibleP50MS)
	}
	storage := "JuiceFS file objects / SQLite"
	if remoteStorage {
		storage = "Cloudflare R2 / Neon PostgreSQL"
	}
	data, err := json.MarshalIndent(struct {
		Storage string                   `json:"storage"`
		Modes   []telemetryModeBenchmark `json:"modes"`
	}{Storage: storage, Modes: modes}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "telemetry.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
