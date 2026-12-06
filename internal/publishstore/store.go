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

package publishstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

type record struct {
	Event protocol.PublishEvent `json:"event"`
	Data  []byte                `json:"data"`
}

// Apply uses a directory writable only by the trusted publisher. Every numbered
// record contains its bytes and its history event. Linking a fully synced record
// to the next version is the only commit point. Numbered links are immutable.
func Apply(ctx context.Context, root *os.Root, project, actor string, req protocol.PublishRequest, authorize func() error) (protocol.PublishResponse, error) {
	if err := req.Validate(); err != nil {
		return protocol.PublishResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return protocol.PublishResponse{}, err
	}
	key := filepath.Join(project, fmt.Sprintf("%x", sha256.Sum256([]byte(req.Path))))
	if req.Action == "put" {
		if err := root.MkdirAll(key, 0700); err != nil {
			return protocol.PublishResponse{}, err
		}
	}
	dir, err := root.OpenRoot(key)
	if errors.Is(err, os.ErrNotExist) && req.Action != "put" {
		if req.Action == "get" {
			return protocol.PublishResponse{Error: "not_found"}, nil
		}
		return protocol.PublishResponse{}, nil
	}
	if err != nil {
		return protocol.PublishResponse{}, err
	}
	defer func() { _ = dir.Close() }()
	switch req.Action {
	case "put":
		return put(ctx, dir, project, actor, req, authorize)
	case "get":
		version := req.Version
		if version == 0 {
			version, err = head(dir)
			if err != nil {
				return protocol.PublishResponse{}, err
			}
		}
		item, err := read(dir, version)
		if errors.Is(err, os.ErrNotExist) {
			return protocol.PublishResponse{Error: "not_found"}, nil
		}
		return protocol.PublishResponse{Event: &item.Event, Data: item.Data}, err
	default:
		result := protocol.PublishResponse{}
		for version := req.After + 1; version > 0 && len(result.History) < 32; version++ {
			item, err := read(dir, version)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				return protocol.PublishResponse{}, err
			}
			result.History = append(result.History, item.Event)
		}
		return result, nil
	}
}

func put(ctx context.Context, dir *os.Root, project, actor string, req protocol.PublishRequest, authorize func() error) (protocol.PublishResponse, error) {
	before := *req.Expected
	event := protocol.PublishEvent{
		Project: project, Path: req.Path, Version: before + 1, Before: before,
		Actor: actor, ID: req.ID, Run: req.Run, SHA256: fmt.Sprintf("%x", sha256.Sum256(req.Data)),
		Time: time.Now().UTC().Format(time.RFC3339Nano),
	}
	conflict := func() (protocol.PublishResponse, error) {
		if err := authorize(); err != nil {
			return protocol.PublishResponse{}, err
		}
		prior, err := read(dir, event.Version)
		if err == nil && prior.Event.Actor == actor && prior.Event.ID == event.ID &&
			prior.Event.Run == event.Run && prior.Event.SHA256 == event.SHA256 {
			return protocol.PublishResponse{Event: &prior.Event}, syncDir(dir)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return protocol.PublishResponse{}, err
		}
		current, err := head(dir)
		return protocol.PublishResponse{Current: &current, Error: "conflict"}, err
	}
	if before > 0 {
		if _, err := dir.Stat(versionName(before)); errors.Is(err, os.ErrNotExist) {
			return conflict()
		} else if err != nil {
			return protocol.PublishResponse{}, err
		}
	}
	if _, err := dir.Stat(versionName(event.Version)); err == nil {
		return conflict()
	} else if !errors.Is(err, os.ErrNotExist) {
		return protocol.PublishResponse{}, err
	}
	stage := "pending-" + rand.Text()
	file, err := dir.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return protocol.PublishResponse{}, err
	}
	defer func() { _ = dir.Remove(stage) }()
	err = json.NewEncoder(file).Encode(record{Event: event, Data: req.Data})
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return protocol.PublishResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return protocol.PublishResponse{}, err
	}
	if err := authorize(); err != nil {
		return protocol.PublishResponse{}, err
	}
	if err := dir.Link(stage, versionName(event.Version)); errors.Is(err, os.ErrExist) {
		return conflict()
	} else if err != nil {
		return protocol.PublishResponse{}, err
	}
	return protocol.PublishResponse{Event: &event}, syncDir(dir)
}

func syncDir(dir *os.Root) error {
	folder, err := dir.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

func versionName(version uint64) string {
	return strconv.FormatUint(version, 10) + ".json"
}

func head(dir *os.Root) (uint64, error) {
	folder, err := dir.Open(".")
	if err != nil {
		return 0, err
	}
	defer func() { _ = folder.Close() }()
	entries, err := folder.ReadDir(-1)
	if err != nil {
		return 0, err
	}
	var latest uint64
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(name, 10, 64)
		if err == nil {
			latest = max(latest, n)
		}
	}
	return latest, nil
}

func read(dir *os.Root, version uint64) (record, error) {
	var item record
	data, err := dir.ReadFile(versionName(version))
	if err == nil {
		err = json.Unmarshal(data, &item)
	}
	return item, err
}
