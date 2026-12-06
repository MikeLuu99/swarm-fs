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

// Package gateway authenticates mount clients and launches isolated SFTP workers.
package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/MikeLuu99/swarm-fs/internal/boardconfig"
	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/internal/identity"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"

	"golang.org/x/crypto/ssh"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// Config is administrator-owned. User project memberships select roles from
// Projects; a remote client never supplies a Policy, role, or host path.
type Config struct {
	Listen             string
	HostKeyFile        string
	WorkerExecutable   string
	MaxSessionSeconds  int
	MaxConnections     int
	Runner             sandbox.RunnerConfig
	Users              map[string]User
	Projects           map[string]sandbox.Policy
	BoardEnabled       *bool               `json:",omitempty"`
	BoardServiceSocket string              `json:",omitempty"`
	Board              *boardconfig.Config `json:",omitempty"`
	Execution          *ExecutionConfig    `json:",omitempty"`
	Publish            *PublishConfig      `json:",omitempty"`
}

// ExecutionConfig explicitly enables native code for members of named projects.
// Filesystem access alone does not enable execution. Busy requests are refused;
// scheduling and retries belong to the caller.
type ExecutionConfig struct {
	Projects      []string
	MaxSeconds    int
	MaxConcurrent int
}

type User = identity.User

// AccessView describes this authenticated connection's effective policy. The
// digest is a cache namespace, not a credential or a source of additional grants.
type AccessView struct {
	Version  int
	Revision string
}

type access struct {
	user, project string
	policy        sandbox.Policy
	revision      [32]byte
}

func ReadConfig(file string) (*Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return DecodeConfig(data)
}

// DecodeConfig validates a trusted policy before it is written or served.
func DecodeConfig(data []byte) (*Config, error) {
	var cfg Config
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&cfg); err != nil {
		return nil, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected one JSON configuration object")
	}
	if !filepath.IsAbs(cfg.HostKeyFile) || !filepath.IsAbs(cfg.WorkerExecutable) || filepath.Clean(cfg.WorkerExecutable) != cfg.WorkerExecutable {
		return nil, fmt.Errorf("host key and sandbox worker executable must be absolute paths")
	}
	if err := cfg.Runner.Validate(); err != nil {
		return nil, err
	}
	if cfg.Listen == "" || cfg.MaxSessionSeconds < 1 || cfg.MaxSessionSeconds > 86400 || cfg.MaxConnections < 1 || cfg.MaxConnections > 4096 {
		return nil, fmt.Errorf("listen address, session lifetime (1..86400 seconds), and connection limit (1..4096) required")
	}
	if e := cfg.Execution; e != nil {
		if cfg.Runner.Type != "gvisor" || e.MaxSeconds < 1 || e.MaxSeconds > cfg.MaxSessionSeconds || e.MaxConcurrent < 1 || e.MaxConcurrent > cfg.MaxConnections || len(e.Projects) == 0 {
			return nil, fmt.Errorf("execution requires gvisor, a session-bounded duration, concurrency within the connection limit, and explicit projects")
		}
		seen := map[string]bool{}
		for _, project := range e.Projects {
			if _, ok := cfg.Projects[project]; !ok || seen[project] {
				return nil, fmt.Errorf("execution requires unique existing projects")
			}
			seen[project] = true
		}
	}
	if cfg.BoardServiceSocket != "" && (!filepath.IsAbs(cfg.BoardServiceSocket) || filepath.Clean(cfg.BoardServiceSocket) != cfg.BoardServiceSocket || cfg.BoardServiceSocket == "/") {
		return nil, fmt.Errorf("invalid board service socket")
	}
	if cfg.Board != nil {
		var roots []string
		for _, project := range cfg.Projects {
			roots = append(roots, project.Root, project.RunsRoot, project.RuntimeRoot, project.StateRoot)
		}
		socket := cfg.BoardServiceSocket
		if socket == "" {
			socket = boardrpc.DefaultSocket
		}
		if err := boardconfig.ValidateRoots(*cfg.Board, socket, roots); err != nil {
			return nil, err
		}
	}
	for project, p := range cfg.Projects {
		if !identifier.MatchString(project) || len(p.Agents) != 0 {
			return nil, fmt.Errorf("project %q: use Users memberships, not Policy.Agents", project)
		}
	}
	if err := cfg.validatePublish(); err != nil {
		return nil, err
	}
	for name, user := range cfg.Users {
		if !identifier.MatchString(name) || len(user.PublicKeys) == 0 {
			return nil, fmt.Errorf("invalid user %q or missing public keys", name)
		}
		for _, line := range user.PublicKeys {
			if _, err := ParsePublicKey(line); err != nil {
				return nil, fmt.Errorf("invalid public key for user %s: %w", name, err)
			}
		}
		for name, roles := range user.Projects {
			p, ok := cfg.Projects[name]
			if !ok || len(roles) == 0 {
				return nil, fmt.Errorf("unknown project %q or empty roles", name)
			}
			for _, role := range roles {
				if _, ok := p.Roles[role]; !ok {
					return nil, fmt.Errorf("unknown role %q in project %s", role, name)
				}
			}
		}
	}
	return &cfg, nil
}

// ParsePublicKey accepts exactly one ordinary key, without authorized_keys
// options or certificates. This prototype uses explicit administrator-approved keys.
func ParsePublicKey(line string) (ssh.PublicKey, error) { return identity.ParsePublicKey(line) }

// ReadFilesystemConfig isolates the optional board section before filesystem
// validation. Management writes still use strict DecodeConfig. Invalid overall
// JSON or identity/filesystem settings always fail closed.
func ReadFilesystemConfig(file string) (*Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	delete(fields, "Board")
	delete(fields, "BoardServiceSocket")
	delete(fields, "BoardEnabled")
	data, err = json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return DecodeConfig(data)
}

func (c *Config) authorize(login string, key ssh.PublicKey) (access, error) {
	principal, err := identity.Authorize(c.Users, login, key)
	if err != nil {
		return access{}, err
	}
	name, project := principal.User, principal.Project
	selected := project != ""
	user := c.Users[name]
	a := access{user: name, project: project}
	if selected {
		roles := user.Projects[project]
		p, ok := c.Projects[project]
		if !ok || len(roles) == 0 {
			return access{}, os.ErrPermission
		}
		p.Agents = map[string][]string{name: roles}
		a.policy = p
	}
	// Detect key, membership, policy, worker, or lifetime changes during a session.
	data, err := json.Marshal(struct {
		User      User
		Policy    sandbox.Policy
		Worker    string
		Lifetime  int
		Runner    sandbox.RunnerConfig
		Execution *ExecutionConfig
	}{user, a.policy, c.WorkerExecutable, c.MaxSessionSeconds, c.Runner, c.Execution})
	if err != nil {
		return access{}, errors.New("cannot resolve access policy")
	}
	a.revision = sha256.Sum256(data)
	return a, nil
}
