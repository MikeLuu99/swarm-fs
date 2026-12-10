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
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/telemetry"
)

func traceCommand(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, `Telemetry and Trace. Put flags before PROJECT.
  swarm-fs trace start [--capture-content] [--training --harness NAME --policy REV]
    [--task TASK] [--data-file GOAL.json] PROJECT RUN
  swarm-fs trace record --id EVENT --kind KIND [--attempt ATTEMPT] [--name NAME]
    [--status STATUS] [--data-file FILE] [--source PROJECT_PATH]
    [--target-owner NAME --target-run RUN] PROJECT RUN
  swarm-fs trace interrupt|resume --id EVENT PROJECT RUN
  swarm-fs trace seal [--spool DIR] PROJECT RUN
  swarm-fs trace show [--owner NAME] [--json | --content] PROJECT RUN
  swarm-fs trace task [--json] PROJECT TASK
  swarm-fs trace flush [--spool DIR] PROJECT [RUN]
  swarm-fs trace export PROJECT RUN
  swarm-fs trace dataset PROJECT RUN

All commands accept --profile FILE and --timeout (default 30s).
Use --data-file - to read one JSON value from stdin. Repeat --source for
several project paths. Each tool or model attempt needs a start and a result.
Kinds: tool_start, tool_result, model_request, model_response, goal,
memory_read, memory_write, handoff, artifact, reward, note.`)
		return err
	}
	req := protocol.TraceRequest{Action: args[0]}
	action := req.Action
	event := protocol.TraceEvent{}
	f := flag.NewFlagSet("trace "+req.Action, flag.ContinueOnError)
	profile := f.String("profile", "", "existing pinned SSH profile")
	timeout := f.Duration("timeout", 30*time.Second, "operation deadline")
	jsonOut := false
	dataFile := ""
	spoolPath := ""
	var target protocol.TraceHandoff
	switch req.Action {
	case "start":
		event.ID = "start"
		f.BoolVar(&req.CaptureContent, "capture-content", false, "store supplied payloads")
		f.BoolVar(&req.Training, "training", false, "opt in to training export")
		f.StringVar(&req.Harness, "harness", "", "harness version or name")
		f.StringVar(&req.BehaviorPolicy, "policy", "", "exact behavior policy revision")
		f.StringVar(&req.Task, "task", "", "shared task ID")
		f.StringVar(&dataFile, "data-file", "", "JSON goal and context metadata")
		addTraceSourceFlag(f, &event)
	case "record":
		f.StringVar(&event.ID, "id", "", "stable event ID")
		f.StringVar(&event.Kind, "kind", "", "event kind")
		f.StringVar(&event.Attempt, "attempt", "", "tool or model attempt ID")
		f.StringVar(&event.Name, "name", "", "short event name")
		f.StringVar(&event.Status, "status", "", "short outcome status")
		f.StringVar(&dataFile, "data-file", "", "JSON event payload")
		f.StringVar(&target.Owner, "target-owner", "", "handoff recipient identity")
		f.StringVar(&target.Run, "target-run", "", "handoff recipient episode")
		addTraceSourceFlag(f, &event)
	case "interrupt", "resume":
		f.StringVar(&event.ID, "id", "", "stable event ID")
	case "seal":
		event.ID = "seal"
		f.StringVar(&spoolPath, "spool", "", "private spool to drain before sealing")
	case "show":
		f.StringVar(&req.Owner, "owner", "", "trace owner for a reviewer")
		f.BoolVar(&req.Content, "content", false, "include authorized content as JSON")
		f.BoolVar(&jsonOut, "json", false, "write JSON")
	case "export":
		jsonOut = true
	case "task":
		f.BoolVar(&jsonOut, "json", false, "write JSON")
	case "flush":
		f.StringVar(&spoolPath, "spool", "", "private directory for pending trace results")
	case "dataset":
		req.Action = "export"
	default:
		return fmt.Errorf("unknown trace command; run swarm-fs trace help")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if (f.NArg() != 2 && (action != "flush" || f.NArg() != 1)) || *timeout <= 0 || *timeout > 24*time.Hour {
		return fmt.Errorf("provide PROJECT RUN and a positive timeout of at most 24h")
	}
	if dataFile != "" {
		var err error
		event.Data, err = readTraceData(dataFile, stdin)
		if err != nil {
			return err
		}
	}
	if target.Owner != "" || target.Run != "" {
		event.Handoff = &target
	}
	switch req.Action {
	case "task":
		req.Task = f.Arg(1)
	case "show", "export", "flush":
		req.Run = f.Arg(1)
	default:
		req.Run = f.Arg(1)
		req.Event = &event
	}
	if action != "flush" {
		if err := req.Validate(); err != nil {
			return err
		}
	} else if req.Run != "" && !protocol.ValidTraceID(req.Run) {
		return fmt.Errorf("invalid trace run")
	}
	var err error
	if *profile == "" {
		*profile, err = mountclient.DefaultProfile()
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	remote, err := client.FromProfile(ctx, *profile, f.Arg(0))
	if err != nil {
		return err
	}
	if action == "flush" {
		queue, err := openTraceQueue(remote, spoolPath)
		if err != nil {
			return err
		}
		report, replayErr := queue.Flush(ctx, remote, req.Run)
		return errors.Join(json.NewEncoder(stdout).Encode(report), replayErr)
	}
	if action == "seal" {
		if err := drainTraceBeforeSeal(ctx, remote, spoolPath, req.Run); err != nil {
			return err
		}
	}
	result, err := remote.Trace(ctx, req)
	if err != nil {
		return err
	}
	if action == "dataset" {
		rows, err := telemetry.Dataset(result)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(stdout)
		for _, row := range rows {
			if err := enc.Encode(row); err != nil {
				return err
			}
		}
		return nil
	}
	if action == "task" && !jsonOut {
		return showTraceTask(stdout, result.Task)
	}
	if req.Action != "show" || jsonOut || req.Content {
		return json.NewEncoder(stdout).Encode(result)
	}
	return showTrace(stdout, result)
}

func openTraceQueue(remote *client.Client, base string) (*telemetry.Queue, error) {
	base, err := traceSpoolPath(base)
	if err != nil {
		return nil, err
	}
	return telemetry.OpenQueue(base, remote.TraceScope())
}

func traceSpoolPath(base string) (string, error) {
	if base == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(dir, "swarm-fs", "trace-spool")
	}
	return base, nil
}

func drainTraceBeforeSeal(ctx context.Context, remote *client.Client, base, run string) error {
	base, err := traceSpoolPath(base)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) != base {
		return fmt.Errorf("provide a clean absolute spool path")
	}
	if _, err := os.Stat(filepath.Join(base, remote.TraceScope())); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	queue, err := telemetry.OpenQueue(base, remote.TraceScope())
	if err != nil {
		return err
	}
	if _, err := queue.Drain(ctx, remote, run); err != nil {
		return fmt.Errorf("deliver queued outcomes before sealing: %w", err)
	}
	return nil
}

func showTraceTask(stdout io.Writer, task *protocol.TraceTaskView) error {
	if task == nil {
		return fmt.Errorf("gateway returned no task timeline")
	}
	if _, err := fmt.Fprintf(stdout, "%s  %d episodes\n", task.ID, len(task.Episodes)); err != nil {
		return err
	}
	for _, item := range task.Events {
		r := item.Record
		target := ""
		if r.Event.Handoff != nil {
			target = "\t" + r.Event.Handoff.Owner + "/" + r.Event.Handoff.Run
		}
		if _, err := fmt.Fprintf(stdout, "%s\t%s/%s\t%s\t%s\t%s%s\n",
			r.At.Format(time.RFC3339Nano), item.Owner, item.Run, r.Origin, r.Event.Kind, r.Event.Status, target); err != nil {
			return err
		}
	}
	if task.Truncated {
		_, err := fmt.Fprintln(stdout, "Timeline reached the server limit.")
		return err
	}
	return nil
}

func addTraceSourceFlag(f *flag.FlagSet, event *protocol.TraceEvent) {
	f.Func("source", "project path the payload depends on (repeatable)", func(path string) error {
		event.Sources = append(event.Sources, path)
		return nil
	})
}

func readTraceData(filename string, stdin io.Reader) ([]byte, error) {
	var input = stdin
	if filename != "-" {
		f, err := os.Open(filename)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		input = f
	}
	data, err := io.ReadAll(io.LimitReader(input, protocol.MaxTracePayload+1))
	if err != nil {
		return nil, err
	}
	if len(data) > protocol.MaxTracePayload || !json.Valid(data) {
		return nil, fmt.Errorf("trace payload must be one JSON value within %d bytes", protocol.MaxTracePayload)
	}
	return data, nil
}

func showTrace(stdout io.Writer, result protocol.TraceResponse) error {
	h := result.Header
	if h == nil {
		return fmt.Errorf("gateway returned no trace header")
	}
	if _, err := fmt.Fprintf(stdout, "%s/%s/%s  %s\n", h.Project, h.Owner, h.Run, h.State); err != nil {
		return err
	}
	for _, r := range result.Records {
		e := r.Event
		details := ""
		if e.Execution != nil {
			details = fmt.Sprintf("\trun=%s exit=%d", e.Execution.RunID, e.Execution.ExitCode)
			if e.Execution.ErrorCode != "" {
				details += " error=" + e.Execution.ErrorCode
			}
		}
		if _, err := fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%dms%s\n",
			r.Sequence, r.At.Format(time.RFC3339Nano), r.Origin, e.Kind, e.Name, e.Attempt, e.Status, e.DurationMS, details); err != nil {
			return err
		}
	}
	return nil
}
