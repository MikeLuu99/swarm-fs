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
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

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
	Listen            string
	HostKeyFile       string
	WorkerExecutable  string
	MaxSessionSeconds int
	MaxConnections    int
	// MaxConnectionsPerIdentity also caps authenticated connections per user.
	// Zero applies only the global MaxConnections.
	MaxConnectionsPerIdentity int `json:",omitempty"`
	// RunRetentionSeconds removes finished native run directories once they
	// are older than this many seconds. Zero retains every run.
	RunRetentionSeconds int `json:",omitempty"`
	Runner              sandbox.RunnerConfig
	Users               map[string]User
	Projects            map[string]sandbox.Policy
	BoardEnabled        *bool               `json:",omitempty"`
	BoardServiceSocket  string              `json:",omitempty"`
	Board               *boardconfig.Config `json:",omitempty"`
	Execution           *ExecutionConfig    `json:",omitempty"`
	Publish             *PublishConfig      `json:",omitempty"`
	Trace               *TraceConfig        `json:",omitempty"`
}

// ExecutionConfig explicitly enables native code for members of named projects.
// Filesystem access alone does not enable execution. Busy requests are refused;
// scheduling and retries belong to the caller.
type ExecutionConfig struct {
	Projects      []string
	MaxSeconds    int
	MaxConcurrent int
	// MaxConcurrentPerProject also caps executions per project. Zero applies
	// only the global MaxConcurrent.
	MaxConcurrentPerProject int                 `json:",omitempty"`
	Roles                   map[string][]string `json:",omitempty"`
	// MaxRunBytes stops an execution whose /work and /output exceed this many
	// bytes. Zero applies no disk limit.
	MaxRunBytes int64 `json:",omitempty"`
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
	execution     executionPolicy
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
	if err := cfg.Decode(data); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Decode reads the JSON structure, retaining defaults for omitted fields.
// Setup callers must validate the effective configuration before using it.
func (cfg *Config) Decode(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(cfg); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one JSON configuration object")
	}
	return nil
}

// Validate checks the effective gateway configuration before it is saved or served.
func (cfg *Config) Validate() error {
	if !filepath.IsAbs(cfg.HostKeyFile) || !filepath.IsAbs(cfg.WorkerExecutable) || filepath.Clean(cfg.WorkerExecutable) != cfg.WorkerExecutable {
		return fmt.Errorf("host key and sandbox worker executable must be absolute paths")
	}
	if err := cfg.Runner.Validate(); err != nil {
		return err
	}
	if cfg.Listen == "" || cfg.MaxSessionSeconds < 1 || cfg.MaxSessionSeconds > 86400 || cfg.MaxConnections < 1 || cfg.MaxConnections > 4096 {
		return fmt.Errorf("listen address, session lifetime (1..86400 seconds), and connection limit (1..4096) required")
	}
	if int64(cfg.RunRetentionSeconds) > math.MaxInt64/int64(time.Second) {
		return fmt.Errorf("run retention exceeds the supported duration")
	}
	if cfg.RunRetentionSeconds < 0 || cfg.RunRetentionSeconds > 0 && cfg.RunRetentionSeconds <= cfg.MaxSessionSeconds {
		return fmt.Errorf("run retention must exceed the session lifetime; use 0 to retain every run")
	}
	if cfg.MaxConnectionsPerIdentity < 0 || cfg.MaxConnectionsPerIdentity > cfg.MaxConnections {
		return fmt.Errorf("connections per identity must not exceed MaxConnections")
	}
	if e := cfg.Execution; e != nil {
		if cfg.Runner.Type != "gvisor" || e.MaxSeconds < 1 || e.MaxSeconds > cfg.MaxSessionSeconds || e.MaxConcurrent < 1 || e.MaxConcurrent > cfg.MaxConnections || len(e.Projects) == 0 {
			return fmt.Errorf("execution requires gvisor, a session-bounded duration, concurrency within the connection limit, and explicit projects")
		}
		if e.MaxRunBytes < 0 {
			return fmt.Errorf("execution disk limit cannot be negative")
		}
		if e.MaxConcurrentPerProject < 0 || e.MaxConcurrentPerProject > e.MaxConcurrent {
			return fmt.Errorf("execution concurrency per project must not exceed MaxConcurrent")
		}
		seen := map[string]bool{}
		for _, project := range e.Projects {
			if _, ok := cfg.Projects[project]; !ok || seen[project] {
				return fmt.Errorf("execution requires unique existing projects")
			}
			seen[project] = true
		}
		for project, roles := range e.Roles {
			if !seen[project] || len(roles) == 0 {
				return fmt.Errorf("execution role restrictions require an enabled project and at least one role")
			}
			for _, role := range roles {
				if _, ok := cfg.Projects[project].Roles[role]; !ok {
					return fmt.Errorf("unknown execution role %q in project %q", role, project)
				}
			}
		}
	}
	if cfg.BoardServiceSocket != "" && (!filepath.IsAbs(cfg.BoardServiceSocket) || filepath.Clean(cfg.BoardServiceSocket) != cfg.BoardServiceSocket || cfg.BoardServiceSocket == "/") {
		return fmt.Errorf("invalid board service socket")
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
			return err
		}
	}
	for project, p := range cfg.Projects {
		if !identifier.MatchString(project) || len(p.Agents) != 0 {
			return fmt.Errorf("project %q: use Users memberships, not Policy.Agents", project)
		}
	}
	if err := cfg.validateProjectIsolation(); err != nil {
		return err
	}
	if err := cfg.validatePublish(); err != nil {
		return err
	}
	if err := cfg.validateTrace(); err != nil {
		return err
	}
	for name, user := range cfg.Users {
		if !identifier.MatchString(name) || len(user.PublicKeys) == 0 {
			return fmt.Errorf("invalid user %q or missing public keys", name)
		}
		for _, line := range user.PublicKeys {
			if _, err := ParsePublicKey(line); err != nil {
				return fmt.Errorf("invalid public key for user %s: %w", name, err)
			}
		}
		for name, roles := range user.Projects {
			p, ok := cfg.Projects[name]
			if !ok || len(roles) == 0 {
				return fmt.Errorf("unknown project %q or empty roles", name)
			}
			for _, role := range roles {
				if _, ok := p.Roles[role]; !ok {
					return fmt.Errorf("unknown role %q in project %s", role, name)
				}
			}
		}
	}
	return nil
}

// validateProjectIsolation checks the worker path layout without requiring the
// volume to be mounted. The runner also checks the actual paths for symlinks.
func (cfg *Config) validateProjectIsolation() error {
	for name, project := range cfg.Projects {
		for owner, other := range cfg.Projects {
			protected := []string{other.RunsRoot, other.StateRoot, other.RuntimeRoot}
			for _, grants := range project.Roles {
				for _, grant := range grants {
					source := filepath.Join(project.Root, grant.Path)
					for _, root := range protected {
						if projectPathsOverlap(source, root) {
							return fmt.Errorf("project %q grant %q overlaps protected storage of project %q", name, grant.Path, owner)
						}
					}
				}
			}
			if name == owner {
				continue
			}
			for _, private := range []string{project.RunsRoot, project.StateRoot} {
				for _, root := range protected {
					if projectPathsOverlap(private, root) {
						return fmt.Errorf("project %q private storage overlaps protected storage of project %q", name, owner)
					}
				}
			}
		}
	}
	return nil
}

func projectPathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	separator := string(filepath.Separator)
	return a == b || strings.HasPrefix(a, strings.TrimSuffix(b, separator)+separator) ||
		strings.HasPrefix(b, strings.TrimSuffix(a, separator)+separator)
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
	return decodeFilesystemConfig(data)
}

func decodeFilesystemConfig(data []byte) (*Config, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	delete(fields, "Board")
	delete(fields, "BoardServiceSocket")
	delete(fields, "BoardEnabled")
	data, err := json.Marshal(fields)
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
	a := access{user: name, project: project}
	if project != "" {
		roles := c.Users[name].Projects[project]
		p, ok := c.Projects[project]
		if !ok || len(roles) == 0 {
			return access{}, os.ErrPermission
		}
		p.Agents = map[string][]string{name: roles}
		selectedRoles := make(map[string][]sandbox.Grant, len(roles))
		for _, role := range roles {
			selectedRoles[role] = p.Roles[role]
		}
		p.Roles = selectedRoles
		a.policy = p
		a.execution = c.executionFor(a)
	}
	// Authentication checks the current key and membership on every policy read.
	// The file revision covers only the selected worker view.
	data, err := json.Marshal(struct {
		Policy   sandbox.Policy
		Worker   string
		Lifetime int
		Runner   sandbox.RunnerConfig
	}{a.policy, c.WorkerExecutable, c.MaxSessionSeconds, c.Runner})
	if err != nil {
		return access{}, errors.New("cannot resolve access policy")
	}
	a.revision = sha256.Sum256(data)
	return a, nil
}

type executionPolicy struct{ maxSeconds, maxConcurrent, perProject int }

func (c *Config) executionFor(a access) executionPolicy {
	e := c.Execution
	if e == nil || !slices.Contains(e.Projects, a.project) {
		return executionPolicy{}
	}
	if roles, restricted := e.Roles[a.project]; restricted &&
		!slices.ContainsFunc(a.policy.Agents[a.user], func(role string) bool { return slices.Contains(roles, role) }) {
		return executionPolicy{}
	}
	return executionPolicy{maxSeconds: e.MaxSeconds, maxConcurrent: e.MaxConcurrent, perProject: e.MaxConcurrentPerProject}
}
