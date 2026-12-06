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

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/publishstore"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
)

// PublishConfig enables managed artifacts for selected projects. Directory
// belongs to the publisher and is separate from every agent-visible tree.
type PublishConfig struct {
	Directory string
	Projects  []string
}

func (cfg *Config) validatePublish() error {
	p := cfg.Publish
	if p == nil {
		return nil
	}
	if !filepath.IsAbs(p.Directory) || filepath.Clean(p.Directory) != p.Directory || p.Directory == "/" || len(p.Projects) == 0 {
		return fmt.Errorf("publish requires a private absolute directory and explicit projects")
	}
	seen := make(map[string]bool)
	for _, project := range p.Projects {
		if _, ok := cfg.Projects[project]; !ok || seen[project] {
			return fmt.Errorf("publish requires unique existing projects")
		}
		seen[project] = true
	}
	for _, policy := range cfg.Projects {
		for _, root := range []string{policy.Root, policy.RunsRoot, policy.StateRoot, policy.RuntimeRoot} {
			if root != "" && (p.Directory == root || strings.HasPrefix(p.Directory, strings.TrimSuffix(root, "/")+"/") ||
				strings.HasPrefix(root, p.Directory+"/")) {
				return fmt.Errorf("publish storage must be separate from project data, runs, state, and runtimes")
			}
		}
	}
	return nil
}

func (s Server) publish(ctx context.Context, a access, key ssh.PublicKey, ch ssh.Channel) {
	result := protocol.PublishResponse{}
	defer func() {
		err := json.NewEncoder(ch).Encode(result)
		sendExit(ch, err)
	}()
	bodyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stop := context.AfterFunc(bodyCtx, func() { _ = ch.Close() })
	var req protocol.PublishRequest
	err := protocol.Decode(ch, &req, protocol.MaxBoardRequestBytes)
	stopped := stop()
	cancel()
	if err != nil || !stopped || req.Validate() != nil {
		result.Error = "invalid_request"
		return
	}

	cfg, err := s.sessionConfig(a, key)
	if err != nil || ctx.Err() != nil {
		result.Error = "denied"
		return
	}
	viewPath := req.Path
	source, allowed := a.policy.ResolveProjectFile(a.user, "/project"+viewPath, req.Action == "put")
	if !allowed {
		result.Error = "denied"
		return
	}
	if cfg.Publish == nil || !slices.Contains(cfg.Publish.Projects, a.project) {
		result.Error = "disabled"
		return
	}
	directory := cfg.Publish.Directory
	authorize := func() error {
		current, err := s.sessionConfig(a, key)
		if err != nil || ctx.Err() != nil || current.Publish == nil ||
			current.Publish.Directory != directory || !slices.Contains(current.Publish.Projects, a.project) {
			return os.ErrPermission
		}
		currentSource, allowed := a.policy.ResolveProjectFile(a.user, "/project"+viewPath, req.Action == "put")
		if !allowed || source != currentSource {
			return os.ErrPermission
		}
		return nil
	}
	real, err := filepath.EvalSymlinks(directory)
	if err != nil || real != directory {
		result.Error = "unavailable"
		return
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		result.Error = "unavailable"
		return
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil || info.Mode().Perm() != 0700 {
		result.Error = "unavailable"
		return
	}
	req.Path = source
	result, err = publishstore.Apply(ctx, root, a.project, a.user, req, authorize)
	switch {
	case errors.Is(err, os.ErrPermission):
		result = protocol.PublishResponse{Error: "denied"}
	case err != nil:
		s.Log.Printf("publish failed user=%s project=%s: %v", a.user, a.project, err)
		result = protocol.PublishResponse{Error: "outcome_unknown"}
	case req.Action != "put" && authorize() != nil:
		result = protocol.PublishResponse{Error: "denied"}
	}
	// A grant may give the source a different name in each view. Events
	// expose only the name this caller resolved and was allowed to request.
	if result.Event != nil {
		result.Event.Path = viewPath
	}
	for i := range result.History {
		result.History[i].Path = viewPath
	}
}
