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

package trace

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

const maxTaskEpisodes = 32
const maxTaskEvents = 2048
const maxTaskOwners = 4096

// Write the marker before committing the episode index. A reader checks the
// committed header, so interrupted starts cannot appear in a timeline.
func indexTask(root *os.Root, header protocol.TraceHeader) error {
	base := filepath.Join(".tasks", header.Project, header.Task, header.Owner, header.Run)
	if err := root.MkdirAll(base, 0700); err != nil {
		return err
	}
	for dir := filepath.Dir(base); ; dir = filepath.Dir(dir) {
		if err := syncDirectory(root, dir); err != nil {
			return err
		}
		if dir == "." {
			return nil
		}
	}
}

func readTask(ctx context.Context, root *os.Root, access Access, task string) (protocol.TraceResponse, error) {
	view := protocol.TraceTaskView{ID: task, Episodes: []protocol.TraceHeader{}, Events: []protocol.TraceTaskEvent{}}
	taskIndex := filepath.Join(".tasks", access.Project, task)
	owners := []string{access.Owner}
	if access.ReadProject {
		var err error
		owners, view.Truncated, err = taskDirectories(root, taskIndex, maxTaskOwners)
		if err != nil {
			return protocol.TraceResponse{}, err
		}
	}
	visible := make(map[protocol.TraceHandoff]bool)
	for _, owner := range owners {
		runs, more, err := taskDirectories(root, filepath.Join(taskIndex, owner), maxTaskEpisodes)
		if err != nil {
			return protocol.TraceResponse{}, err
		}
		view.Truncated = view.Truncated || more
		for _, run := range runs {
			if len(view.Episodes) == maxTaskEpisodes {
				view.Truncated = true
				break
			}
			if err := ctx.Err(); err != nil {
				return protocol.TraceResponse{}, err
			}
			data, err := readLimited(root, filepath.Join(access.Project, owner, run, "episode.json"), indexLimit)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return protocol.TraceResponse{}, err
			}
			var index episode
			if err := json.Unmarshal(data, &index); err != nil {
				return protocol.TraceResponse{}, err
			}
			h := index.Header
			if h.Project != access.Project || h.Owner != owner || h.Run != run || h.Task != task {
				continue
			}
			view.Episodes = append(view.Episodes, h)
			visible[protocol.TraceHandoff{Owner: owner, Run: run}] = true
			for _, item := range index.Entries {
				record := item.Record
				record.Event.Data, record.Event.Sources = nil, nil
				view.Events = append(view.Events, protocol.TraceTaskEvent{Owner: owner, Run: run, Record: record})
			}
		}
	}
	orderTaskEvents(&view, visible)
	if err := access.Authorize(false, nil); err != nil {
		return protocol.TraceResponse{}, err
	}
	return protocol.TraceResponse{Task: &view}, nil
}

func taskDirectories(root *os.Root, name string, limit int) ([]string, bool, error) {
	dir, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	names := make([]string, 0, min(limit, len(entries)))
	for _, entry := range entries[:min(limit, len(entries))] {
		if entry.IsDir() && protocol.ValidTraceID(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	return names, len(entries) > limit, nil
}

func orderTaskEvents(view *protocol.TraceTaskView, visible map[protocol.TraceHandoff]bool) {
	slices.SortFunc(view.Events, func(a, b protocol.TraceTaskEvent) int {
		if order := a.Record.At.Compare(b.Record.At); order != 0 {
			return order
		}
		if order := strings.Compare(a.Owner, b.Owner); order != 0 {
			return order
		}
		if order := strings.Compare(a.Run, b.Run); order != 0 {
			return order
		}
		return a.Record.Sequence - b.Record.Sequence
	})
	if len(view.Events) > maxTaskEvents {
		view.Events = view.Events[:maxTaskEvents]
		view.Truncated = true
	}
	for i := range view.Events {
		event := &view.Events[i].Record.Event
		if event.Handoff != nil && !visible[*event.Handoff] {
			event.Handoff = nil
		}
	}
}
